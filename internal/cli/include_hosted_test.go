package cli

import (
	"encoding/base64"
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"slices"
	"strings"
	"sync"
	"testing"

	"github.com/BrokkAi/slopcop/internal/config"
	"github.com/BrokkAi/slopcop/internal/gitx"
	"github.com/BrokkAi/slopcop/internal/report"
	"github.com/BrokkAi/slopcop/internal/service"
)

// includeRepo is a repository whose [check] exclude keeps research/** out of
// checks, with a change to two research files and one file in scope.
func includeRepo(t *testing.T) (repo, base string) {
	t.Helper()
	isolateUserConfig(t)
	repo = newRepo(t, "https://github.com/BrokkAi/slopcop.git")
	writeFile(t, repo, ".slopcop/config.toml", "[check]\nexclude = [\"research/**\"]\n")
	runGit(t, repo, "add", "-A")
	runGit(t, repo, "commit", "-qm", "config")
	base = strings.TrimSpace(runGit(t, repo, "rev-parse", "HEAD"))
	runGit(t, repo, "update-ref", "refs/remotes/origin/main", base)
	writeFile(t, repo, "research/run.py", "print('run')\n")
	writeFile(t, repo, "research/probe.txt", "probe\n")
	writeFile(t, repo, "main.go", "package main\n")
	return repo, base
}

// checkRequest is what the fake service saw of one check request.
type checkRequest struct {
	include    []string
	hasInclude bool
	patch      string
}

// fakeIncludeService answers each check with answer, unless refuse names a
// status and code to refuse a request carrying include with, as a service
// from before include does. It records every request.
func fakeIncludeService(t *testing.T, base string, refuseStatus int, refuseCode string, included string) (*httptest.Server, func() []checkRequest) {
	t.Helper()
	var mu sync.Mutex
	var seen []checkRequest
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		body, _ := io.ReadAll(r.Body)
		var raw map[string]json.RawMessage
		if err := json.Unmarshal(body, &raw); err != nil {
			t.Error(err)
		}
		var request service.Request
		if err := json.Unmarshal(body, &request); err != nil {
			t.Error(err)
		}
		patch, _ := base64.StdEncoding.DecodeString(request.Change)
		_, hasInclude := raw["include"]
		mu.Lock()
		seen = append(seen, checkRequest{include: request.Include, hasInclude: hasInclude, patch: string(patch)})
		mu.Unlock()
		w.Header().Set("Content-Type", "application/json")
		if hasInclude && refuseStatus != 0 {
			w.WriteHeader(refuseStatus)
			_, _ = w.Write([]byte(`{"code":"` + refuseCode + `","message":"The request is malformed.","remedy":"Update slopcop, then retry.","retryable":false}`))
			return
		}
		exclusions := `"exclusions":{"config":".slopcop/config.toml","scopes":[{"paths":["research/**"],"allRules":true,"files":["research/probe.txt"],"fileCount":1}],"warnings":[],"excludedFiles":1,"excludedPairs":0,"excludedFindings":0,"onlyExcluded":false` + included + `},`
		_, _ = w.Write([]byte(`{"status":"clean","applied":true,"baseCommit":"` + base + `",` + exclusions + `"summary":{"files":2,"findings":0},"findings":[],"incomplete":[]}`))
	}))
	t.Cleanup(server.Close)
	return server, func() []checkRequest {
		mu.Lock()
		defer mu.Unlock()
		return slices.Clone(seen)
	}
}

const includedRun = `,"included":{"paths":["research/*.py"],"files":["research/run.py"],"fileCount":1}`

// --include sends its patterns as the request's include, in order, and
// uploads the excluded files they match as gitignore lines, so the hosted
// check reads them. The report names them as brought back, in every format,
// and no longer lists them as omitted.
func TestIncludeBringsExcludedFilesIntoTheHostedCheck(t *testing.T) {
	repo, base := includeRepo(t)
	server, requests := fakeIncludeService(t, base, 0, "", includedRun)

	code, out, stderr := runCLI(t, "check", "--root", repo, "--base", base, "--mode", "static", "--include", "research/*.py", "--include", "!research/x.py", "--service", server.URL, "--format", "json")
	if code != 0 {
		t.Fatalf("exit %d: %s\n%s", code, out, stderr)
	}
	sent := requests()
	if len(sent) != 1 {
		t.Fatalf("requests = %d; want 1", len(sent))
	}
	if got := sent[0].include; !slices.Equal(got, []string{"research/*.py", "!research/x.py"}) {
		t.Errorf("include = %q; want the patterns in order", got)
	}
	if !strings.Contains(sent[0].patch, "b/research/run.py") || strings.Contains(sent[0].patch, "research/probe.txt") || !strings.Contains(sent[0].patch, "b/main.go") {
		t.Errorf("upload = %s; want research/run.py and main.go, not research/probe.txt", sent[0].patch)
	}
	var doc struct {
		Omitted    []report.OmittedFile `json:"omittedFiles"`
		Exclusions *service.Exclusions  `json:"exclusions"`
	}
	if err := json.Unmarshal([]byte(out), &doc); err != nil {
		t.Fatal(err)
	}
	if len(doc.Omitted) != 1 || doc.Omitted[0].Path != "research/probe.txt" || doc.Omitted[0].Reason != gitx.OmittedExcluded {
		t.Errorf("omittedFiles = %+v; want only research/probe.txt", doc.Omitted)
	}
	if doc.Exclusions == nil || doc.Exclusions.Included == nil || !slices.Equal(doc.Exclusions.Included.Files, []string{"research/run.py"}) || doc.Exclusions.Included.FileCount != 1 {
		t.Errorf("exclusions = %+v; want included research/run.py", doc.Exclusions)
	}
	if strings.Contains(stderr, includeRefusedNotice) || strings.Contains(stderr, "this check runs no review") {
		t.Errorf("stderr = %s", stderr)
	}

	_, human, _ := runCLI(t, "check", "--root", repo, "--base", base, "--mode", "static", "--include", "research/*.py", "--service", server.URL)
	if !strings.Contains(human, "Checked because --include brought them back: 1 changed file(s)") || !strings.Contains(human, "  research/run.py\n") ||
		!strings.Contains(human, "[[check.exclude_rules]] still apply") {
		t.Errorf("human report:\n%s", human)
	}
	_, sarif, _ := runCLI(t, "check", "--root", repo, "--base", base, "--mode", "static", "--include", "research/*.py", "--service", server.URL, "--format", "sarif")
	if !strings.Contains(sarif, `"slopcop.includedFiles"`) || !strings.Contains(sarif, `"included"`) {
		t.Errorf("sarif:\n%s", sarif)
	}
}

// A check without --include sends no include field at all, so a service
// from before it still takes the request.
func TestCheckWithoutIncludeSendsNoIncludeField(t *testing.T) {
	repo, base := includeRepo(t)
	server, requests := fakeIncludeService(t, base, http.StatusUnprocessableEntity, invalidChange, "")
	code, out, stderr := runCLI(t, "check", "--root", repo, "--base", base, "--mode", "static", "--service", server.URL, "--format", "json")
	if code != 0 {
		t.Fatalf("exit %d: %s\n%s", code, out, stderr)
	}
	sent := requests()
	if len(sent) != 1 || sent[0].hasInclude || strings.Contains(sent[0].patch, "research/") {
		t.Errorf("requests = %+v; want one, without include or research files", sent)
	}
}

// A service from before include refuses the unknown field. The check is
// sent again once, without include and without the files it brought back,
// as before; it says so, and the report lists those files as excluded again.
func TestIncludeFallsBackForAServiceWithoutIt(t *testing.T) {
	for _, tc := range []struct {
		status int
		code   string
	}{
		{http.StatusUnprocessableEntity, invalidChange},
		{http.StatusBadRequest, invalidRequest},
	} {
		t.Run(tc.code, func(t *testing.T) {
			repo, base := includeRepo(t)
			server, requests := fakeIncludeService(t, base, tc.status, tc.code, "")
			code, out, stderr := runCLI(t, "check", "--root", repo, "--base", base, "--mode", "static", "--include", "research/*.py", "--service", server.URL, "--format", "json")
			if code != 0 {
				t.Fatalf("exit %d: %s\n%s", code, out, stderr)
			}
			sent := requests()
			// The newer localReview is dropped first, so include is sent
			// twice before it is given up.
			if len(sent) != 3 || !sent[0].hasInclude || !sent[1].hasInclude || sent[2].hasInclude {
				t.Fatalf("requests = %+v; want two with include, then one without", sent)
			}
			if !strings.Contains(sent[1].patch, "research/run.py") || strings.Contains(sent[2].patch, "research/") || !strings.Contains(sent[2].patch, "b/main.go") {
				t.Errorf("uploads:\n%s\n---\n%s", sent[1].patch, sent[2].patch)
			}
			if !strings.Contains(stderr, includeRefusedNotice) {
				t.Errorf("stderr lacks the fallback notice:\n%s", stderr)
			}
			var doc struct {
				Omitted []report.OmittedFile `json:"omittedFiles"`
			}
			if err := json.Unmarshal([]byte(out), &doc); err != nil {
				t.Fatal(err)
			}
			if len(doc.Omitted) != 2 {
				t.Errorf("omittedFiles = %+v; want both research files", doc.Omitted)
			}
		})
	}
}

// A refusal that is not about the request's shape is not a reason to drop
// include: it is reported as it is, after one request.
func TestIncludeDoesNotFallBackForOtherRefusals(t *testing.T) {
	repo, base := includeRepo(t)
	server, requests := fakeIncludeService(t, base, http.StatusConflict, "base_not_found", "")
	code, _, stderr := runCLI(t, "check", "--root", repo, "--base", base, "--mode", "static", "--include", "research/*.py", "--service", server.URL, "--format", "json")
	if code == 0 || len(requests()) != 1 || strings.Contains(stderr, includeRefusedNotice) {
		t.Errorf("exit=%d requests=%d\n%s", code, len(requests()), stderr)
	}
}

func TestValidateInclude(t *testing.T) {
	many := make([]string, service.MaxIncludePatterns+1)
	for i := range many {
		many[i] = "a"
	}
	for _, tc := range []struct {
		name     string
		patterns []string
		wantErr  string
	}{
		{"none", nil, ""},
		{"ok", []string{"research/**/*.py", "!research/x.py", `\#hash`}, ""},
		{"at limit", many[:service.MaxIncludePatterns], ""},
		{"too many", many, "at most 64"},
		{"blank", []string{" "}, "blank"},
		{"empty", []string{""}, "blank"},
		{"comment", []string{"#x"}, "comment"},
		{"newline", []string{"a\nb"}, "control character"},
		{"tab", []string{"a\tb"}, "control character"},
		{"long", []string{strings.Repeat("a", service.MaxIncludePatternBytes+1)}, "at most 256"},
		{"at byte limit", []string{strings.Repeat("a", service.MaxIncludePatternBytes)}, ""},
	} {
		t.Run(tc.name, func(t *testing.T) {
			err := validateInclude(tc.patterns)
			if tc.wantErr == "" {
				if err != nil {
					t.Fatalf("err = %v", err)
				}
				return
			}
			if err == nil || !strings.Contains(err.Error(), tc.wantErr) {
				t.Fatalf("err = %v; want %q", err, tc.wantErr)
			}
		})
	}
}

// An invalid --include stops the check before anything is sent.
func TestInvalidIncludeSendsNothing(t *testing.T) {
	repo, base := includeRepo(t)
	server, requests := fakeIncludeService(t, base, 0, "", "")
	code, _, stderr := runCLI(t, "check", "--root", repo, "--base", base, "--mode", "static", "--include", "#x", "--service", server.URL)
	if code == 0 || len(requests()) != 0 || !strings.Contains(stderr, "comment") {
		t.Errorf("exit=%d requests=%d\n%s", code, len(requests()), stderr)
	}
}

// A gitignore pattern can match an excluded file that the same pattern,
// read as a Git glob, does not, such as `*.json` for a nested file. Such a
// file also gets past the size filter, in the upload and the review, as the
// hosted check takes it. A binary the upload brings back is inspected.
func TestIncludeMatchesAsGitignoreOverTheSizeFilter(t *testing.T) {
	repo, base := includeRepo(t)
	writeFile(t, repo, "research/sub/data.json", `{"d":"`+strings.Repeat("x", int(gitx.MaxCheckDataBytes))+`"}`)
	writeFile(t, repo, "research/blob.bin", "\x00\x01binary")
	prepared, err := prepareCheck(&checkOptions{root: repo, base: base, mode: modeStatic, include: []string{"*.json", "*.bin"}}, config.Config{}, "", "test", "finding")
	if err != nil {
		t.Fatal(err)
	}
	if prepared.withoutInclude == nil {
		t.Fatal("request carries no include")
	}
	for _, file := range prepared.omittedFiles {
		if file.Path == "research/sub/data.json" || file.Path == "research/blob.bin" {
			t.Errorf("upload omits %+v", file)
		}
	}
	upload, _ := base64.StdEncoding.DecodeString(prepared.request.Change)
	if !strings.Contains(string(upload), "b/research/sub/data.json") {
		t.Error("upload lacks research/sub/data.json")
	}
	if got := runGit(t, repo, "diff", "--name-only", base, prepared.reviewTree); !strings.Contains(got, "research/sub/data.json") {
		t.Errorf("review reads %q; want research/sub/data.json", got)
	}
	if !slices.ContainsFunc(prepared.binaryFiles, func(f report.BinaryFile) bool { return f.Path == "research/blob.bin" }) {
		t.Errorf("binaryFiles = %+v; want research/blob.bin", prepared.binaryFiles)
	}
}
