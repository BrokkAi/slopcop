package cli

import (
	"strings"
	"testing"

	"github.com/BrokkAi/slopcop/internal/config"
	"github.com/BrokkAi/slopcop/internal/gitx"
)

func TestPrepareCheckSyntheticMergeBaseline(t *testing.T) {
	for _, mode := range []string{"stacked", "default", "exact"} {
		t.Run(mode, func(t *testing.T) {
			root := newRepo(t, "")
			supported, err := gitx.SupportsMergeTreeWriteTree(root)
			if err != nil {
				t.Fatal(err)
			}
			if !supported {
				t.Skip("requires Git >= 2.39.5")
			}
			initial := runGit(t, root, "rev-parse", "HEAD")
			runGit(t, root, "checkout", "-qb", "stack")
			writeFile(t, root, "stack.txt", "stack\n")
			runGit(t, root, "add", "-A")
			runGit(t, root, "commit", "-qm", "stack")
			base := runGit(t, root, "rev-parse", "HEAD")
			runGit(t, root, "checkout", "-qb", "work")
			runGit(t, root, "update-ref", "refs/remotes/origin/work", base)
			runGit(t, root, "config", "remote.origin.url", "https://example.com/repo.git")
			runGit(t, root, "config", "remote.origin.fetch", "+refs/heads/*:refs/remotes/origin/*")
			runGit(t, root, "config", "branch.work.remote", "origin")
			runGit(t, root, "config", "branch.work.merge", "refs/heads/work")
			runGit(t, root, "checkout", "-qb", "incoming", initial)
			writeFile(t, root, "incoming.txt", "incoming\n")
			runGit(t, root, "add", "-A")
			runGit(t, root, "commit", "-qm", "incoming")
			merged := runGit(t, root, "rev-parse", "HEAD")
			runGit(t, root, "update-ref", "refs/remotes/origin/main", merged)
			runGit(t, root, "symbolic-ref", "refs/remotes/origin/HEAD", "refs/remotes/origin/main")
			runGit(t, root, "checkout", "work")
			runGit(t, root, "merge", "--no-edit", "incoming")
			writeFile(t, root, "own.txt", "own\n")
			opts := &checkOptions{root: root, mode: modeAI}
			if mode == "stacked" {
				opts.base = "stack"
			}
			if mode == "exact" {
				opts.baseExact = base
			}
			prepared, err := prepareCheck(opts, config.Config{}, "", "test", "finding")
			if err != nil {
				t.Fatal(err)
			}
			if prepared.request.BaseCommit != base {
				t.Fatalf("hosted base changed: %s, want %s", prepared.request.BaseCommit, base)
			}
			if mode == "exact" {
				if prepared.reviewBaseTree != "" || len(prepared.reviewMergedIn) != 0 {
					t.Fatal("exact base synthesized")
				}
				return
			}
			if prepared.reviewBaseTree == "" || len(prepared.reviewMergedIn) != 1 || prepared.reviewMergedIn[0] != merged || prepared.reviewUnattributed != "" {
				t.Fatalf("missing attribution: tree=%s merged=%v reason=%s", prepared.reviewBaseTree, prepared.reviewMergedIn, prepared.reviewUnattributed)
			}
			paths := runGit(t, root, "diff", "--name-only", prepared.reviewBaseTree, prepared.reviewTree)
			if strings.TrimSpace(paths) != "own.txt" {
				t.Fatalf("local diff: %s", paths)
			}
		})
	}
}

func TestCheckApprovesCleanUpstreamMergeAbsorbedBySyntheticBaseline(t *testing.T) {
	isolateUserConfig(t)
	if _, err := config.Save(config.Config{Review: &config.Review{Reviewers: []string{"terra"}}}); err != nil {
		t.Fatal(err)
	}
	root := newRepo(t, "https://github.com/BrokkAi/slopcop.git")
	supported, err := gitx.SupportsMergeTreeWriteTree(root)
	if err != nil {
		t.Fatal(err)
	}
	if !supported {
		t.Skip("requires Git >= 2.39.5")
	}
	initial := runGit(t, root, "rev-parse", "HEAD")
	runGit(t, root, "checkout", "-qb", "work")
	writeFile(t, root, "work.txt", "work\n")
	runGit(t, root, "add", "-A")
	runGit(t, root, "commit", "-qm", "work")
	base := runGit(t, root, "rev-parse", "HEAD")
	runGit(t, root, "update-ref", "refs/remotes/origin/work", base)
	runGit(t, root, "config", "remote.origin.fetch", "+refs/heads/*:refs/remotes/origin/*")
	runGit(t, root, "config", "branch.work.remote", "origin")
	runGit(t, root, "config", "branch.work.merge", "refs/heads/work")
	runGit(t, root, "checkout", "-qb", "incoming", initial)
	writeFile(t, root, "incoming.txt", "incoming\n")
	runGit(t, root, "add", "-A")
	runGit(t, root, "commit", "-qm", "incoming")
	merged := runGit(t, root, "rev-parse", "HEAD")
	runGit(t, root, "update-ref", "refs/remotes/origin/main", merged)
	runGit(t, root, "symbolic-ref", "refs/remotes/origin/HEAD", "refs/remotes/origin/main")
	runGit(t, root, "checkout", "work")
	runGit(t, root, "merge", "--no-edit", "incoming")
	prepared, err := prepareCheck(&checkOptions{root: root, mode: modeAI}, config.Config{}, "", "test", "finding")
	if err != nil {
		t.Fatal(err)
	}
	if !prepared.reviewMergedClean {
		t.Fatalf("expected reviewMergedClean=true for clean merge absorbed by synthetic baseline (baseTree=%s reviewTree=%s mergedIn=%v)", prepared.reviewBaseTree, prepared.reviewTree, prepared.reviewMergedIn)
	}
	code, out, stderr := runCLI(t, "check", "--root", root, "--ai", "--format", "json")
	if code != 0 {
		t.Fatalf("exit %d: %s %s", code, out, stderr)
	}
	if !strings.Contains(out, `"approved": true`) {
		t.Fatalf("expected clean upstream merge to be approved, got: %s", out)
	}
}

// A synthetic review baseline can leave the review something to read when the
// hosted patch has only excluded files: here the branch merged an upstream
// change to main.go and then put main.go back as the base had it. The patch
// against the base touches only the excluded README.md, but the review, which
// reads against the merged-in upstream, sees main.go change, so the check is
// not skipped.
func TestExcludedOnlyPatchStillReviewsAgainstSyntheticBaseline(t *testing.T) {
	// "small" restores a source file; "large" restores a large JSON file,
	// whose review diff the size filter leaves unread, which is in scope too.
	for _, size := range []string{"small", "large"} {
		t.Run(size, func(t *testing.T) { excludedOnlyPatchAgainstSyntheticBaseline(t, size == "large") })
	}
}

func excludedOnlyPatchAgainstSyntheticBaseline(t *testing.T, large bool) {
	isolateUserConfig(t)
	file, original, upstream := "main.go", "package main\n", "package main\n\nfunc main() {}\n"
	if large {
		file, original, upstream = "data.json", "{}\n", `{"x":"`+strings.Repeat("x", 500001)+`"}`
	}
	root := newRepo(t, "https://github.com/BrokkAi/slopcop.git")
	supported, err := gitx.SupportsMergeTreeWriteTree(root)
	if err != nil {
		t.Fatal(err)
	}
	if !supported {
		t.Skip("requires Git >= 2.39.5")
	}
	writeFile(t, root, ".slopcop/config.toml", "[check]\nexclude = [\"**/*.md\"]\n")
	writeFile(t, root, file, original)
	runGit(t, root, "add", "-A")
	runGit(t, root, "commit", "-qm", "config")
	initial := runGit(t, root, "rev-parse", "HEAD")
	runGit(t, root, "checkout", "-qb", "work")
	writeFile(t, root, "notes.md", "notes\n")
	runGit(t, root, "add", "-A")
	runGit(t, root, "commit", "-qm", "work")
	base := runGit(t, root, "rev-parse", "HEAD")
	runGit(t, root, "update-ref", "refs/remotes/origin/work", base)
	runGit(t, root, "config", "remote.origin.fetch", "+refs/heads/*:refs/remotes/origin/*")
	runGit(t, root, "config", "branch.work.remote", "origin")
	runGit(t, root, "config", "branch.work.merge", "refs/heads/work")
	runGit(t, root, "checkout", "-qb", "incoming", initial)
	writeFile(t, root, file, upstream)
	runGit(t, root, "add", "-A")
	runGit(t, root, "commit", "-qm", "incoming")
	merged := runGit(t, root, "rev-parse", "HEAD")
	runGit(t, root, "update-ref", "refs/remotes/origin/main", merged)
	runGit(t, root, "symbolic-ref", "refs/remotes/origin/HEAD", "refs/remotes/origin/main")
	runGit(t, root, "checkout", "work")
	runGit(t, root, "merge", "--no-edit", "incoming")
	writeFile(t, root, file, original)
	writeFile(t, root, "README.md", "readme\n")
	prepared, err := prepareCheck(&checkOptions{root: root, base: "origin/work", mode: modeAI}, config.Config{}, "", "test", "finding")
	if err != nil {
		t.Fatal(err)
	}
	if prepared.request.BaseCommit != base || prepared.reviewBaseTree == "" || !prepared.onlyExcluded() {
		t.Fatalf("setup: base=%s want %s reviewBaseTree=%q onlyExcluded=%v omitted=%v", prepared.request.BaseCommit, base, prepared.reviewBaseTree, prepared.onlyExcluded(), prepared.omittedFiles)
	}
	if large && (!prepared.reviewSizeOmitted || prepared.reviewTree != prepared.reviewBaseTree) {
		t.Fatalf("setup: reviewSizeOmitted=%v reviewTree=%s reviewBaseTree=%s", prepared.reviewSizeOmitted, prepared.reviewTree, prepared.reviewBaseTree)
	}
	for _, mode := range []string{modeAI, modeBoth} {
		skip, err := prepared.nothingInScope(mode)
		if err != nil || skip {
			t.Fatalf("%s: nothingInScope=%v err=%v, want the review to run", mode, skip, err)
		}
	}
	if skip, err := prepared.nothingInScope(modeStatic); err != nil || !skip {
		t.Fatalf("static: nothingInScope=%v err=%v, want the hosted half skipped", skip, err)
	}
}
