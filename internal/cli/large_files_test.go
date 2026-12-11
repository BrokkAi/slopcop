package cli

import (
	"encoding/base64"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"testing"
	"unicode/utf8"

	"github.com/BrokkAi/slopcop/internal/config"
	"github.com/BrokkAi/slopcop/internal/gitx"
	"github.com/BrokkAi/slopcop/internal/report"
	"github.com/BrokkAi/slopcop/internal/review"
	"github.com/BrokkAi/slopcop/internal/service"
)

func TestLargeDataIsOmittedBeforeUpload(t *testing.T) {
	for _, include := range []bool{false, true} {
		t.Run(map[bool]string{false: "default", true: "explicit-inclusion"}[include], func(t *testing.T) {
			isolateUserConfig(t)
			repo := newRepo(t, "https://github.com/BrokkAi/slopcop.git")
			base := runGit(t, repo, "rev-parse", "HEAD")
			writeFile(t, repo, "evidence.json", `{"evidence":"`+strings.Repeat("q", 500001)+`"}`)
			writeFile(t, repo, "host.jsonl", strings.Repeat("{\"cpu\":1}\n", 50001))
			writeFile(t, repo, "bundle.gz", "\x00"+strings.Repeat("b", 500001))
			writeFile(t, repo, "config.json", "{\"enabled\":true}\n")
			writeFile(t, repo, "main.go", "package main\nfunc main() {}\n")
			var patch []byte
			server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				if r.URL.Path != "/v1/check" {
					http.NotFound(w, r)
					return
				}
				var request struct {
					Change string `json:"change"`
				}
				if err := json.NewDecoder(r.Body).Decode(&request); err != nil {
					t.Error(err)
				}
				var err error
				patch, err = base64.StdEncoding.DecodeString(request.Change)
				if err != nil {
					t.Error(err)
				}
				_, _ = w.Write([]byte(`{"status":"clean","applied":true,"baseCommit":"` + base + `","summary":{"files":2,"findings":0},"findings":[],"incomplete":[]}`))
			}))
			defer server.Close()
			args := []string{"check", "--root", repo, "--base", base, "--service", server.URL, "--format", "json"}
			if include {
				args = append(args, "--include", "evidence.json", "--include", "host.*", "--include", "bundle.gz")
			}
			code, out, stderr := runCLI(t, args...)
			if code != 0 {
				t.Fatalf("exit %d: %s\n%s", code, out, stderr)
			}
			for _, name := range []string{"evidence.json", "host.jsonl", "bundle.gz"} {
				if strings.Contains(string(patch), "b/"+name) != include {
					t.Errorf("upload scope for %s does not match include=%v", name, include)
				}
			}
			for _, name := range []string{"config.json", "main.go"} {
				if !strings.Contains(string(patch), "b/"+name) {
					t.Errorf("upload lost %s", name)
				}
			}
			var doc struct {
				Approved bool                 `json:"approved"`
				Omitted  []report.OmittedFile `json:"omittedFiles"`
			}
			if err := json.Unmarshal([]byte(out), &doc); err != nil {
				t.Fatal(err)
			}
			wantOmitted := 3
			if include {
				wantOmitted = 0
			}
			if !doc.Approved || len(doc.Omitted) != wantOmitted {
				t.Fatalf("scope approval/report: %s", out)
			}
			if !include && !strings.Contains(stderr, "contents were not analyzed") {
				t.Fatalf("no scope notice: %s", stderr)
			}
		})
	}
}

func TestOnlyLargeDataSkipsWithoutARequestOrApproval(t *testing.T) {
	isolateUserConfig(t)
	repo := newRepo(t, "https://github.com/BrokkAi/slopcop.git")
	writeFile(t, repo, "evidence.json", strings.Repeat("x", 500001))
	called := false
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) { called = true; http.Error(w, "unexpected request", 500) }))
	defer server.Close()
	code, out, stderr := runCLI(t, "check", "--root", repo, "--service", server.URL, "--format", "json")
	var doc struct {
		Status   string               `json:"status"`
		Code     string               `json:"code"`
		Approved bool                 `json:"approved"`
		Omitted  []report.OmittedFile `json:"omittedFiles"`
	}
	if err := json.Unmarshal([]byte(out), &doc); err != nil {
		t.Fatalf("%v: %s %s", err, out, stderr)
	}
	if code != 0 || called || doc.Status != "skipped" || doc.Code != "all_files_omitted" || doc.Approved || len(doc.Omitted) != 1 {
		t.Fatalf("exit=%d, called=%v, report=%s, stderr=%s", code, called, out, stderr)
	}
	if strings.Contains(stderr, "working tree matches the base") || !strings.Contains(stderr, "nothing was uploaded or analyzed") {
		t.Fatalf("misleading empty change: %s", stderr)
	}
	snapshot, err := gitx.CaptureWorkingTree(repo, nil, nil)
	if err != nil {
		t.Fatal(err)
	}
	approved, err := review.Reviewed(repo, snapshot.Tree)
	if err != nil || approved {
		t.Fatalf("artifact-only approval=%v err=%v", approved, err)
	}
}

// A change that only touches files the repository excludes from checks, such
// as docs under exclude = ["**/*.md"], has nothing in scope to review. The
// check says "Nothing checked" and passes, so the push gate must let its tree
// through, or excluding a path would block every push that touches only it.
// Large data the size filter left unread is in scope, so it still blocks.
func TestOnlyExcludedChangeIsApprovedForPush(t *testing.T) {
	cases := []struct {
		name         string
		mode         string
		largeData    bool
		wantApproved bool
	}{
		{name: "static", mode: "static", wantApproved: true},
		{name: "ai", mode: "ai", wantApproved: true},
		{name: "excluded beside unread large data", mode: "static", largeData: true},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			isolateUserConfig(t)
			repo := newRepo(t, "https://github.com/BrokkAi/slopcop.git")
			writeFile(t, repo, ".slopcop/config.toml", "[check]\nexclude = [\"**/*.md\"]\n")
			runGit(t, repo, "add", "-A")
			runGit(t, repo, "commit", "-qm", "config")
			base := strings.TrimSpace(runGit(t, repo, "rev-parse", "HEAD"))
			writeFile(t, repo, "README.md", "hello again\n")
			writeFile(t, repo, "docs/guide.md", "a guide\n")
			if tc.largeData {
				writeFile(t, repo, "evidence.json", strings.Repeat("x", 500001))
			}
			if tc.mode == "ai" {
				// The fake reviewer fails the test's review if it runs: an
				// excluded-only change must leave the reviewers nothing to do.
				t.Setenv("SLOPCOP_FAKE_ACP", "1")
				cfg := config.Config{Review: &config.Review{Reviewers: []string{"terra"}, Adapters: map[string]config.Adapter{"codex": {Command: []string{os.Args[0], "-test.run=^TestFakeAgent$", "--fake-mode=findings"}}}}}
				if _, err := config.Save(cfg); err != nil {
					t.Fatal(err)
				}
			}
			server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				_, _ = w.Write([]byte(`{"status":"clean","applied":true,"baseCommit":"` + base + `","summary":{"files":0,"findings":0,"onlyExcluded":true},"findings":[],"incomplete":[]}`))
			}))
			defer server.Close()
			code, out, stderr := runCLI(t, "check", "--root", repo, "--base", base, "--service", server.URL, "--mode", tc.mode, "--format", "json")
			var doc struct {
				Approved bool `json:"approved"`
			}
			if err := json.Unmarshal([]byte(out), &doc); err != nil {
				t.Fatalf("%v: %s %s", err, out, stderr)
			}
			snapshot, err := gitx.CaptureWorkingTree(repo, nil, nil)
			if err != nil {
				t.Fatal(err)
			}
			approved, err := review.Reviewed(repo, snapshot.Tree)
			if err != nil {
				t.Fatal(err)
			}
			if code != 0 || doc.Approved != tc.wantApproved || approved != tc.wantApproved {
				t.Fatalf("exit=%d approved=%v recorded=%v, want %v: %s\n%s", code, doc.Approved, approved, tc.wantApproved, out, stderr)
			}
		})
	}
}

func TestIncludeOnlyOptsMatchingDataBackIn(t *testing.T) {
	isolateUserConfig(t)
	repo := newRepo(t, "")
	base := runGit(t, repo, "rev-parse", "HEAD")
	writeFile(t, repo, "config/settings.json", strings.Repeat("c", 500001))
	writeFile(t, repo, "reports/evidence.json", strings.Repeat("e", 500001))
	writeFile(t, repo, "main.go", "package main\n")
	prepared, err := prepareCheck(&checkOptions{root: repo, base: base, mode: modeAI, include: []string{"config/*.json"}}, config.Config{}, "", "test", "finding")
	if err != nil {
		t.Fatal(err)
	}
	patch, err := base64.StdEncoding.DecodeString(prepared.request.Change)
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(string(patch), "b/config/settings.json") || !strings.Contains(string(patch), "b/main.go") || strings.Contains(string(patch), "b/reports/evidence.json") || len(prepared.omittedFiles) != 1 || prepared.omittedFiles[0].Path != "reports/evidence.json" {
		t.Fatal("inclusion broadened artifact scope or restricted source scope")
	}
}

func TestLocalReviewUsesFilteredTreeAndPreservesSnapshotIdentity(t *testing.T) {
	isolateUserConfig(t)
	repo := newRepo(t, "")
	writeFile(t, repo, "evidence.json", `{"artifact":"`+strings.Repeat("z", 500001)+`"}`)
	writeFile(t, repo, "config.json", "{\"enabled\":true}\n")
	t.Setenv("SLOPCOP_FAKE_ACP", "1")
	cfg := config.Config{Mode: "ai", Review: &config.Review{Reviewers: []string{"terra"}, Adapters: map[string]config.Adapter{"codex": {Command: []string{os.Args[0], "-test.run=^TestFakeAgent$", "--fake-mode=clean"}}}}}
	if _, err := config.Save(cfg); err != nil {
		t.Fatal(err)
	}
	code, out, stderr := runCLI(t, "check", "--root", repo, "--format", "json")
	if code != 0 {
		t.Fatalf("exit=%d: %s %s", code, out, stderr)
	}
	var doc struct {
		Approved bool `json:"approved"`
		Review   struct {
			Tree     string `json:"tree"`
			DiffTree string `json:"diffTree"`
			LogDir   string `json:"logDir"`
		} `json:"review"`
	}
	if err := json.Unmarshal([]byte(out), &doc); err != nil {
		t.Fatal(err)
	}
	capture := review.Capture{Tree: doc.Review.Tree, DiffTree: doc.Review.DiffTree}
	snapshot, err := gitx.CaptureWorkingTree(repo, nil, nil)
	if err != nil {
		t.Fatal(err)
	}
	if !doc.Approved || capture.Tree != snapshot.Tree || capture.DiffTree == "" || capture.DiffTree == snapshot.Tree {
		t.Fatalf("capture identity/scope: %s", out)
	}
	prompt, err := os.ReadFile(filepath.Join(doc.Review.LogDir, "prompt.txt"))
	if err != nil {
		t.Fatal(err)
	}
	// The omitted file is named only as left out, never as a changed file
	// the reviewers read.
	changed, leftOut := promptSection(string(prompt), "changed_files"), promptSection(string(prompt), "left_out_files")
	if strings.Contains(changed, "evidence.json") || !strings.Contains(changed, "config.json") || !strings.Contains(leftOut, "evidence.json") || !strings.Contains(string(prompt), capture.CheckedTree()) {
		t.Fatalf("review did not honor filtered scope: %.1500s", prompt)
	}
	approved, err := review.Reviewed(repo, snapshot.Tree)
	if err != nil || !approved {
		t.Fatalf("full snapshot approval=%v err=%v", approved, err)
	}
}

func TestHookUpdatesOmittedScopeWithoutResendingAnalysis(t *testing.T) {
	for _, sourceChange := range []bool{false, true} {
		t.Run(map[bool]string{false: "only-artifacts", true: "source-and-artifacts"}[sourceChange], func(t *testing.T) {
			isolateHook(t)
			repo := newRepo(t, "https://github.com/BrokkAi/slopcop.git")
			if sourceChange {
				writeFile(t, repo, "main.go", "package main\n")
			}
			writeFile(t, repo, "first.json", strings.Repeat("j", 500001))
			writeSessionEdits(t, repo, "first.json", "main.go")
			fake := &fakeService{active: []string{"BrokkAi/slopcop"}}
			server := fake.start(t, repo)
			first := runTestHook(t, server.URL, stopPayload(repo, false))
			if !strings.Contains(first.SystemMessage, "first.json") {
				t.Fatalf("missing first omission: %+v", first)
			}
			checks := fake.checks
			if sourceChange && checks != 1 || !sourceChange && checks != 0 {
				t.Fatalf("first checks=%d", checks)
			}
			writeFile(t, repo, "second.json", strings.Repeat("k", 500001))
			writeSessionEdits(t, repo, "first.json", "second.json", "main.go")
			second := runTestHook(t, server.URL, stopPayload(repo, false))
			if !strings.Contains(second.SystemMessage, "second.json") || fake.checks != checks {
				t.Fatalf("new omission not disclosed independently of cached analysis: checks=%d, output=%+v", fake.checks, second)
			}
			third := runTestHook(t, server.URL, stopPayload(repo, false))
			if third.SystemMessage != "" || fake.checks != checks {
				t.Fatalf("unchanged omission repeated: checks=%d output=%+v", fake.checks, third)
			}
		})
	}
}

func TestHookSkipsExcludedOnlyChangeWithoutARequest(t *testing.T) {
	for _, mixed := range []bool{false, true} {
		t.Run(map[bool]string{false: "only-excluded", true: "excluded-and-source"}[mixed], func(t *testing.T) {
			isolateHook(t)
			repo := newRepo(t, "https://github.com/BrokkAi/slopcop.git")
			writeFile(t, repo, ".slopcop/config.toml", "[check]\nexclude = [\"**/*.md\"]\n")
			runGit(t, repo, "add", "-A")
			runGit(t, repo, "commit", "-qm", "config")
			runGit(t, repo, "update-ref", "refs/remotes/origin/main", strings.TrimSpace(runGit(t, repo, "rev-parse", "HEAD")))
			writeFile(t, repo, "notes.md", "# notes\n")
			edits := []string{"notes.md"}
			if mixed {
				writeFile(t, repo, "main.go", "package main\n")
				edits = append(edits, "main.go")
			}
			writeSessionEdits(t, repo, edits...)
			fake := &fakeService{active: []string{"BrokkAi/slopcop"}}
			server := fake.start(t, repo)
			first := runTestHook(t, server.URL, stopPayload(repo, false))
			if mixed {
				if fake.checks != 1 {
					t.Fatalf("mixed change not sent: checks=%d output=%+v", fake.checks, first)
				}
				return
			}
			want := "slopcop: all 1 changed file is excluded by .slopcop/config.toml; nothing to check."
			if fake.checks != 0 || first.SystemMessage != want || first.Decision != "" {
				t.Fatalf("excluded-only change: checks=%d output=%+v", fake.checks, first)
			}
			second := runTestHook(t, server.URL, stopPayload(repo, false))
			if fake.checks != 0 || second.SystemMessage != "" || second.Decision != "" {
				t.Fatalf("unchanged excluded scope repeated: checks=%d output=%+v", fake.checks, second)
			}
		})
	}
}

func TestHookOmissionNoticeIsBoundedAndDisclosesRemainder(t *testing.T) {
	files := make([]report.OmittedFile, 1000)
	for i := range files {
		files[i] = report.OmittedFile{Path: strings.Repeat("é", 100) + strconv.Itoa(i) + ".json", Bytes: 500001, Reason: "large-json"}
	}
	notice := hookOmittedFilesNotice(files)
	if utf8.RuneCountInString(notice) > maxHookOutputRunes/2 || !strings.Contains(notice, "1000 large JSON/binary file(s)") || !strings.Contains(notice, "additional omitted file(s)") || !strings.Contains(notice, "complete list") {
		t.Fatalf("unbounded or silent omission list: %d runes, %.1000s", utf8.RuneCountInString(notice), notice)
	}
}

func TestExcludedPathsStayOutOfTheUpload(t *testing.T) {
	isolateUserConfig(t)
	repo := newRepo(t, "https://github.com/BrokkAi/slopcop.git")
	writeFile(t, repo, ".slopcop/config.toml", "[check]\nexclude = [\"records/**\"]\n")
	writeFile(t, repo, "generated/.bifrostignore", "*.txt\n")
	for i := range 3 {
		writeFile(t, repo, "records/"+strconv.Itoa(i)+".json", `{"record":"`+strings.Repeat("r", 100)+`"}`)
	}
	writeFile(t, repo, "main.go", "package main\n")
	runGit(t, repo, "add", "-A")
	runGit(t, repo, "commit", "-qm", "records")
	base := runGit(t, repo, "rev-parse", "HEAD")
	if err := os.RemoveAll(filepath.Join(repo, "records")); err != nil {
		t.Fatal(err)
	}
	writeFile(t, repo, "generated/out.txt", "generated\n")
	writeFile(t, repo, "main.go", "package main\n\nfunc main() {}\n")
	var patch []byte
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		var request struct {
			Change string `json:"change"`
		}
		if err := json.NewDecoder(r.Body).Decode(&request); err != nil {
			t.Error(err)
		}
		patch, _ = base64.StdEncoding.DecodeString(request.Change)
		_, _ = w.Write([]byte(`{"status":"clean","applied":true,"baseCommit":"` + base + `","summary":{"files":1,"findings":0},"findings":[],"incomplete":[]}`))
	}))
	defer server.Close()
	code, out, stderr := runCLI(t, "check", "--root", repo, "--base", base, "--service", server.URL, "--format", "json")
	if code != 0 {
		t.Fatalf("exit %d: %s\n%s", code, out, stderr)
	}
	if strings.Contains(string(patch), "records/") || strings.Contains(string(patch), "generated/out.txt") || !strings.Contains(string(patch), "b/main.go") {
		t.Fatalf("upload = %s", patch)
	}
	var doc struct {
		Omitted []report.OmittedFile `json:"omittedFiles"`
	}
	if err := json.Unmarshal([]byte(out), &doc); err != nil {
		t.Fatal(err)
	}
	if len(doc.Omitted) != 4 {
		t.Fatalf("omittedFiles = %+v", doc.Omitted)
	}
	for _, file := range doc.Omitted {
		if file.Reason != gitx.OmittedExcluded {
			t.Errorf("omitted %+v; want reason %q", file, gitx.OmittedExcluded)
		}
	}
	if !strings.Contains(stderr, "left 4 changed file(s)") || strings.Contains(stderr, "large JSON/binary") {
		t.Fatalf("scope notice: %s", stderr)
	}
}

// A change whose every changed file .bifrostignore or [check] exclude keeps
// out of checks has nothing to send or review. It is reported as skipped, not
// clean, with the exclusions counted, sends no hosted check and starts no
// reviewer; it exits 0 and is approved for push, so excluding a path does not
// block every push that touches only it. A change with one file in scope, and
// an empty change, are checked as before.
func TestOnlyExcludedChangeIsSkippedWithoutARequest(t *testing.T) {
	cases := []struct {
		name string
		mode string
		// files are written after the base commit.
		files map[string]string
		// wantSkipped is the all-excluded skip; otherwise the check is sent.
		wantSkipped bool
		wantNotice  string
		wantCount   int
		// unpushed leaves the base on no origin remote-tracking ref; fork
		// puts it on another remote's instead.
		unpushed, fork bool
	}{
		{name: "excluded by config", mode: "both", files: map[string]string{"records/a.json": "{}\n"}, wantSkipped: true,
			wantNotice: "slopcop: all 1 changed file is excluded by .slopcop/config.toml; nothing to check.", wantCount: 1},
		{name: "excluded by bifrostignore", mode: "static", files: map[string]string{"notes/a.txt": "a\n", "notes/b.txt": "b\n"}, wantSkipped: true,
			wantNotice: "slopcop: all 2 changed files are excluded by .bifrostignore; nothing to check.", wantCount: 2},
		{name: "excluded by both", mode: "static", files: map[string]string{"records/a.json": "{}\n", "notes/a.txt": "a\n"}, wantSkipped: true,
			wantNotice: "slopcop: all 2 changed files are excluded by .bifrostignore and .slopcop/config.toml; nothing to check.", wantCount: 2},
		{name: "no reviewers configured", files: map[string]string{"records/a.json": "{}\n"}, wantSkipped: true,
			wantNotice: "slopcop: all 1 changed file is excluded by .slopcop/config.toml; nothing to check.", wantCount: 1},
		{name: "unpushed base", mode: "static", files: map[string]string{"records/a.json": "{}\n"}, unpushed: true},
		{name: "base only on a fork", mode: "static", files: map[string]string{"records/a.json": "{}\n"}, unpushed: true, fork: true},
		{name: "mixed", mode: "static", files: map[string]string{"records/a.json": "{}\n", "main.go": "package main\n"}},
		{name: "empty", mode: "static"},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			isolateUserConfig(t)
			for _, name := range []string{"CI", "TF_BUILD", "JENKINS_URL"} {
				t.Setenv(name, "")
			}
			repo := newRepo(t, "https://github.com/BrokkAi/slopcop.git")
			writeFile(t, repo, ".slopcop/config.toml", "[check]\nexclude = [\"records/**\"]\n")
			writeFile(t, repo, ".bifrostignore", "notes/\n")
			runGit(t, repo, "add", "-A")
			runGit(t, repo, "commit", "-qm", "config")
			base := strings.TrimSpace(runGit(t, repo, "rev-parse", "HEAD"))
			if !tc.unpushed {
				runGit(t, repo, "update-ref", "refs/remotes/origin/main", base)
			}
			if tc.fork {
				runGit(t, repo, "update-ref", "refs/remotes/fork/main", base)
			}
			for name, content := range tc.files {
				writeFile(t, repo, name, content)
			}
			if tc.mode == "" {
				// No mode and no reviewers: the check would fall back to the
				// static half and say so, but it runs no static check here.
				if _, err := config.Save(config.Config{}); err != nil {
					t.Fatal(err)
				}
			}
			if tc.mode == "both" {
				// The fake reviewer reports findings if it runs, which would
				// fail the check: an excluded-only change starts no reviewer.
				t.Setenv("SLOPCOP_FAKE_ACP", "1")
				cfg := config.Config{Review: &config.Review{Reviewers: []string{"terra"}, Adapters: map[string]config.Adapter{"codex": {Command: []string{os.Args[0], "-test.run=^TestFakeAgent$", "--fake-mode=findings"}}}}}
				if _, err := config.Save(cfg); err != nil {
					t.Fatal(err)
				}
			}
			called := false
			server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				if r.URL.Path != "/v1/check" {
					http.NotFound(w, r)
					return
				}
				called = true
				_, _ = w.Write([]byte(`{"status":"clean","applied":true,"baseCommit":"` + base + `","summary":{"files":1,"findings":0},"findings":[],"incomplete":[]}`))
			}))
			defer server.Close()
			sarif := filepath.Join(t.TempDir(), "out.sarif")
			args := []string{"check", "--root", repo, "--base", base, "--service", server.URL, "--format", "json", "--sarif-file", sarif}
			if tc.mode != "" {
				args = append(args, "--mode", tc.mode)
			}
			code, out, stderr := runCLI(t, args...)
			var doc struct {
				Status        string `json:"status"`
				Code          string `json:"code"`
				Approved      bool   `json:"approved"`
				EmptyChange   bool   `json:"emptyChange"`
				ReviewSkipped string `json:"reviewSkipped"`
				Review        *struct {
					Status string `json:"status"`
				} `json:"review"`
				Exclusions *struct {
					ExcludedFiles int  `json:"excludedFiles"`
					OnlyExcluded  bool `json:"onlyExcluded"`
				} `json:"exclusions"`
			}
			if err := json.Unmarshal([]byte(out), &doc); err != nil {
				t.Fatalf("%v: %s %s", err, out, stderr)
			}
			if code != 0 {
				t.Fatalf("exit %d: %s\n%s", code, out, stderr)
			}
			if !tc.wantSkipped {
				// An unpushed base is the service's to judge: it says
				// "Nothing checked" for an empty patch it can apply.
				if !called || doc.Status != "clean" || doc.Code != "" || (doc.Exclusions != nil && doc.Exclusions.OnlyExcluded) {
					t.Fatalf("called=%v report=%s\n%s", called, out, stderr)
				}
				if empty := strings.Contains(stderr, "working tree matches the base"); empty != (tc.name == "empty") {
					t.Fatalf("empty-change notice=%v: %s", empty, stderr)
				}
				if strings.Contains(stderr, "nothing to check") {
					t.Fatalf("skip notice on a checked change: %s", stderr)
				}
				return
			}
			if called {
				t.Fatalf("an excluded-only change was sent: %s", out)
			}
			wantReviewSkipped := report.ReviewSkippedOnlyExcluded
			switch tc.mode {
			case "static":
				wantReviewSkipped = report.ReviewSkippedStaticMode
			case "":
				wantReviewSkipped = report.ReviewSkippedNoReviewers
			}
			if doc.Status != "skipped" || doc.Code != allFilesExcludedCode || !doc.Approved || !doc.EmptyChange || doc.Review != nil || doc.ReviewSkipped != wantReviewSkipped ||
				doc.Exclusions == nil || !doc.Exclusions.OnlyExcluded || doc.Exclusions.ExcludedFiles != tc.wantCount {
				t.Fatalf("report=%s\n%s", out, stderr)
			}
			if !strings.Contains(stderr, tc.wantNotice) || strings.Contains(stderr, "reviewing with") || strings.Contains(stderr, "left ") || strings.Contains(stderr, "only the static check ran") || strings.Contains(stderr, "working tree matches the base") {
				t.Fatalf("stderr=%s", stderr)
			}
			snapshot, err := gitx.CaptureWorkingTree(repo, nil, nil)
			if err != nil {
				t.Fatal(err)
			}
			if approved, err := review.Reviewed(repo, snapshot.Tree); err != nil || !approved {
				t.Fatalf("recorded approval=%v err=%v", approved, err)
			}
			if !gateArmed(repo) {
				t.Fatal("the skip left the push gate unarmed")
			}
			sarifOut, err := os.ReadFile(sarif)
			if err != nil {
				t.Fatal(err)
			}
			if !strings.Contains(string(sarifOut), `"slopcop.onlyExcluded": true`) || !strings.Contains(string(sarifOut), `"slopcop.status": "skipped"`) {
				t.Fatalf("sarif=%s", sarifOut)
			}
		})
	}
}

// --include brings files the repository's [check] exclude keeps out of checks
// back into the local review, and the report marks them reviewed only when a
// review runs. A change of nothing but excluded files is then still reviewed,
// and a static-only check of it is sent, since the hosted check reads them
// too (TestIncludeBringsExcludedFilesIntoTheHostedCheck).
func TestIncludeBringsExcludedFilesIntoTheReviewOnly(t *testing.T) {
	isolateUserConfig(t)
	repo := newRepo(t, "https://github.com/BrokkAi/slopcop.git")
	writeFile(t, repo, ".slopcop/config.toml", "[check]\nexclude = [\"research/**\"]\n")
	runGit(t, repo, "add", "-A")
	runGit(t, repo, "commit", "-qm", "config")
	base := strings.TrimSpace(runGit(t, repo, "rev-parse", "HEAD"))
	runGit(t, repo, "update-ref", "refs/remotes/origin/main", base)
	writeFile(t, repo, "research/run.py", "print('run')\n")
	writeFile(t, repo, "research/probe.txt", "probe\n")

	prepare := func(include ...string) preparedCheck {
		t.Helper()
		prepared, err := prepareCheck(&checkOptions{root: repo, base: base, mode: modeAI, include: include}, config.Config{}, "", "test", "finding")
		if err != nil {
			t.Fatal(err)
		}
		return prepared
	}
	reviewed := func(files []report.OmittedFile) []string {
		var paths []string
		for _, file := range files {
			if file.Reviewed {
				paths = append(paths, file.Path)
			}
		}
		return paths
	}

	prepared := prepare("research/*.py")
	if prepared.bytes != 0 || len(prepared.omittedFiles) != 2 || !prepared.onlyExcluded() {
		t.Fatalf("upload: bytes=%d omitted=%+v; want both research files left out", prepared.bytes, prepared.omittedFiles)
	}
	if got := runGit(t, repo, "diff", "--name-only", base, prepared.reviewTree); strings.TrimSpace(got) != "research/run.py" {
		t.Errorf("review reads %q; want only research/run.py", got)
	}
	if got := reviewed(prepared.omittedFor(modeAI)); len(got) != 1 || got[0] != "research/run.py" {
		t.Errorf("reviewed in ai mode = %q; want research/run.py", got)
	}
	if got := reviewed(prepared.omittedFor(modeStatic)); len(got) != 0 {
		t.Errorf("reviewed in static mode = %q; want none", got)
	}
	if notice := omittedFilesNotice(prepared.omittedFor(modeBoth)); !strings.Contains(notice, "left 1 changed file(s) (6 bytes)") ||
		!strings.Contains(notice, "left 1 changed file(s) (13 bytes) that .bifrostignore or [check] exclude keeps out of checks out of the upload; --include or [review] include asks the local review to read them") {
		t.Errorf("notice = %q", notice)
	}
	for mode, want := range map[string]bool{modeAI: false, modeBoth: false, modeStatic: true} {
		if skip, err := prepared.nothingInScope(mode); err != nil || skip != want {
			t.Errorf("%s: nothingInScope = %v, %v; want %v", mode, skip, err, want)
		}
	}

	// A static-only check no longer skips the change: the hosted check
	// reads what --include brings back, so nothing is left for a review.
	server, requests := fakeIncludeService(t, base, 0, "", includedRun)
	code, out, stderr := runCLI(t, "check", "--root", repo, "--base", base, "--mode", "static", "--include", "research/*.py", "--service", server.URL, "--format", "json")
	if code != 0 || len(requests()) != 1 || strings.Contains(out, `"all_files_excluded"`) || strings.Contains(out, `"reviewed"`) ||
		strings.Contains(stderr, "this check runs no review") {
		t.Errorf("static: exit=%d requests=%d\n%s\n%s", code, len(requests()), out, stderr)
	}

	// Without --include the review reads nothing and the check is skipped.
	prepared = prepare()
	if len(prepared.reviewIncluded) != 0 || len(reviewed(prepared.omittedFor(modeAI))) != 0 {
		t.Errorf("without --include: reviewIncluded=%q omitted=%+v", prepared.reviewIncluded, prepared.omittedFiles)
	}
	if skip, err := prepared.nothingInScope(modeAI); err != nil || !skip {
		t.Errorf("without --include: nothingInScope = %v, %v; want the check skipped", skip, err)
	}
}

// A binary --include brings back into the review is inspected like any other
// binary the review reads, in both modes that review.
func TestIncludedExcludedBinaryIsInspected(t *testing.T) {
	isolateUserConfig(t)
	repo := newRepo(t, "https://github.com/BrokkAi/slopcop.git")
	writeFile(t, repo, ".slopcop/config.toml", "[check]\nexclude = [\"research/**\"]\n")
	runGit(t, repo, "add", "-A")
	runGit(t, repo, "commit", "-qm", "config")
	base := strings.TrimSpace(runGit(t, repo, "rev-parse", "HEAD"))
	writeFile(t, repo, "research/blob.bin", "\x00\x01binary")
	for _, mode := range []string{modeAI, modeBoth} {
		prepared, err := prepareCheck(&checkOptions{root: repo, base: base, mode: mode, include: []string{"research/blob.bin"}}, config.Config{}, "", "test", "finding")
		if err != nil {
			t.Fatal(err)
		}
		if len(prepared.binaryFiles) != 1 || prepared.binaryFiles[0].Path != "research/blob.bin" {
			t.Errorf("%s: binaryFiles = %+v; want research/blob.bin", mode, prepared.binaryFiles)
		}
	}
}

// The report marks an excluded file --include brought back reviewed only
// when the review finished: a failed review read nothing.
func TestIncludedExcludedFileIsReviewedOnlyByAFinishedReview(t *testing.T) {
	for _, tc := range []struct {
		agent        string
		wantReviewed bool
	}{{"clean", true}, {"empty", false}} {
		t.Run(tc.agent, func(t *testing.T) {
			isolateUserConfig(t)
			t.Setenv("SLOPCOP_FAKE_ACP", "1")
			cfg := config.Config{Mode: "ai", Review: &config.Review{Reviewers: []string{"terra"}, Adapters: map[string]config.Adapter{"codex": {Command: []string{os.Args[0], "-test.run=^TestFakeAgent$", "--fake-mode=" + tc.agent}}}}}
			if _, err := config.Save(cfg); err != nil {
				t.Fatal(err)
			}
			repo := newRepo(t, "https://github.com/BrokkAi/slopcop.git")
			writeFile(t, repo, ".slopcop/config.toml", "[check]\nexclude = [\"research/**\"]\n")
			runGit(t, repo, "add", "-A")
			runGit(t, repo, "commit", "-qm", "config")
			base := strings.TrimSpace(runGit(t, repo, "rev-parse", "HEAD"))
			writeFile(t, repo, "research/run.py", "print('run')\n")
			_, out, stderr := runCLI(t, "check", "--root", repo, "--base", base, "--include", "research/run.py", "--format", "json")
			var doc struct {
				Omitted []report.OmittedFile `json:"omittedFiles"`
			}
			if err := json.Unmarshal([]byte(out), &doc); err != nil {
				t.Fatalf("%v: %s\n%s", err, out, stderr)
			}
			if len(doc.Omitted) != 1 || doc.Omitted[0].Reviewed != tc.wantReviewed {
				t.Errorf("omittedFiles = %+v; want reviewed=%v\n%s", doc.Omitted, tc.wantReviewed, stderr)
			}
		})
	}
}

// A repository's [review] include has the local reviewers read files its
// [check] exclude keeps out of the hosted policies, with no flag: the
// steady-state form of --include. Unlike --include it leaves the size
// filter as it is, a static-only check says nothing about it, and a [review]
// table the CLI cannot read stops the check rather than reviewing less.
func TestReviewIncludeInConfigBringsExcludedFilesIntoTheReview(t *testing.T) {
	isolateUserConfig(t)
	repo := newRepo(t, "https://github.com/BrokkAi/slopcop.git")
	writeFile(t, repo, ".slopcop/config.toml", "[check]\nexclude = [\"research/**\"]\n\n[review]\ninclude = [\"research/**/*.py\", \"research/**/*.json\"]\n")
	runGit(t, repo, "add", "-A")
	runGit(t, repo, "commit", "-qm", "config")
	base := strings.TrimSpace(runGit(t, repo, "rev-parse", "HEAD"))
	runGit(t, repo, "update-ref", "refs/remotes/origin/main", base)
	writeFile(t, repo, "research/run.py", "print('run')\n")
	writeFile(t, repo, "research/probe.txt", "probe\n")
	writeFile(t, repo, "research/big.json", `{"x":"`+strings.Repeat("x", 500001)+`"}`)

	prepared, err := prepareCheck(&checkOptions{root: repo, base: base, mode: modeAI}, config.Config{}, "", "test", "finding")
	if err != nil {
		t.Fatal(err)
	}
	if prepared.bytes != 0 || len(prepared.omittedFiles) != 3 {
		t.Fatalf("upload: bytes=%d omitted=%+v; want every research file left out", prepared.bytes, prepared.omittedFiles)
	}
	if got := strings.TrimSpace(runGit(t, repo, "diff", "--name-only", base, prepared.reviewTree)); got != "research/run.py" {
		t.Errorf("review reads %q; want only research/run.py, the large JSON still left out by size", got)
	}
	// The large JSON is in the review's scope but unread, so an empty
	// review of it approves nothing.
	if !prepared.reviewSizeOmitted || reviewPasses(modeAI, review.Verdict{Status: review.StatusEmpty}, prepared) {
		t.Errorf("reviewSizeOmitted=%v; want the unread large JSON to keep an empty review from passing", prepared.reviewSizeOmitted)
	}
	var reviewed []string
	for _, file := range prepared.omittedFor(modeAI) {
		if file.Reviewed {
			reviewed = append(reviewed, file.Path)
		}
	}
	if len(reviewed) != 1 || reviewed[0] != "research/run.py" {
		t.Errorf("reviewed = %q; want research/run.py", reviewed)
	}
	if skip, err := prepared.nothingInScope(modeAI); err != nil || skip {
		t.Errorf("nothingInScope(ai) = %v, %v; want the review to run", skip, err)
	}

	// A static-only check skips the change without a notice about [review].
	called := false
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) { called = true; http.Error(w, "unexpected request", 500) }))
	defer server.Close()
	code, out, stderr := runCLI(t, "check", "--root", repo, "--base", base, "--mode", "static", "--service", server.URL, "--format", "json")
	if code != 0 || called || !strings.Contains(out, `"all_files_excluded"`) || strings.Contains(stderr, "[review] include") {
		t.Errorf("static: exit=%d called=%v\n%s\n%s", code, called, out, stderr)
	}

	// An oversized config stops the check rather than drop the list.
	writeFile(t, repo, ".slopcop/config.toml", "[review]\ninclude = [\"research/**/*.py\"]\n#"+strings.Repeat("x", 70<<10)+"\n")
	if _, err := prepareCheck(&checkOptions{root: repo, base: base, mode: modeAI}, config.Config{}, "", "test", "finding"); err == nil || !strings.Contains(err.Error(), "KiB") {
		t.Errorf("oversized config: err = %v", err)
	}

	// A misspelled key stops a check that reviews, but not a static-only
	// one or the Stop hook's, which review nothing.
	writeFile(t, repo, ".slopcop/config.toml", "[check]\nexclude = [\"research/**\"]\n\n[review]\nincludes = [\"research/**/*.py\"]\n")
	if _, err := prepareCheck(&checkOptions{root: repo, base: base, mode: modeAI}, config.Config{}, "", "test", "finding"); err == nil || !strings.Contains(err.Error(), `unknown key "includes"`) {
		t.Errorf("misspelled [review] key: err = %v", err)
	}
	for _, mode := range []string{"", modeStatic} {
		if _, err := prepareCheck(&checkOptions{root: repo, base: base, mode: mode}, config.Config{}, "", "test", "finding"); err != nil {
			t.Errorf("mode %q: misspelled [review] key: err = %v; want it ignored", mode, err)
		}
	}
}

// A lockfile [check] exclude keeps out of checks still goes to the hosted
// dependency check: a change of nothing else is sent, not skipped, with the
// lockfile in its patch, and the reviewers read nothing. Their empty review
// passes it, as it passes any excluded-only change. A lockfile under an
// excluded directory, such as a test fixture's, is not sent: only a
// file-name pattern lets the dependency check past the exclusions.
func TestExcludedLockfileIsSentForTheDependencyCheck(t *testing.T) {
	for _, mode := range []string{"static", "both"} {
		t.Run(mode, func(t *testing.T) {
			isolateUserConfig(t)
			for _, name := range []string{"CI", "TF_BUILD", "JENKINS_URL"} {
				t.Setenv(name, "")
			}
			repo := newRepo(t, "https://github.com/BrokkAi/slopcop.git")
			writeFile(t, repo, ".slopcop/config.toml", "[check]\nexclude = [\"Cargo.lock\", \"requirements*.txt\", \"records/**\", \"fixtures/**\"]\n")
			writeFile(t, repo, "Cargo.lock", "version = 3\n")
			writeFile(t, repo, "requirements-dev.txt", "pytest==8.0.0\n")
			writeFile(t, repo, "fixtures/rule/Cargo.lock", "version = 3\n")
			writeFile(t, repo, "fixtures/rule/requirements.txt", "requests==2.0.0\n")
			runGit(t, repo, "add", "-A")
			runGit(t, repo, "commit", "-qm", "config")
			base := strings.TrimSpace(runGit(t, repo, "rev-parse", "HEAD"))
			runGit(t, repo, "update-ref", "refs/remotes/origin/main", base)
			writeFile(t, repo, "Cargo.lock", "version = 3\n\n[[package]]\nname = \"smallvec\"\nversion = \"1.6.0\"\n")
			writeFile(t, repo, "records/a.json", "{}\n")
			writeFile(t, repo, "fixtures/rule/Cargo.lock", "version = 3\n\n[[package]]\nname = \"smallvec\"\nversion = \"1.6.0\"\n")
			writeFile(t, repo, "requirements-dev.txt", "pytest==8.0.0\nurllib3==1.26.0\n")
			writeFile(t, repo, "fixtures/rule/requirements.txt", "requests==2.5.0\n")
			if mode == "both" {
				// The fake reviewer reports findings if it reads anything.
				t.Setenv("SLOPCOP_FAKE_ACP", "1")
				cfg := config.Config{Review: &config.Review{Reviewers: []string{"terra"}, Adapters: map[string]config.Adapter{"codex": {Command: []string{os.Args[0], "-test.run=^TestFakeAgent$", "--fake-mode=findings"}}}}}
				if _, err := config.Save(cfg); err != nil {
					t.Fatal(err)
				}
			}
			var patch string
			server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				if r.URL.Path != "/v1/check" {
					http.NotFound(w, r)
					return
				}
				var request service.Request
				if err := json.NewDecoder(r.Body).Decode(&request); err != nil {
					t.Error(err)
				}
				decoded, err := base64.StdEncoding.DecodeString(request.Change)
				if err != nil {
					t.Error(err)
				}
				patch = string(decoded)
				_, _ = w.Write([]byte(`{"status":"clean","applied":true,"baseCommit":"` + base + `","summary":{"files":1,"findings":0},"findings":[],"incomplete":[]}`))
			}))
			defer server.Close()
			code, out, stderr := runCLI(t, "check", "--root", repo, "--base", base, "--service", server.URL, "--format", "json", "--mode", mode)
			if code != 0 {
				t.Fatalf("exit %d: %s\n%s", code, out, stderr)
			}
			if !strings.Contains(patch, "+++ b/Cargo.lock") || !strings.Contains(patch, "+++ b/requirements-dev.txt") || strings.Contains(patch, "records/a.json") || strings.Contains(patch, "fixtures/") {
				t.Fatalf("patch sent = %q; want Cargo.lock and requirements-dev.txt alone", patch)
			}
			var doc struct {
				Status   string `json:"status"`
				Approved bool   `json:"approved"`
			}
			if err := json.Unmarshal([]byte(out), &doc); err != nil {
				t.Fatalf("%v: %s %s", err, out, stderr)
			}
			if doc.Status != "clean" || !doc.Approved {
				t.Fatalf("report=%s\n%s", out, stderr)
			}
			if strings.Contains(stderr, "nothing to check") || !strings.Contains(stderr, "sent 2 changed lockfile(s)") || !strings.Contains(stderr, "(Cargo.lock, requirements-dev.txt) for the dependency check only") {
				t.Fatalf("stderr=%s", stderr)
			}
		})
	}
}
