package cli

import (
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
)

func TestReadPushSends(t *testing.T) {
	for _, tc := range []struct {
		args   []string
		remote string
		srcs   []string
		tags   bool
		head   bool
	}{
		{args: []string{"push"}, head: true},
		{args: []string{"push", "origin"}, head: true},
		{args: []string{"push", "origin", "refs/tags/v1"}, remote: "origin", srcs: []string{"refs/tags/v1"}},
		{args: []string{"push", "origin", "tag", "v1"}, remote: "origin", srcs: []string{"refs/tags/v1"}},
		{args: []string{"push", "-u", "origin", "HEAD:refs/heads/x", "main:main"}, remote: "origin", srcs: []string{"HEAD", "main"}},
		{args: []string{"push", "origin", "+main:main"}, head: true},
		{args: []string{"push", "--force", "origin", "v1"}, head: true},
		{args: []string{"push", "-fu", "origin", "v1"}, head: true},
		{args: []string{"push", "--follow-tags", "origin", "v1"}, remote: "origin", srcs: []string{"v1"}},
		{args: []string{"push", "--follow-tags", "origin"}, head: true},
		{args: []string{"push", "origin", "3e0e78d4e6017b6417c117ad0ac4e529dc727b04"}, head: true},
		{args: []string{"push", "origin", "@"}, remote: "origin", srcs: []string{"HEAD"}},
		{args: []string{"push", "-o", "ci.skip", "origin", "v1"}, remote: "origin", srcs: []string{"v1"}},
		{args: []string{"-C", "../x", "--no-pager", "push", "--", "origin", "v1"}, remote: "origin", srcs: []string{"v1"}},
		{args: []string{"push", "origin", ":refs/heads/old"}, remote: "origin"},
		{args: []string{"push", "origin", ":"}, head: true},
		{args: []string{"push", "origin", "+:"}, head: true},
		{args: []string{"push", "--delete", "origin", "old"}, remote: "origin"},
		{args: []string{"push", "-qd", "origin", "tag", "v1"}, remote: "origin"},
		{args: []string{"push", "--tags", "origin", "v1"}, remote: "origin", srcs: []string{"v1"}, tags: true},
		{args: []string{"push", "--tags", "origin"}, remote: "origin", tags: true},
		{args: []string{"push", "origin", "--tags"}, remote: "origin", tags: true},
		{args: []string{"push", "--tags"}, head: true},
		{args: []string{"push", "--delete", "--tags", "origin"}, head: true},
		{args: []string{"push", "--force", "--tags", "origin"}, head: true},
		{args: []string{"push", "--all", "origin"}, head: true},
		{args: []string{"push", "--mirror", "origin"}, head: true},
		{args: []string{"push", "--recurse-submodules=on-demand", "origin", "v1"}, head: true},
		{args: []string{"push", "origin", "refs/heads/*:refs/heads/*"}, head: true},
		{args: []string{"push", "origin", "HEAD~1:main"}, head: true},
		{args: []string{"-c", "push.default=matching", "push", "origin", "v1"}, head: true},
		{args: []string{"push", "--repo=other", "v1"}, head: true},
	} {
		got := readPushSends(argv{vals: tc.args, dyn: make([]bool, len(tc.args))})
		switch {
		case tc.head && got != nil:
			t.Errorf("%q: read %+v, want it judged on HEAD", tc.args, *got)
		case tc.head:
		case got == nil:
			t.Errorf("%q: not read, want %s %q", tc.args, tc.remote, tc.srcs)
		case got.remote != tc.remote || !slices.Equal(got.srcs, tc.srcs) || got.tags != tc.tags:
			t.Errorf("%q: read %+v, want %s %q tags %v", tc.args, *got, tc.remote, tc.srcs, tc.tags)
		}
	}
	// A word the shell expands cannot be read.
	if got := readPushSends(argv{vals: []string{"push", "origin", "x"}, dyn: []bool{false, false, true}}); got != nil {
		t.Errorf("a variable refspec was read: %+v", *got)
	}
}

func TestReadTagCreate(t *testing.T) {
	const sha = "3e0e78d4e6017b6417c117ad0ac4e529dc727b04"
	for _, tc := range []struct {
		args      []string
		name, rev string
	}{
		{args: []string{"tag", "v1"}, name: "v1", rev: "HEAD"},
		{args: []string{"tag", "v1", "HEAD"}, name: "v1", rev: "HEAD"},
		{args: []string{"tag", "v1", "@"}, name: "v1", rev: "HEAD"},
		{args: []string{"tag", "v1", sha}, name: "v1", rev: sha},
		{args: []string{"tag", "-a", "-m", "release v1", "v1"}, name: "v1", rev: "HEAD"},
		{args: []string{"tag", "--annotate", "--message=x", "v1", "HEAD"}, name: "v1", rev: "HEAD"},
		{args: []string{"tag", "-s", "-mx", "--", "v1"}, name: "v1", rev: "HEAD"},
		{args: []string{"tag"}},
		{args: []string{"tag", "-l"}},
		{args: []string{"tag", "-f", "v1"}},
		{args: []string{"tag", "--force", "v1", "HEAD"}},
		{args: []string{"tag", "-d", "v1"}},
		{args: []string{"tag", "-am", "x", "v1"}},
		{args: []string{"tag", "v1", "main"}},
		{args: []string{"tag", "v1", "HEAD~1"}},
		{args: []string{"tag", "v1", "origin/master"}},
		{args: []string{"tag", "v1", sha, "extra"}},
		// An abbreviated id is read, and judged where it names one
		// commit and no tag the line makes.
		{args: []string{"tag", "v1", "cafe"}, name: "v1", rev: "cafe"},
		{args: []string{"tag", "v1", sha[:7]}, name: "v1", rev: sha[:7]},
		{args: []string{"tag", "v1", "caf"}},
		{args: []string{"tag", "v1", "cafe~1"}},
		{args: []string{"-C", "../x", "tag", "v1"}},
		{args: []string{"push", "origin", "v1"}},
	} {
		got := readTagCreate(argv{vals: tc.args, dyn: make([]bool, len(tc.args))})
		switch {
		case tc.name == "" && got != nil:
			t.Errorf("%q: read %+v, want it not read", tc.args, *got)
		case tc.name == "":
		case got == nil:
			t.Errorf("%q: not read, want %s at %s", tc.args, tc.name, tc.rev)
		case got.name != tc.name || got.rev != tc.rev:
			t.Errorf("%q: read %s at %s, want %s at %s", tc.args, got.name, got.rev, tc.name, tc.rev)
		}
	}
	if got := readTagCreate(argv{vals: []string{"tag", "v1"}, dyn: []bool{false, true}}); got != nil {
		t.Errorf("a variable tag name was read: %+v", *got)
	}
}

// sendsRepo is an armed checkout with an origin that has commit c2, tagged
// v1, and a local commit c3 on top that origin lacks, tagged v2. HEAD is
// detached at c1, an older commit with no approval, as in a worktree left on
// an older master commit.
func sendsRepo(t *testing.T) (repo, c1, c3, c3Tree string) {
	t.Helper()
	repo, _ = overrideGateRepo(t)
	c1 = gitAt(t, repo, "rev-parse", "HEAD")
	commit := func(name string) string {
		writeFile(t, repo, name, name+"\n")
		gitAt(t, repo, "add", name)
		gitAt(t, repo, "-c", "user.name=t", "-c", "user.email=t@t", "commit", "-q", "-m", name)
		return gitAt(t, repo, "rev-parse", "HEAD")
	}
	c2 := commit("released.txt")
	origin := t.TempDir()
	gitAt(t, origin, "init", "-q", "--bare")
	gitAt(t, repo, "remote", "add", "origin", origin)
	gitAt(t, repo, "push", "-q", "origin", c2+":refs/heads/master")
	gitAt(t, repo, "fetch", "-q", "origin")
	gitAt(t, repo, "tag", "v1", c2)
	c3 = commit("unreleased.txt")
	gitAt(t, repo, "-c", "user.name=t", "-c", "user.email=t@t", "tag", "-a", "-m", "v2", "v2", c3)
	gitAt(t, repo, "checkout", "-q", "--detach", c1)
	return repo, c1, c3, gitAt(t, repo, "rev-parse", c3+"^{tree}")
}

// A tag-only push is judged on what it sends, not on HEAD's tree: tagging a
// commit the remote already has passes, and a tag of an unpushed commit
// needs that commit's tree checked.
func TestGateJudgesWhatAPushSends(t *testing.T) {
	repo, c1, c3, c3Tree := sendsRepo(t)
	headTree := gitAt(t, repo, "rev-parse", "HEAD^{tree}")
	// Another checkout of the same repository, on the unpushed commit.
	other := filepath.Join(t.TempDir(), "other")
	gitAt(t, repo, "worktree", "add", "-q", "--detach", other, c3)
	for _, tc := range []struct {
		command string
		blocked bool
		says    []string
	}{
		{"git push origin refs/tags/v1", false, nil},
		{"git push origin tag v1", false, nil},
		{"git push origin v1", false, nil},
		{"git push origin v1 && git push origin :refs/heads/old", false, nil},
		// Deleting a remote branch sends nothing, so HEAD's tree is not
		// judged (#317).
		{"git push origin --delete release/v1.2.3", false, nil},
		{"git push --delete origin release/v1.2.3", false, nil},
		{"git push -d origin old other", false, nil},
		{"git push origin :release/v1.2.3", false, nil},
		{"git push origin --delete old 2>&1 | tail -3", false, nil},
		{"git push origin --delete old && git push", true, []string{"HEAD's tree " + headTree}},
		{"git push origin :old refs/tags/v2", true, []string{"sends refs/tags/v2"}},
		{"git push --mirror origin", true, []string{"HEAD's tree " + headTree}},
		{"git push --prune origin :old", true, []string{"HEAD's tree " + headTree}},
		{"git push origin HEAD:refs/heads/older", false, nil},
		{"git push", true, []string{"HEAD's tree " + headTree}},
		// --tags sends every local tag, v2 among them.
		{"git push --tags origin", true, []string{"sends refs/tags/v2", "tree " + c3Tree}},
		{"git push --follow-tags origin v1", false, nil},
		// A tag the line makes is judged on the commit it will name
		// (#290): HEAD, c1, is one the remote has.
		{"git tag v3 && git push origin refs/tags/v3", false, nil},
		{"git tag -a -m 'release v3' v3 HEAD && git push origin tag v3", false, nil},
		{"git tag v3 && git push origin v3 2>&1 | tail -3", false, nil},
		{"git tag v3 && git push --tags origin v1", true, []string{"sends refs/tags/v2"}},
		{"git tag v3 " + c3 + " && git push origin v3", true, []string{"the tag v3 this line makes", "tree " + c3Tree}},
		// v1 exists, so git tag fails; joined by ; the push sends v1 as
		// it is, and the commit the line asked for is judged too.
		{"git tag v1 " + c3 + "; git push origin v1", true, []string{"the tag v1 this line makes"}},
		{"git tag v1; git push origin v1", false, nil},
		// A tag made in another checkout names that checkout's HEAD.
		{"cd " + other + " && git tag v3 && cd " + repo + " && git push origin v3", true, []string{"the tag v3 this line makes", "tree " + c3Tree}},
		{"git tag -f v3 && git push origin v3", true, []string{"HEAD's tree " + headTree}},
		{"git tag v3 main && git push origin v3", true, []string{"HEAD's tree " + headTree}},
		{"git tag v3 > .git/refs/tags/v1 && git push origin v1", true, []string{"HEAD's tree " + headTree}},
		// A start point the gate cannot pin down blocks, whatever HEAD.
		{"git tag v3 " + strings.Repeat("0", 40) + " && git push origin v3", true, []string{"the tag v3", "names no single commit here"}},
		{"git tag v3 " + strings.Repeat("a", 64) + " && git push origin v3", true, []string{"the tag v3", "names no single commit here"}},
		// An abbreviated id, as a release is usually tagged, is read as
		// git tag will read it,
		{"git tag v3 " + c1[:7] + " && git push origin v3 2>&1 | tail -3", false, nil},
		{"git tag v3 " + c3[:7] + " && git push origin v3", true, []string{"the tag v3 this line makes", "tree " + c3Tree}},
		// unless a tag the line makes may take its name.
		{"git tag v3 " + c1[:7] + " && git tag " + c1[:7] + " " + c3 + " && git push origin v3", true, []string{"the tag v3", "also makes a tag named " + c1[:7]}},
		{"git tag " + c1[:7] + "; git tag v3 " + c1[:7] + " && git push origin v3", true, []string{"also makes a tag named " + c1[:7]}},
		{"git push origin v1 && git push", true, []string{"HEAD's tree " + headTree}},
		{"git push origin refs/tags/v2", true, []string{"sends refs/tags/v2", "tree " + c3Tree, "not HEAD"}},
		{"git push origin v1 v2", true, []string{"sends v2"}},
		{"git push " + repo + " v1", true, []string{"sends v1"}},
		{"cd " + repo + " && git push origin v1 2>&1 | tail -3", false, nil},
		// The gate reads refs before the line runs: a command beside the
		// push may move the ref it names, so HEAD is judged.
		{"git tag -f v1 HEAD && git push --force origin v1", true, []string{"HEAD's tree " + headTree}},
		{"cat .git/refs/heads/x > .git/refs/tags/v1 && git push --force origin v1", true, []string{"HEAD's tree " + headTree}},
		// A quote in a comment does not hide the tag move after it.
		{"git push origin v1 # don't forget v2\ngit tag -f v1 HEAD\ngit push origin v1:refs/tags/v2", true, []string{"HEAD's tree " + headTree}},
		// An override on the line approves HEAD's tree, which is what is
		// judged then.
		{`slopcop override --reason x && git push origin v2`, true, []string{"HEAD's tree " + headTree}},
	} {
		blocked, stderr := runGateHook(t, repo, tc.command)
		if blocked != tc.blocked {
			t.Errorf("%q: blocked %v, want %v: %s", tc.command, blocked, tc.blocked, stderr)
			continue
		}
		for _, want := range tc.says {
			if !strings.Contains(stderr, want) {
				t.Errorf("%q: stderr lacks %q: %s", tc.command, want, stderr)
			}
		}
	}

	// A checkout whose HEAD is an unpushed, unchecked commit, as a worktree
	// left after a release: deleting a remote branch still passes (#317).
	// A checkout is armed by its own git directory's store.
	if err := os.MkdirAll(filepath.Join(gitAt(t, other, "rev-parse", "--absolute-git-dir"), "slopcop"), 0o700); err != nil {
		t.Fatal(err)
	}
	if blocked, _ := runGateHook(t, other, "git push origin HEAD:refs/heads/new"); !blocked {
		t.Fatal("the unchecked checkout is not armed: a push of its HEAD was let through")
	}
	for _, command := range []string{
		"git push origin --delete release/v1.2.3",
		"git push -d origin release/v1.2.3",
		"git push origin :refs/heads/release/v1.2.3",
	} {
		if blocked, stderr := runGateHook(t, other, command); blocked {
			t.Errorf("%q from an unchecked HEAD: blocked: %s", command, stderr)
		}
	}
	if blocked, _ := runGateHook(t, other, "git push origin :old HEAD:refs/heads/new"); !blocked {
		t.Error("a deletion mixed with a push of the unchecked HEAD was let through")
	}

	// A remote that pushes somewhere other than it fetches from: its
	// tracking branches say nothing of where the push lands.
	gitAt(t, repo, "remote", "set-url", "--push", "origin", t.TempDir())
	if blocked, stderr := runGateHook(t, repo, "git push origin v1"); !blocked || !strings.Contains(stderr, "sends v1") {
		t.Fatalf("a pushurl remote: blocked %v: %s", blocked, stderr)
	}
	gitAt(t, repo, "config", "--unset", "remote.origin.pushurl")
	// Several URLs: git fetches from the first and pushes to each.
	mirror := t.TempDir()
	gitAt(t, repo, "remote", "set-url", "--add", "origin", mirror)
	if blocked, stderr := runGateHook(t, repo, "git push origin v1"); !blocked || !strings.Contains(stderr, "sends v1") {
		t.Fatalf("a remote with several URLs: blocked %v: %s", blocked, stderr)
	}
	// set-url --delete takes a regex, which a Windows path breaks.
	gitAt(t, repo, "config", "--fixed-value", "--unset", "remote.origin.url", mirror)
	if blocked, stderr := runGateHook(t, repo, "git push origin v1"); blocked {
		t.Fatalf("v1 after the remote's URLs were restored: %s", stderr)
	}

	// Once the unpushed commit's own tree passed, its tag may go.
	gitAt(t, repo, "update-ref", "refs/slopcop/reviewed/"+c3Tree, c3Tree)
	if blocked, stderr := runGateHook(t, repo, "git push origin v2"); blocked {
		t.Fatalf("a tag of an approved commit was blocked: %s", stderr)
	}
	// HEAD's own unpushed commit is judged as before.
	gitAt(t, repo, "checkout", "-q", "--detach", "v2")
	gitAt(t, repo, "update-ref", "-d", "refs/slopcop/reviewed/"+c3Tree)
	if blocked, stderr := runGateHook(t, repo, "git push origin HEAD:refs/heads/next"); !blocked || !strings.Contains(stderr, "HEAD's tree "+c3Tree) {
		t.Fatalf("an unpushed HEAD: blocked %v: %s", blocked, stderr)
	}
	// A tag of a tree is judged on HEAD, and the other tags still on their
	// commits: HEAD's tree passing does not let v2 through.
	gitAt(t, repo, "tag", "treetag", "HEAD^{tree}")
	gitAt(t, repo, "checkout", "-q", "--detach", "v1")
	v1Tree := gitAt(t, repo, "rev-parse", "HEAD^{tree}")
	gitAt(t, repo, "update-ref", "refs/slopcop/reviewed/"+v1Tree, v1Tree)
	if blocked, stderr := runGateHook(t, repo, "git push --tags origin"); !blocked || !strings.Contains(stderr, "sends refs/tags/v2") {
		t.Fatalf("--tags with a tree tag: blocked %v: %s", blocked, stderr)
	}
	gitAt(t, repo, "tag", "-d", "treetag")
	gitAt(t, repo, "update-ref", "-d", "refs/slopcop/reviewed/"+v1Tree)
	// --tags with no refspec sends tags alone: once every tag names a
	// commit the remote has, it passes whatever HEAD holds.
	gitAt(t, repo, "tag", "-d", "v2")
	if blocked, stderr := runGateHook(t, repo, "git push --tags origin"); blocked {
		t.Fatalf("--tags of published commits was blocked: %s", stderr)
	}
	// A tag made in another repository is not one this push sends.
	elsewhere, _ := overrideGateRepo(t)
	if blocked, stderr := runGateHook(t, repo, "cd "+elsewhere+" && git tag v9 && cd "+repo+" && git push --tags origin"); blocked {
		t.Fatalf("a tag made in another repository was judged: %s", stderr)
	}
}

// A line whose push names what it sends, judged on HEAD's tree only because
// something else runs beside the push, says so and how to push instead: a
// release tag with an abbreviated id, or chained to other commands, met a
// block no check or override could clear (#350).
func TestGateSaysWhyItJudgedHead(t *testing.T) {
	repo, c1, _, _ := sendsRepo(t)
	headTree := gitAt(t, repo, "rev-parse", "HEAD^{tree}")
	const why = "The gate judged HEAD's tree, not what the push sends"
	for _, tc := range []struct {
		command string
		says    []string
		lacks   []string
	}{
		{"git tag v3 master && git push origin v3", []string{"HEAD's tree " + headTree, why, "also runs git tag,", "not a branch name"}, nil},
		{"git push origin v1 2>&1 | tail -2; sleep 5; gh run list --limit 1", []string{why, "also runs sleep, gh,", "Run the push as its own command"}, []string{"not a branch name"}},
		{"make release && git push origin v1", []string{why, "also runs make,"}, nil},
		// A push that names nothing is judged on HEAD whatever runs
		// beside it, so there is nothing to explain.
		{"sleep 1 && git push", []string{"HEAD's tree " + headTree}, []string{why}},
		{"git push origin v1 && git push", []string{"HEAD's tree " + headTree}, []string{why}},
	} {
		blocked, stderr := runGateHook(t, repo, tc.command)
		if !blocked {
			t.Errorf("%q: not blocked", tc.command)
			continue
		}
		for _, want := range tc.says {
			if !strings.Contains(stderr, want) {
				t.Errorf("%q: stderr lacks %q: %s", tc.command, want, stderr)
			}
		}
		for _, unwanted := range tc.lacks {
			if strings.Contains(stderr, unwanted) {
				t.Errorf("%q: stderr says %q: %s", tc.command, unwanted, stderr)
			}
		}
	}
	// The same release tag, pushed as the hint says, passes.
	for _, command := range []string{"git tag v3 " + c1[:7] + " && git push origin v3", "git push origin v1 2>&1 | tail -2"} {
		if blocked, stderr := runGateHook(t, repo, command); blocked {
			t.Errorf("%q: blocked: %s", command, stderr)
		}
	}
}

func TestBesidePushes(t *testing.T) {
	for _, tc := range []struct {
		command string
		others  []string
	}{
		{"git push origin v1", nil},
		{"cd x && git tag v1 && git push origin v1 2>&1 | tail -3", nil},
		{"git tag v1 abc1234 && git push origin v1", nil},
		{"git tag v1 origin/main && git push origin v1", []string{"git tag"}},
		{"git tag -f v1 && git fetch && git push origin v1; sleep 2; sleep 3", []string{"git tag", "git fetch", "sleep"}},
		{"X=1 git push origin v1", []string{"a command the shell expands or sets variables for"}},
		{"cat a > .git/refs/tags/v1 && git push origin v1", []string{"cat"}},
	} {
		got, ok := besidePushes(tc.command)
		if !ok || !slices.Equal(got, tc.others) {
			t.Errorf("%q: %q (ok %v), want %q", tc.command, got, ok, tc.others)
		}
	}
}
