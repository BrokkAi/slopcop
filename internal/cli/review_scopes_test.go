package cli

import (
	"encoding/base64"
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"testing"

	"github.com/BrokkAi/slopcop/internal/config"
	"github.com/BrokkAi/slopcop/internal/gitx"
	"github.com/BrokkAi/slopcop/internal/report"
	"github.com/BrokkAi/slopcop/internal/review"
	"github.com/BrokkAi/slopcop/internal/service"
)

// scopesConfig sorts a repository into the three scopes: docs/** is non-code,
// data/** and go.sum are ignored, and the rest is code.
const scopesConfig = "[check]\nexclude = [\"docs/**\", \"data/**\", \"go.sum\"]\n\n[review]\nnon_code = [\"docs/**\"]\n"

// scopesRepo is a repository with config committed as its
// .slopcop/config.toml on a base that is on origin.
func scopesRepo(t *testing.T, config string) (repo, base string) {
	t.Helper()
	isolateUserConfig(t)
	repo = newRepo(t, "https://github.com/BrokkAi/slopcop.git")
	writeFile(t, repo, ".slopcop/config.toml", config)
	runGit(t, repo, "add", "-A")
	runGit(t, repo, "commit", "-qm", "config")
	base = strings.TrimSpace(runGit(t, repo, "rev-parse", "HEAD"))
	runGit(t, repo, "update-ref", "refs/remotes/origin/main", base)
	return repo, base
}

// scopesOf is each omitted file's scope, and reviewedOf the ones a review
// read, by path.
func scopesOf(files []report.OmittedFile) (scopes map[string]string, reviewed []string) {
	scopes = map[string]string{}
	for _, file := range files {
		scopes[file.Path] = file.Scope
		if file.Reviewed {
			reviewed = append(reviewed, file.Path)
		}
	}
	return scopes, reviewed
}

// fakeReviewer makes the configured reviewer a fake one that answers in
// mode and, with a trace, keeps the prompt it was sent in trace+".prompt".
func fakeReviewer(t *testing.T, checkMode, mode, trace string) {
	t.Helper()
	t.Setenv("SLOPCOP_FAKE_ACP", "1")
	command := []string{os.Args[0], "-test.run=^TestFakeAgent$", "--fake-mode=" + mode}
	if trace != "" {
		command = append(command, "--fake-trace="+trace)
	}
	cfg := config.Config{Mode: checkMode, Review: &config.Review{Reviewers: []string{"terra"}, Adapters: map[string]config.Adapter{"codex": {Command: command}}}}
	if _, err := config.Save(cfg); err != nil {
		t.Fatal(err)
	}
}

// patchService answers every check clean and keeps the patch of each.
func patchService(t *testing.T, base string) (*httptest.Server, func() []string) {
	t.Helper()
	var mu sync.Mutex
	var patches []string
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		body, _ := io.ReadAll(r.Body)
		var request service.Request
		if err := json.Unmarshal(body, &request); err == nil && request.BaseCommit != "" {
			patch, _ := base64.StdEncoding.DecodeString(request.Change)
			mu.Lock()
			patches = append(patches, string(patch))
			mu.Unlock()
		}
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write([]byte(`{"status":"clean","applied":true,"baseCommit":"` + base + `","summary":{"files":1,"findings":0},"findings":[],"incomplete":[]}`))
	}))
	t.Cleanup(server.Close)
	return server, func() []string {
		mu.Lock()
		defer mu.Unlock()
		return slices.Clone(patches)
	}
}

// The three scopes in one change: the code file is sent and reviewed as
// code, the non-code file is kept out of the upload and reviewed under the
// documentation brief, and the ignored file is read by neither half. The
// report says which scope each file left out of the upload is in.
func TestScopesSplitAChangeBetweenTheTwoHalves(t *testing.T) {
	repo, base := scopesRepo(t, scopesConfig)
	writeFile(t, repo, "main.go", "package main\n")
	writeFile(t, repo, "docs/guide.md", "# Guide\n")
	writeFile(t, repo, "data/run.csv", "a,b\n")
	trace := filepath.Join(t.TempDir(), "trace")
	fakeReviewer(t, "both", "codex-capture-prompt", trace)
	server, patches := patchService(t, base)

	code, out, stderr := runCLI(t, "check", "--root", repo, "--base", base, "--service", server.URL, "--format", "json")
	if code != 0 {
		t.Fatalf("exit %d\n%s\n%s", code, out, stderr)
	}
	sent := patches()
	if len(sent) != 1 || !strings.Contains(sent[0], "main.go") || strings.Contains(sent[0], "docs/guide.md") || strings.Contains(sent[0], "data/run.csv") {
		t.Fatalf("uploaded %q; want one patch of main.go alone", sent)
	}
	prompt, err := os.ReadFile(trace + ".prompt")
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(string(prompt), "<non_code_files source=\"[review] non_code of .slopcop/config.toml\" trust=\"deterministic\">\ndocs/guide.md\n</non_code_files>") {
		t.Errorf("the reviewer was not told docs/guide.md is non-code:\n%s", prompt)
	}
	if changed := promptSection(string(prompt), "changed_files"); !strings.Contains(changed, "\tmain.go") || strings.Contains(changed, "data/run.csv") || !strings.Contains(promptSection(string(prompt), "left_out_files"), "data/run.csv") {
		t.Errorf("the reviewer's changed files are not main.go and docs/guide.md alone:\n%s", prompt)
	}
	var doc struct {
		Status   string               `json:"status"`
		Approved bool                 `json:"approved"`
		Omitted  []report.OmittedFile `json:"omittedFiles"`
	}
	if err := json.Unmarshal([]byte(out), &doc); err != nil {
		t.Fatalf("%v: %s", err, out)
	}
	scopes, reviewed := scopesOf(doc.Omitted)
	if doc.Status != "clean" || !doc.Approved || len(scopes) != 2 || scopes["docs/guide.md"] != report.ScopeNonCode || scopes["data/run.csv"] != report.ScopeIgnored ||
		!slices.Equal(reviewed, []string{"docs/guide.md"}) {
		t.Errorf("status=%s approved=%v omittedFiles=%+v", doc.Status, doc.Approved, doc.Omitted)
	}
	if !strings.Contains(stderr, "left 1 non-code file(s) (8 bytes) out of the upload: [review] non_code asks the local review to read them as documentation") ||
		!strings.Contains(stderr, "left 1 changed file(s) (4 bytes) that .bifrostignore or [check] exclude keeps out of checks out of the upload and local review.") {
		t.Errorf("stderr does not say what each scope left out:\n%s", stderr)
	}

	// The human report names the non-code files apart from the ignored ones.
	_, human, _ := runCLI(t, "check", "--root", repo, "--base", base, "--service", server.URL)
	for _, want := range []string{
		"Non-code files the local review read as documentation because [review] non_code names them: 1 file(s), 8 bytes total. No hosted policy checked them.\n  docs/guide.md (8 bytes)\n",
		"Files left out of both hosted upload and local review because .bifrostignore or [check] exclude keeps them out of checks: 1 file(s), 4 bytes total.\n  data/run.csv (4 bytes)\n",
	} {
		if !strings.Contains(human, want) {
			t.Errorf("human report lacks %q:\n%s", want, human)
		}
	}

	// SARIF carries each file's scope too.
	_, sarif, _ := runCLI(t, "check", "--root", repo, "--base", base, "--service", server.URL, "--format", "sarif")
	if !strings.Contains(sarif, `"scope": "non-code"`) || !strings.Contains(sarif, `"scope": "ignored"`) {
		t.Errorf("sarif lacks the scopes:\n%s", sarif)
	}

	// A static-only check reads no non-code file and says so: the file keeps
	// its scope and is not marked reviewed.
	_, out, stderr = runCLI(t, "check", "--root", repo, "--base", base, "--mode", "static", "--service", server.URL, "--format", "json")
	var static struct {
		Omitted []report.OmittedFile `json:"omittedFiles"`
	}
	if err := json.Unmarshal([]byte(out), &static); err != nil {
		t.Fatalf("%v: %s", err, out)
	}
	scopes, reviewed = scopesOf(static.Omitted)
	if scopes["docs/guide.md"] != report.ScopeNonCode || len(reviewed) != 0 ||
		!strings.Contains(stderr, "left 1 non-code file(s) (8 bytes) out of the upload, and no local review reads them in this check") {
		t.Errorf("static: omittedFiles=%+v\n%s", static.Omitted, stderr)
	}
}

// A change of nothing but non-code files is reviewed, under the
// documentation brief. Its static check is still sent, with a patch that
// holds none of the files, as a change of only [review] include files always
// was: the hosted check's id is what a pull request comment through the
// GitHub App and review tracking hang on. The review decides the approval.
func TestNonCodeOnlyChangeIsReviewedAsDocumentation(t *testing.T) {
	for _, tc := range []struct {
		agent, status string
		exit          int
		approved      bool
	}{{"codex-capture-prompt", "clean", 0, true}, {"findings", "findings", 1, false}} {
		t.Run(tc.agent, func(t *testing.T) {
			repo, base := scopesRepo(t, scopesConfig)
			writeFile(t, repo, "docs/guide.md", "# Guide\n")
			trace := filepath.Join(t.TempDir(), "trace")
			fakeReviewer(t, "both", tc.agent, trace)
			server, patches := patchService(t, base)

			code, out, stderr := runCLI(t, "check", "--root", repo, "--base", base, "--service", server.URL, "--format", "json")
			sent := patches()
			if code != tc.exit || len(sent) != 1 || strings.Contains(sent[0], "docs/guide.md") {
				t.Fatalf("exit %d, sent %q; want exit %d and one check without docs/guide.md\n%s\n%s", code, sent, tc.exit, out, stderr)
			}
			var doc struct {
				Status   string               `json:"status"`
				Code     string               `json:"code"`
				Approved bool                 `json:"approved"`
				Omitted  []report.OmittedFile `json:"omittedFiles"`
				Review   *struct {
					Status string `json:"status"`
				} `json:"review"`
				ReviewSkipped string `json:"reviewSkipped"`
			}
			if err := json.Unmarshal([]byte(out), &doc); err != nil {
				t.Fatalf("%v: %s", err, out)
			}
			scopes, reviewed := scopesOf(doc.Omitted)
			if doc.Status != tc.status || doc.Code == allFilesExcludedCode || doc.Approved != tc.approved || doc.Review == nil || doc.ReviewSkipped != "" ||
				scopes["docs/guide.md"] != report.ScopeNonCode || !slices.Equal(reviewed, []string{"docs/guide.md"}) {
				t.Errorf("report = %s", out)
			}
			if tc.agent == "codex-capture-prompt" {
				prompt, err := os.ReadFile(trace + ".prompt")
				if err != nil || !strings.Contains(string(prompt), "## Non-code files") || !strings.Contains(string(prompt), "\ndocs/guide.md\n</non_code_files>") {
					t.Errorf("the reviewer was not given the documentation brief (%v):\n%s", err, prompt)
				}
			}
		})
	}
}

// A static-only check of a change of nothing but non-code files is skipped
// as before, and its report still names the files' scope.
func TestNonCodeOnlyChangeIsSkippedByAStaticOnlyCheck(t *testing.T) {
	repo, base := scopesRepo(t, scopesConfig)
	writeFile(t, repo, "docs/guide.md", "# Guide\n")
	server, patches := patchService(t, base)
	code, out, stderr := runCLI(t, "check", "--root", repo, "--base", base, "--mode", "static", "--service", server.URL, "--format", "json")
	var doc struct {
		Code    string               `json:"code"`
		Omitted []report.OmittedFile `json:"omittedFiles"`
	}
	if err := json.Unmarshal([]byte(out), &doc); err != nil {
		t.Fatalf("%v: %s", err, out)
	}
	scopes, reviewed := scopesOf(doc.Omitted)
	if code != 0 || len(patches()) != 0 || doc.Code != allFilesExcludedCode || scopes["docs/guide.md"] != report.ScopeNonCode || len(reviewed) != 0 {
		t.Errorf("exit=%d sent=%d\n%s\n%s", code, len(patches()), out, stderr)
	}
}

// A config from before the scopes means what it did. [check] exclude alone
// puts a path in the ignored scope: no reviewer reads it, and a change of
// only such files is skipped. [review] include still has the reviewers read
// its files as code, with no documentation brief.
func TestExistingConfigsKeepTheirMeaning(t *testing.T) {
	t.Run("exclude alone", func(t *testing.T) {
		repo, base := scopesRepo(t, "[check]\nexclude = [\"docs/**\"]\n")
		writeFile(t, repo, "docs/guide.md", "# Guide\n")
		prepared, err := prepareCheck(&checkOptions{root: repo, base: base, mode: modeBoth}, config.Config{}, "", "test", "finding")
		if err != nil {
			t.Fatal(err)
		}
		scopes, reviewed := scopesOf(prepared.omittedFor(modeBoth))
		if scopes["docs/guide.md"] != report.ScopeIgnored || len(reviewed) != 0 || len(prepared.reviewNonCode) != 0 {
			t.Errorf("omitted=%+v nonCode=%q", prepared.omittedFor(modeBoth), prepared.reviewNonCode)
		}
		for _, mode := range []string{modeBoth, modeAI, modeStatic} {
			if skip, err := prepared.nothingInScope(mode); err != nil || !skip {
				t.Errorf("%s: nothingInScope = %v, %v; want the change skipped", mode, skip, err)
			}
		}
	})
	t.Run("review include", func(t *testing.T) {
		repo, base := scopesRepo(t, "[check]\nexclude = [\"research/**\"]\n\n[review]\ninclude = [\"research/**/*.py\"]\n")
		writeFile(t, repo, "research/run.py", "print('run')\n")
		writeFile(t, repo, "research/notes.md", "notes\n")
		prepared, err := prepareCheck(&checkOptions{root: repo, base: base, mode: modeBoth}, config.Config{}, "", "test", "finding")
		if err != nil {
			t.Fatal(err)
		}
		scopes, reviewed := scopesOf(prepared.omittedFor(modeBoth))
		if scopes["research/run.py"] != report.ScopeReviewOnly || scopes["research/notes.md"] != report.ScopeIgnored ||
			!slices.Equal(reviewed, []string{"research/run.py"}) || len(prepared.reviewNonCode) != 0 {
			t.Errorf("omitted=%+v nonCode=%q", prepared.omittedFor(modeBoth), prepared.reviewNonCode)
		}
	})
}

// Which scope a path is in: [check] exclude or .bifrostignore decides the
// static half, and [review] non_code only picks among the paths they leave
// out, by gitignore lines read in order.
func TestScopePrecedence(t *testing.T) {
	repo, base := scopesRepo(t, "[check]\nexclude = [\"docs/**\"]\n\n[review]\nnon_code = [\"*.md\", \"!docs/internal/**\"]\n")
	writeFile(t, repo, ".bifrostignore", "notes/\n")
	runGit(t, repo, "add", "-A")
	runGit(t, repo, "commit", "-qm", "ignore notes")
	base = strings.TrimSpace(runGit(t, repo, "rev-parse", "HEAD"))
	runGit(t, repo, "update-ref", "refs/remotes/origin/main", base)
	writeFile(t, repo, "README.md", "readme\n")             // matches non_code, but nothing excludes it: code
	writeFile(t, repo, "docs/guide.md", "guide\n")          // excluded and non_code: non-code
	writeFile(t, repo, "docs/diagram.svg", "<svg/>\n")      // excluded, not non_code: ignored
	writeFile(t, repo, "docs/internal/plan.md", "plan\n")   // excluded, non_code negated: ignored
	writeFile(t, repo, "notes/meeting.md", "minutes\n")     // .bifrostignore and non_code: non-code
	writeFile(t, repo, "notes/recording.txt", "transcript") // .bifrostignore only: ignored

	prepared, err := prepareCheck(&checkOptions{root: repo, base: base, mode: modeBoth}, config.Config{}, "", "test", "finding")
	if err != nil {
		t.Fatal(err)
	}
	scopes, reviewed := scopesOf(prepared.omittedFor(modeBoth))
	want := map[string]string{
		"docs/guide.md": report.ScopeNonCode, "notes/meeting.md": report.ScopeNonCode,
		"docs/diagram.svg": report.ScopeIgnored, "docs/internal/plan.md": report.ScopeIgnored, "notes/recording.txt": report.ScopeIgnored,
	}
	if len(scopes) != len(want) {
		t.Errorf("omitted = %+v; want %v", prepared.omittedFor(modeBoth), want)
	}
	for path, scope := range want {
		if scopes[path] != scope {
			t.Errorf("%s is %q; want %q", path, scopes[path], scope)
		}
	}
	nonCode := []string{"docs/guide.md", "notes/meeting.md"}
	if !slices.Equal(prepared.reviewNonCode, nonCode) || !slices.Equal(reviewed, nonCode) {
		t.Errorf("non-code in the review = %q, reviewed = %q; want %q", prepared.reviewNonCode, reviewed, nonCode)
	}
	patch, _ := base64.StdEncoding.DecodeString(prepared.request.Change)
	if !strings.Contains(string(patch), "README.md") || strings.Contains(string(patch), "docs/") || strings.Contains(string(patch), "notes/") {
		t.Errorf("the upload is not README.md alone:\n%s", patch)
	}
	reviewedFiles := strings.Fields(runGit(t, repo, "diff", "--name-only", base, prepared.reviewTree))
	if !slices.Equal(reviewedFiles, []string{"README.md", "docs/guide.md", "notes/meeting.md"}) {
		t.Errorf("the review reads %q", reviewedFiles)
	}
}

// A changed path that [review] non_code and [review] include both match is
// in two scopes, and the check stops and names it. Until a change touches
// such a path the two lists are fine.
func TestPathInTwoReviewScopesStopsTheCheck(t *testing.T) {
	repo, base := scopesRepo(t, "[check]\nexclude = [\"docs/**\"]\n\n[review]\nnon_code = [\"docs/**\"]\ninclude = [\"docs/examples/*.py\"]\n")
	writeFile(t, repo, "docs/guide.md", "guide\n")
	if _, err := prepareCheck(&checkOptions{root: repo, base: base, mode: modeBoth}, config.Config{}, "", "test", "finding"); err != nil {
		t.Fatalf("a path only [review] non_code matches: %v", err)
	}
	writeFile(t, repo, "docs/examples/run.py", "print('run')\n")
	_, err := prepareCheck(&checkOptions{root: repo, base: base, mode: modeBoth}, config.Config{}, "", "test", "finding")
	if err == nil || !strings.Contains(err.Error(), "docs/examples/run.py is in two review scopes: [review] non_code and [review] include both match it") {
		t.Fatalf("err = %v; want the path in two scopes named", err)
	}
	// A static-only check and the Stop hook review nothing, so they run.
	for _, mode := range []string{"", modeStatic} {
		if _, err := prepareCheck(&checkOptions{root: repo, base: base, mode: mode}, config.Config{}, "", "test", "finding"); err != nil {
			t.Errorf("mode %q: err = %v; want the check to run", mode, err)
		}
	}

	// The same line in both lists is refused whatever the change touches.
	writeFile(t, repo, ".slopcop/config.toml", "[check]\nexclude = [\"docs/**\"]\n\n[review]\nnon_code = [\"docs/**\"]\ninclude = [\"docs/**\"]\n")
	if _, err := prepareCheck(&checkOptions{root: repo, base: base, mode: modeBoth}, config.Config{}, "", "test", "finding"); err == nil ||
		!strings.Contains(err.Error(), `"docs/**" is in both [review] non_code and [review] include`) {
		t.Fatalf("err = %v; want the line in two scopes named", err)
	}
	// A static-only check that cannot read [review] names no scope rather
	// than a wrong one.
	prepared, err := prepareCheck(&checkOptions{root: repo, base: base, mode: modeStatic}, config.Config{}, "", "test", "finding")
	if err != nil {
		t.Fatal(err)
	}
	for _, file := range prepared.omittedFor(modeStatic) {
		if file.Scope != "" {
			t.Errorf("%s has scope %q under a [review] table that cannot be read", file.Path, file.Scope)
		}
	}
}

// --include still brings a path of any scope into one check, both halves. A
// non-code file it names is uploaded, and the reviewers still read it as
// documentation.
func TestIncludeBringsANonCodeFileIntoTheStaticCheck(t *testing.T) {
	repo, base := scopesRepo(t, scopesConfig)
	writeFile(t, repo, "docs/guide.md", "# Guide\n")
	writeFile(t, repo, "data/run.csv", "a,b\n")
	prepared, err := prepareCheck(&checkOptions{root: repo, base: base, mode: modeBoth, include: []string{"docs/guide.md", "data/run.csv"}}, config.Config{}, "", "test", "finding")
	if err != nil {
		t.Fatal(err)
	}
	patch, _ := base64.StdEncoding.DecodeString(prepared.request.Change)
	if !strings.Contains(string(patch), "docs/guide.md") || !strings.Contains(string(patch), "data/run.csv") || len(prepared.omittedFiles) != 0 {
		t.Errorf("upload omits %+v:\n%s", prepared.omittedFiles, patch)
	}
	if !slices.Equal(prepared.reviewNonCode, []string{"docs/guide.md"}) {
		t.Errorf("non-code in the review = %q; want docs/guide.md alone", prepared.reviewNonCode)
	}
}

// The reviewers are told which changed files the exclusions kept out of the
// tree they read, with how the change touches each, so a manifest naming an
// excluded fixture is not reported as missing it (BrokkAi/slopcop#361).
func TestExcludedFilesAreNamedToTheReview(t *testing.T) {
	repo, base := scopesRepo(t, "[check]\nexclude = [\"tests/fixtures/**\"]\n")
	writeFile(t, repo, "tests/fixtures/post/body.json", "{}\n")
	writeFile(t, repo, "tests/cases/post.toml", "fixture = \"tests/fixtures/post\"\n")
	for _, include := range [][]string{nil, {"tests/cases/**"}} {
		prepared, err := prepareCheck(&checkOptions{root: repo, base: base, mode: modeBoth, include: include}, config.Config{}, "", "test", "finding")
		if err != nil {
			t.Fatal(err)
		}
		capture, err := review.NewCaptureWithBaseTree(prepared.repoRoot, "", prepared.request.BaseCommit, prepared.reviewBaseTree, prepared.snapshot.Tree, prepared.reviewTree, nil, "")
		if err != nil {
			t.Fatal(err)
		}
		if err := capture.SetLeftOut(prepared.repoRoot, reviewLeftOutFiles(prepared.reviewLeftOut)); err != nil {
			t.Fatal(err)
		}
		want := []review.LeftOutFile{{Path: "tests/fixtures/post/body.json", Change: "added", Bytes: 3, Reason: gitx.OmittedExcluded}}
		if !slices.Equal(capture.LeftOut, want) {
			t.Errorf("include %q: left out = %+v; want %+v", include, capture.LeftOut, want)
		}
	}
}

// promptSection is the body of the first <tag ...>...</tag> section of a
// review prompt, or "" when it has none.
func promptSection(prompt, tag string) string {
	start := strings.Index(prompt, "<"+tag+" ")
	if start < 0 {
		return ""
	}
	end := strings.Index(prompt[start:], "</"+tag+">")
	if end < 0 {
		return ""
	}
	return prompt[start : start+end]
}
