package cli

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"sort"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/BrokkAi/slopcop/internal/service"
)

// auditRepo is a pushed-looking repository with two source directories, docs,
// a scratch folder and a binary file, all committed.
func auditRepo(t *testing.T) string {
	t.Helper()
	repo := newRepo(t, "https://github.com/BrokkAi/slopcop.git")
	writeFile(t, repo, "server/billing/charge.go", "package billing\n\nfunc Charge() {}\n")
	writeFile(t, repo, "server/billing/refund.go", "package billing\n\nfunc Refund() {}\n")
	writeFile(t, repo, "server/auth/login.go", "package auth\n\nfunc Login() {}\n")
	writeFile(t, repo, "client/app.ts", "export const app = 1\n")
	writeFile(t, repo, "docs/guide.md", "# Guide\n")
	writeFile(t, repo, "scratch/notes.md", "todo\n")
	writeFile(t, repo, "assets/logo.png", "\x89PNG\x00\x00binary")
	runGit(t, repo, "add", "-A")
	runGit(t, repo, "commit", "-qm", "code")
	return repo
}

// auditServer answers every check clean and records each request.
func auditServer(t *testing.T, answer func(request service.Request) string) (*httptest.Server, func() []service.Request) {
	t.Helper()
	var lock sync.Mutex
	var requests []service.Request
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != "/v1/check" {
			http.NotFound(w, r)
			return
		}
		var request service.Request
		if err := json.NewDecoder(r.Body).Decode(&request); err != nil {
			t.Error(err)
		}
		lock.Lock()
		requests = append(requests, request)
		lock.Unlock()
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write([]byte(answer(request)))
	}))
	t.Cleanup(server.Close)
	return server, func() []service.Request {
		lock.Lock()
		defer lock.Unlock()
		return append([]service.Request(nil), requests...)
	}
}

func cleanAudit(request service.Request) string {
	return fmt.Sprintf(`{"status":"clean","applied":true,"baseCommit":%q,"summary":{"files":0,"auditedFiles":%d,"findings":0,"newFindings":0,"failOn":"never"},"findings":[],"incomplete":[]}`,
		request.BaseCommit, len(request.AuditPaths))
}

func auditPlanOf(t *testing.T, args ...string) auditPlan {
	t.Helper()
	code, out, stderr := runCLI(t, append([]string{"audit", "--plan", "--format", "json"}, args...)...)
	if code != 0 {
		t.Fatalf("plan exit %d: %s\n%s", code, out, stderr)
	}
	var plan auditPlan
	if err := json.Unmarshal([]byte(out), &plan); err != nil {
		t.Fatalf("%v\n%s", err, out)
	}
	return plan
}

// A plan names what an audit would send and reaches no service.
func TestAuditPlanSendsNothingAndSaysWhatIsInScope(t *testing.T) {
	isolateUserConfig(t)
	repo := auditRepo(t)
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		t.Errorf("a plan reached the service: %s", r.URL.Path)
	}))
	defer server.Close()
	plan := auditPlanOf(t, "--root", repo, "--service", server.URL)
	if plan.Checks != 1 || len(plan.Slices) != 1 {
		t.Fatalf("checks = %d, slices = %d, want one slice for a small repository", plan.Checks, len(plan.Slices))
	}
	// README.md, three Go files, one TypeScript file and two Markdown files.
	if plan.Files != 7 || plan.Slices[0].Files != 7 {
		t.Errorf("files = %d (slice %d), want 7", plan.Files, plan.Slices[0].Files)
	}
	if plan.SkippedFiles != 1 || plan.Skipped[0].Path != "assets/logo.png" || plan.Skipped[0].Reason != auditSkipBinary {
		t.Errorf("skipped = %+v, want the binary file", plan.Skipped)
	}
	extensions := map[string]int{}
	for _, row := range plan.ByExtension {
		extensions[row.Path] = row.Files
	}
	if extensions[".go"] != 3 || extensions[".md"] != 3 {
		t.Errorf("by extension = %v", extensions)
	}
	patterns := map[string]string{}
	for _, row := range plan.ByDirectory {
		patterns[row.Path] = row.Pattern
	}
	if patterns["scratch"] != "scratch/**" || patterns["(root)"] != "" {
		t.Errorf("directory patterns = %v", patterns)
	}
	if plan.Slices[0].Paths != nil {
		t.Errorf("a plan lists every file only under --verbose: %v", plan.Slices[0].Paths)
	}
}

// What the repository's [check] exclude and --exclude leave out is not
// audited, and the plan reads an uncommitted config, as a check does.
func TestAuditLeavesExcludedPathsOut(t *testing.T) {
	isolateUserConfig(t)
	repo := auditRepo(t)
	writeFile(t, repo, ".slopcop/config.toml", "[check]\nexclude = [\"scratch/**\"]\n")
	plan := auditPlanOf(t, "--root", repo, "--exclude", "*.md", "--verbose")
	if plan.ExcludedFiles != 3 {
		t.Errorf("excluded = %d, want scratch/notes.md, docs/guide.md and README.md", plan.ExcludedFiles)
	}
	if !plan.HasCheck || len(plan.Exclude) != 1 || plan.Exclude[0] != "scratch/**" {
		t.Errorf("exclude = %v (hasCheck %v)", plan.Exclude, plan.HasCheck)
	}
	for _, name := range plan.Slices[0].Paths {
		if strings.HasSuffix(name, ".md") || strings.HasPrefix(name, ".slopcop/") {
			t.Errorf("%s is audited", name)
		}
	}
	if plan.ChangeFiles != 1 {
		t.Errorf("changeFiles = %d, want the uncommitted config", plan.ChangeFiles)
	}
}

// A module map decides the slices, first match winning; files no module
// matches are grouped by directory.
func TestAuditSlicesAlongTheModuleMap(t *testing.T) {
	isolateUserConfig(t)
	repo := auditRepo(t)
	writeFile(t, repo, ".slopcop/audit-modules.json", `{"modules":[
		{"name":"billing","description":"Money moves here.","paths":["server/billing/**"]},
		{"name":"server","paths":["server"]}]}`)
	// A budget of two files keeps each module in its own slice.
	plan := auditPlanOf(t, "--root", repo, "--max-files", "2", "--verbose")
	if plan.ModuleMap != auditModulesPath || plan.UnmappedFiles == nil || *plan.UnmappedFiles != 4 {
		t.Fatalf("module map %q, unmapped %v", plan.ModuleMap, plan.UnmappedFiles)
	}
	first := plan.Slices[0]
	if first.Name != "01-billing" || len(first.Modules) != 1 || first.Modules[0].Description != "Money moves here." {
		t.Errorf("first slice = %+v", first)
	}
	if strings.Join(first.Paths, " ") != "server/billing/charge.go server/billing/refund.go" {
		t.Errorf("billing paths = %v", first.Paths)
	}
	// The rest of server/ falls to the broader module, and shares its slice
	// with whatever else fits.
	if second := plan.Slices[1]; !strings.Contains(strings.Join(second.Paths, " "), "server/auth/login.go") || second.Modules[0].Name != "server" {
		t.Errorf("second slice = %+v", second)
	}
	seen := map[string]bool{}
	for _, slice := range plan.Slices {
		if slice.Files > 2 {
			t.Errorf("%s holds %d files, over the budget", slice.Name, slice.Files)
		}
		for _, name := range slice.Paths {
			if seen[name] {
				t.Errorf("%s is in two slices", name)
			}
			seen[name] = true
		}
	}
	if len(seen) != plan.Files {
		t.Errorf("slices hold %d files, plan says %d", len(seen), plan.Files)
	}
}

// Each slice goes out as one check that names its files and carries no
// change, and the audit never approves the tree for push.
func TestAuditSendsOneCheckPerSlice(t *testing.T) {
	isolateUserConfig(t)
	repo := auditRepo(t)
	head := runGit(t, repo, "rev-parse", "HEAD")
	server, requests := auditServer(t, cleanAudit)
	code, out, stderr := runCLI(t, "audit", "--root", repo, "--base-exact", head, "--service", server.URL, "--format", "json", "--max-files", "3")
	if code != 0 {
		t.Fatalf("exit %d: %s\n%s", code, out, stderr)
	}
	var result auditReport
	if err := json.Unmarshal([]byte(out), &result); err != nil {
		t.Fatalf("%v\n%s", err, out)
	}
	sent := requests()
	if len(sent) != len(result.Slices) || len(sent) < 3 {
		t.Fatalf("%d requests for %d slices", len(sent), len(result.Slices))
	}
	var audited []string
	for _, request := range sent {
		if request.Change != "" || request.BaseCommit != head || request.AddRepository {
			t.Errorf("request = %+v, want an empty change at HEAD", request)
		}
		if len(request.AuditPaths) == 0 || len(request.AuditPaths) > 3 || !sort.StringsAreSorted(request.AuditPaths) {
			t.Errorf("auditPaths = %v", request.AuditPaths)
		}
		if request.FailOn != "never" {
			t.Errorf("failOn = %q, want an audit's default", request.FailOn)
		}
		audited = append(audited, request.AuditPaths...)
	}
	sort.Strings(audited)
	want := "README.md client/app.ts docs/guide.md scratch/notes.md server/auth/login.go server/billing/charge.go server/billing/refund.go"
	if strings.Join(audited, " ") != want {
		t.Errorf("audited %v", audited)
	}
	if result.Status != "clean" || result.Summary.Checks != len(sent) || result.Summary.Planned != len(sent) || len(result.Remaining) != 0 {
		t.Errorf("result = %+v", result)
	}
	var slice struct {
		Status  string `json:"status"`
		Summary struct {
			AuditedFiles int `json:"auditedFiles"`
		} `json:"summary"`
		Approved bool `json:"approved"`
	}
	if err := json.Unmarshal(result.Slices[0].Report, &slice); err != nil {
		t.Fatal(err)
	}
	if slice.Status != "clean" || slice.Summary.AuditedFiles == 0 || slice.Approved {
		t.Errorf("slice report = %s", result.Slices[0].Report)
	}
	if refs := runGit(t, repo, "for-each-ref", "refs/slopcop"); refs != "" {
		t.Errorf("an audit recorded review state: %s", refs)
	}
}

// --max-checks stops the run and names the slices left, and --slice runs one
// of them by name.
func TestAuditStopsAtMaxChecksAndRunsANamedSlice(t *testing.T) {
	isolateUserConfig(t)
	repo := auditRepo(t)
	server, requests := auditServer(t, cleanAudit)
	base := []string{"audit", "--root", repo, "--service", server.URL, "--format", "json", "--max-files", "3"}
	code, out, stderr := runCLI(t, append(base, "--max-checks", "1")...)
	if code != 0 {
		t.Fatalf("exit %d: %s\n%s", code, out, stderr)
	}
	var first auditReport
	if err := json.Unmarshal([]byte(out), &first); err != nil {
		t.Fatal(err)
	}
	if len(requests()) != 1 || len(first.Slices) != 1 || len(first.Remaining) < 2 || first.Summary.Planned != 1+len(first.Remaining) {
		t.Fatalf("first run = %+v after %d requests", first, len(requests()))
	}
	if !strings.Contains(stderr, first.Remaining[0]) {
		t.Errorf("stderr does not name the slices left: %s", stderr)
	}
	code, out, stderr = runCLI(t, append(base, "--slice", first.Remaining[0])...)
	if code != 0 {
		t.Fatalf("exit %d: %s\n%s", code, out, stderr)
	}
	var second auditReport
	if err := json.Unmarshal([]byte(out), &second); err != nil {
		t.Fatal(err)
	}
	if len(second.Slices) != 1 || second.Slices[0].Name != first.Remaining[0] || len(requests()) != 2 {
		t.Errorf("second run = %+v after %d requests", second, len(requests()))
	}
	if code, _, stderr := runCLI(t, append(base, "--slice", "99-nowhere")...); code == 0 || !strings.Contains(stderr, "no slice") {
		t.Errorf("an unknown slice exited %d: %s", code, stderr)
	}
}

// Findings in audited files are the audit's result: they set the status, and
// the exit only under a --fail-on the caller passed.
func TestAuditReportsFindingsWithoutFailingByDefault(t *testing.T) {
	isolateUserConfig(t)
	repo := auditRepo(t)
	server, _ := auditServer(t, func(request service.Request) string {
		return fmt.Sprintf(`{"status":"clean","applied":true,"baseCommit":%q,
			"summary":{"files":0,"auditedFiles":%d,"findings":1,"newFindings":1,"failOn":%q},
			"findings":[{"id":"f1","policyId":"local","severity":"warning","certainty":"definite","path":"server/auth/login.go","startLine":3,"endLine":3,"title":"example","new":true}],
			"incomplete":[]}`, request.BaseCommit, len(request.AuditPaths), request.FailOn)
	})
	code, out, stderr := runCLI(t, "audit", "--root", repo, "--service", server.URL, "--format", "json")
	if code != 0 {
		t.Fatalf("exit %d: %s\n%s", code, out, stderr)
	}
	var result auditReport
	if err := json.Unmarshal([]byte(out), &result); err != nil {
		t.Fatal(err)
	}
	if result.Status != "findings" || result.Summary.NewFindings != 1 {
		t.Errorf("result = %+v", result)
	}
	code, out, _ = runCLI(t, "audit", "--root", repo, "--service", server.URL)
	if code != 0 || !strings.Contains(out, "== 01-") || !strings.Contains(out, "server/auth/login.go") || !strings.Contains(out, "Audit: sent 1 of 1 check, 1 finding.") {
		t.Errorf("human report (exit %d):\n%s", code, out)
	}
}

// A slice the service could not finish makes the whole audit exit 2, and is
// counted so the audit is never read as clean.
func TestAuditWithAnIncompleteSliceExitsTwo(t *testing.T) {
	isolateUserConfig(t)
	repo := auditRepo(t)
	server, _ := auditServer(t, func(request service.Request) string {
		return fmt.Sprintf(`{"status":"incomplete","applied":true,"baseCommit":%q,
			"summary":{"files":0,"auditedFiles":%d,"findings":0,"newFindings":0,"incompletePolicies":1,"failOn":"never"},
			"findings":[],"incomplete":[{"policyId":"slow","reason":"timed_out"}]}`, request.BaseCommit, len(request.AuditPaths))
	})
	code, out, stderr := runCLI(t, "audit", "--root", repo, "--service", server.URL, "--format", "json")
	if code != service.ExitIncomplete {
		t.Fatalf("exit %d: %s\n%s", code, out, stderr)
	}
	var result auditReport
	if err := json.Unmarshal([]byte(out), &result); err != nil {
		t.Fatal(err)
	}
	if result.Status != "incomplete" || result.Summary.Incomplete != 1 {
		t.Errorf("result = %+v", result)
	}
}

// Findings outrank incompleteness in the exit code, so a slice with both
// still counts as incomplete in the summary an agent retries from.
func TestAuditCountsAnIncompleteSliceThatAlsoHasFindings(t *testing.T) {
	isolateUserConfig(t)
	repo := auditRepo(t)
	server, _ := auditServer(t, func(request service.Request) string {
		return fmt.Sprintf(`{"status":"findings","applied":true,"baseCommit":%q,
			"summary":{"files":0,"auditedFiles":%d,"findings":1,"newFindings":1,"incompletePolicies":1,"failOn":"warning"},
			"findings":[{"id":"f1","policyId":"local","severity":"warning","certainty":"definite","path":"server/auth/login.go","startLine":3,"endLine":3,"title":"example","new":true}],
			"incomplete":[{"policyId":"slow","reason":"timed_out"}]}`, request.BaseCommit, len(request.AuditPaths))
	})
	code, out, stderr := runCLI(t, "audit", "--root", repo, "--service", server.URL, "--format", "json", "--fail-on", "warning")
	if code != service.ExitFindings {
		t.Fatalf("exit %d: %s\n%s", code, out, stderr)
	}
	var result auditReport
	if err := json.Unmarshal([]byte(out), &result); err != nil {
		t.Fatal(err)
	}
	if result.Status != "findings" || result.Summary.Incomplete != 1 {
		t.Errorf("result = %+v", result)
	}
}

// A service that answers without accounting for the named files checked
// something else: the slice is not audited, and the audit is not clean.
func TestAuditOfAServiceThatDidNotAuditTheFilesIsIncomplete(t *testing.T) {
	isolateUserConfig(t)
	repo := auditRepo(t)
	server, _ := auditServer(t, func(request service.Request) string {
		return fmt.Sprintf(`{"status":"clean","applied":true,"baseCommit":%q,"summary":{"files":0,"findings":0,"newFindings":0,"failOn":"never"},"findings":[],"incomplete":[]}`, request.BaseCommit)
	})
	code, out, stderr := runCLI(t, "audit", "--root", repo, "--service", server.URL, "--format", "json")
	if code != service.ExitIncomplete || !strings.Contains(stderr, "is not audited") {
		t.Fatalf("exit %d: %s\n%s", code, out, stderr)
	}
	var result auditReport
	if err := json.Unmarshal([]byte(out), &result); err != nil {
		t.Fatal(err)
	}
	if result.Status != "incomplete" || result.Summary.Incomplete != 1 || result.Slices[0].Status != "incomplete" {
		t.Errorf("result = %+v", result)
	}
}

// The result says what was left out, so a clean audit is not read as
// covering files it never sent, and source a .gitattributes line calls
// binary is still audited.
func TestAuditResultNamesWhatWasLeftOut(t *testing.T) {
	isolateUserConfig(t)
	repo := auditRepo(t)
	writeFile(t, repo, ".gitattributes", "*.go binary\n*.ts -diff\n")
	runGit(t, repo, "add", "-A")
	runGit(t, repo, "commit", "-qm", "attributes")
	server, requests := auditServer(t, cleanAudit)
	code, out, stderr := runCLI(t, "audit", "--root", repo, "--service", server.URL, "--format", "json", "--exclude", "scratch/**")
	if code != 0 {
		t.Fatalf("exit %d: %s\n%s", code, out, stderr)
	}
	var result auditReport
	if err := json.Unmarshal([]byte(out), &result); err != nil {
		t.Fatal(err)
	}
	scope := result.Scope
	if scope.ExcludedFiles != 1 || scope.SkippedFiles != 1 || scope.Skipped[0].Path != "assets/logo.png" {
		t.Errorf("scope = %+v", scope)
	}
	audited := strings.Join(requests()[0].AuditPaths, " ")
	for _, name := range []string{"server/auth/login.go", "client/app.ts"} {
		if !strings.Contains(audited, name) {
			t.Errorf("%s was left out by a .gitattributes line: %s", name, audited)
		}
	}
	if strings.Contains(audited, "logo.png") || strings.Contains(audited, "scratch/") {
		t.Errorf("audited %s", audited)
	}
	code, out, _ = runCLI(t, "audit", "--root", repo, "--service", server.URL, "--exclude", "scratch/**")
	if code != 0 || !strings.Contains(out, "Not audited: 1 file excluded, 1 file skipped") {
		t.Errorf("human report (exit %d):\n%s", code, out)
	}
}

// An audit sends several billed checks, so it never adds a repository the
// way a single check does: a person runs `slopcop enable` first.
func TestAuditDoesNotAddARepository(t *testing.T) {
	isolateUserConfig(t)
	repo := auditRepo(t)
	original := checkRepository
	checkRepository = func(context.Context, *service.Client, string) (statusRepository, error) {
		return statusRepository{State: statusNotAdded}, nil
	}
	t.Cleanup(func() { checkRepository = original })
	server, requests := auditServer(t, cleanAudit)
	code, _, stderr := runCLI(t, "audit", "--root", repo, "--service", server.URL)
	if code != service.ExitNeedsPerson || !strings.Contains(stderr, "slopcop enable") {
		t.Errorf("exit %d: %s", code, stderr)
	}
	if len(requests()) != 0 {
		t.Errorf("the audit sent %d checks for a repository the workspace has not added", len(requests()))
	}
}

func TestAuditFilesSplitByDirectoryThenByFile(t *testing.T) {
	file := func(name string, size int64) auditFile { return auditFile{path: name, bytes: size} }
	files := []auditFile{
		file("pkg/a/one.go", 40), file("pkg/a/two.go", 40), file("pkg/a/three.go", 40),
		file("pkg/b/one.go", 30), file("pkg/c.go", 10),
	}
	budget := auditBudget{bytes: 100, files: 10}
	pieces, unmapped, err := auditPieces(files, nil, budget)
	if err != nil {
		t.Fatal(err)
	}
	if len(unmapped) != len(files) || !sort.StringsAreSorted(unmapped) {
		t.Errorf("unmapped = %v", unmapped)
	}
	total := 0
	for _, piece := range pieces {
		if !budget.fits(piece.files) {
			t.Errorf("a piece is over the budget: %+v", piece.files)
		}
		total += len(piece.files)
	}
	if total != len(files) {
		t.Errorf("pieces hold %d files, want %d", total, len(files))
	}
	// pkg/a alone is 120 bytes, so it is cut by file; packing then fills
	// slices with consecutive pieces.
	slices := packAuditSlices(pieces, budget, true)
	if len(slices) != 2 {
		t.Fatalf("slices = %+v", slices)
	}
	for _, slice := range slices {
		if slice.Bytes > budget.bytes {
			t.Errorf("%s holds %d bytes", slice.Name, slice.Bytes)
		}
	}
	if _, _, err := auditPieces(files, nil, auditBudget{}); err == nil {
		t.Error("a budget with no room planned an audit")
	}
}

func TestAuditModulePathsAreGlobsOrDirectories(t *testing.T) {
	matcher := newAuditMatcher([]string{"server/billing/**", "client/", "migrations/*billing*", "./tools"})
	for name, want := range map[string]bool{
		"server/billing/charge.go":     true,
		"server/billing/sub/refund.go": true,
		"server/auth/login.go":         false,
		"client/app.ts":                true,
		"clients/app.ts":               false,
		"migrations/001_billing.sql":   true,
		"migrations/002_users.sql":     false,
		"tools/gen.py":                 true,
	} {
		if got := matcher.match(name); got != want {
			t.Errorf("match(%q) = %v, want %v", name, got, want)
		}
	}
}

func TestAuditExitRanksLikeACheck(t *testing.T) {
	for _, tc := range []struct{ a, b, want int }{
		{service.ExitClean, service.ExitPending, service.ExitPending},
		{service.ExitPending, service.ExitIncomplete, service.ExitIncomplete},
		{service.ExitIncomplete, service.ExitNeedsPerson, service.ExitNeedsPerson},
		{service.ExitNeedsPerson, service.ExitFindings, service.ExitFindings},
		{service.ExitFindings, service.ExitClean, service.ExitFindings},
	} {
		if got := auditExit(tc.a, tc.b); got != tc.want {
			t.Errorf("auditExit(%d, %d) = %d, want %d", tc.a, tc.b, got, tc.want)
		}
	}
}

// busyAuditServer answers POST /v1/check with answer, and a poll by id with
// poll, recording what it was asked.
func busyAuditServer(t *testing.T, answer func(w http.ResponseWriter, request service.Request, post int), poll func(w http.ResponseWriter, get int)) (*httptest.Server, func() (posts, gets int)) {
	t.Helper()
	var lock sync.Mutex
	posts, gets := 0, 0
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		lock.Lock()
		defer lock.Unlock()
		switch {
		case r.Method == http.MethodPost && r.URL.Path == "/v1/check":
			var request service.Request
			if err := json.NewDecoder(r.Body).Decode(&request); err != nil {
				t.Error(err)
			}
			posts++
			answer(w, request, posts)
		case r.Method == http.MethodGet && strings.HasPrefix(r.URL.Path, "/v1/check/"):
			gets++
			poll(w, gets)
		default:
			http.NotFound(w, r)
		}
	}))
	t.Cleanup(server.Close)
	return server, func() (int, int) {
		lock.Lock()
		defer lock.Unlock()
		return posts, gets
	}
}

func rateLimited(w http.ResponseWriter, seconds string) {
	w.Header().Set("Retry-After", seconds)
	w.WriteHeader(http.StatusTooManyRequests)
	_, _ = w.Write([]byte(`{"code":"rate_limited","message":"Too many requests.","remedy":"Wait and retry.","retryable":true}`))
}

func auditReportOf(t *testing.T, out string) auditReport {
	t.Helper()
	var result auditReport
	if err := json.Unmarshal([]byte(out), &result); err != nil {
		t.Fatalf("%v\n%s", err, out)
	}
	return result
}

// A slice the service refuses as rate_limited is sent again after the wait
// the service named, and its answer is the slice's result.
func TestAuditSendsARateLimitedSliceAgainAfterTheWait(t *testing.T) {
	isolateUserConfig(t)
	repo := auditRepo(t)
	server, asked := busyAuditServer(t, func(w http.ResponseWriter, request service.Request, post int) {
		if post == 1 {
			rateLimited(w, "1")
			return
		}
		_, _ = w.Write([]byte(cleanAudit(request)))
	}, func(w http.ResponseWriter, _ int) { http.NotFound(w, nil) })
	code, out, stderr := runCLI(t, "audit", "server/auth", "--root", repo, "--service", server.URL, "--format", "json")
	if code != 0 {
		t.Fatalf("exit %d: %s\n%s", code, out, stderr)
	}
	result := auditReportOf(t, out)
	if posts, _ := asked(); posts != 2 || result.Status != "clean" || result.Summary.Failed != 0 {
		t.Errorf("result = %+v after %d posts", result, posts)
	}
}

// A slice still rate-limited when --timeout runs out never started: it is
// pending, named for --slice, not a failure.
func TestAuditCountsASliceStillRateLimitedAsNotStarted(t *testing.T) {
	isolateUserConfig(t)
	repo := auditRepo(t)
	server, asked := busyAuditServer(t, func(w http.ResponseWriter, _ service.Request, _ int) {
		rateLimited(w, "300")
	}, func(w http.ResponseWriter, _ int) { http.NotFound(w, nil) })
	code, out, stderr := runCLI(t, "audit", "server/auth", "--root", repo, "--service", server.URL, "--format", "json", "--timeout", "30s")
	if code != service.ExitPending {
		t.Fatalf("exit %d: %s\n%s", code, out, stderr)
	}
	result := auditReportOf(t, out)
	if result.Status != "pending" || result.Summary.Failed != 0 || result.Summary.Pending != 1 || result.Summary.NotStarted != 1 {
		t.Errorf("result = %+v", result)
	}
	var slice struct {
		Status     string `json:"status"`
		RetryAfter int    `json:"retryAfter"`
	}
	if err := json.Unmarshal(result.Slices[0].Report, &slice); err != nil {
		t.Fatal(err)
	}
	if slice.Status != "pending" || slice.RetryAfter != 300 {
		t.Errorf("slice report = %s", result.Slices[0].Report)
	}
	if !strings.Contains(stderr, "--slice") || !strings.Contains(stderr, result.Slices[0].Name) {
		t.Errorf("stderr does not say which slice to send again: %s", stderr)
	}
	if posts, _ := asked(); posts != 1 {
		t.Errorf("sent %d times though the wait outlasts --timeout", posts)
	}
	code, out, _ = runCLI(t, "audit", "server/auth", "--root", repo, "--service", server.URL, "--timeout", "30s")
	if code != service.ExitPending || !strings.Contains(out, "1 not started (rate-limited)") || strings.Contains(out, "still running") {
		t.Errorf("human report (exit %d):\n%s", code, out)
	}
}

// A slice the service admitted keeps being asked for until it answers, past
// a rate_limited poll, instead of being left pending after one wait.
func TestAuditWaitsForAnAdmittedSlicePastARateLimitedPoll(t *testing.T) {
	isolateUserConfig(t)
	repo := auditRepo(t)
	var admitted service.Request
	server, asked := busyAuditServer(t, func(w http.ResponseWriter, request service.Request, _ int) {
		admitted = request
		w.Header().Set("Retry-After", "1")
		w.WriteHeader(http.StatusServiceUnavailable)
		_, _ = w.Write([]byte(`{"code":"check_running","message":"Still running.","remedy":"Wait.","retryable":true,"checkId":"c1"}`))
	}, func(w http.ResponseWriter, get int) {
		switch get {
		case 1:
			rateLimited(w, "1")
		case 2:
			w.Header().Set("Retry-After", "1")
			w.WriteHeader(http.StatusServiceUnavailable)
			_, _ = w.Write([]byte(`{"code":"check_running","message":"Still running.","remedy":"Wait.","retryable":true,"checkId":"c1"}`))
		default:
			_, _ = w.Write([]byte(cleanAudit(admitted)))
		}
	})
	code, out, stderr := runCLI(t, "audit", "server/auth", "--root", repo, "--service", server.URL, "--format", "json")
	if code != 0 {
		t.Fatalf("exit %d: %s\n%s", code, out, stderr)
	}
	result := auditReportOf(t, out)
	posts, gets := asked()
	if result.Status != "clean" || result.Summary.Pending != 0 || posts != 1 || gets != 3 {
		t.Errorf("result = %+v after %d posts and %d polls", result, posts, gets)
	}
}

// The pacer lets limit requests go in a window, holds the next until the
// oldest leaves it, holds every request through a rate_limited wait, and
// gives up at once on a wait that outlasts the deadline.
func TestAuditPacerKeepsUnderTheLimit(t *testing.T) {
	now := time.Now()
	var slept []time.Duration
	pacer := newAuditPacer(2, time.Minute)
	pacer.now = func() time.Time { return now }
	pacer.sleep = func(_ context.Context, d time.Duration) error {
		slept = append(slept, d)
		now = now.Add(d)
		return nil
	}
	ctx := context.Background()
	for range 2 {
		if err := pacer.Wait(ctx); err != nil {
			t.Fatal(err)
		}
	}
	now = now.Add(10 * time.Second)
	if err := pacer.Wait(ctx); err != nil || len(slept) != 1 || slept[0] != 50*time.Second {
		t.Fatalf("third request slept %v (%v), want 50s", slept, err)
	}
	pacer.Limited(30 * time.Second)
	slept = nil
	if err := pacer.Wait(ctx); err != nil || len(slept) == 0 || slept[0] != 30*time.Second {
		t.Fatalf("request after rate_limited slept %v (%v), want 30s first", slept, err)
	}
	pacer.Limited(time.Hour)
	short, cancel := context.WithDeadline(ctx, time.Now().Add(time.Minute))
	defer cancel()
	slept = nil
	if err := pacer.Wait(short); !errors.Is(err, context.DeadlineExceeded) || len(slept) != 0 {
		t.Errorf("a wait past the deadline = %v after sleeping %v", err, slept)
	}
}

// An excluded file that shipping code embeds is product code, and the plan
// says so. A test that embeds its fixtures is not warned about.
func TestAuditPlanWarnsWhenAnExcludedFileIsEmbedded(t *testing.T) {
	isolateUserConfig(t)
	repo := auditRepo(t)
	writeFile(t, repo, "server/prompt/prompt.go", "package prompt\n\nimport _ \"embed\"\n\n//go:embed rubric.md \"skills/*\"\nvar rubric string\n")
	writeFile(t, repo, "server/prompt/rubric.md", "# Rubric\n")
	writeFile(t, repo, "server/prompt/skills/a/SKILL.md", "# Skill\n")
	writeFile(t, repo, "server/prompt/prompt_test.go", "package prompt\n\n//go:embed testdata/case.md\nvar golden string\n")
	writeFile(t, repo, "server/prompt/testdata/case.md", "case\n")
	writeFile(t, repo, "runner/src/lib.rs", "const TEMPLATE: &str = include_str!(\"../template.md\");\n")
	writeFile(t, repo, "runner/template.md", "template\n")
	writeFile(t, repo, "site/src/page.ts", "import text from \"../content/intro.md?raw\";\n")
	writeFile(t, repo, "site/content/intro.md", "intro\n")
	writeFile(t, repo, "site/content/other.md", "not embedded\n")
	writeFile(t, repo, ".slopcop/config.toml", "[check]\nexclude = [\"*.md\"]\n")
	runGit(t, repo, "add", "-A")
	runGit(t, repo, "commit", "-qm", "embeds")
	plan := auditPlanOf(t, "--root", repo)
	got := map[string]string{}
	for _, file := range plan.EmbeddedExcluded {
		got[file.Path] = file.By
	}
	want := map[string]string{
		"server/prompt/rubric.md":         "go:embed in server/prompt/prompt.go:5",
		"server/prompt/skills/a/SKILL.md": "go:embed in server/prompt/prompt.go:5",
		"runner/template.md":              "include_str! in runner/src/lib.rs:1",
		"site/content/intro.md":           "?raw import in site/src/page.ts:1",
	}
	if len(got) != len(want) {
		t.Errorf("embedded = %v, want %v", got, want)
	}
	for name, by := range want {
		if got[name] != by {
			t.Errorf("%s: by %q, want %q", name, got[name], by)
		}
	}
	code, out, stderr := runCLI(t, "audit", "--plan", "--root", repo)
	if code != 0 || !strings.Contains(out, "Warning: code that ships embeds 4 files") || !strings.Contains(out, "server/prompt/rubric.md (go:embed") {
		t.Errorf("exit %d, plan:\n%s\n%s", code, out, stderr)
	}
}

// A slice an earlier run sent is not named as left to send, and the plan
// says when it went.
func TestAuditRemembersTheSlicesEarlierRunsSent(t *testing.T) {
	isolateUserConfig(t)
	repo := auditRepo(t)
	server, requests := auditServer(t, cleanAudit)
	base := []string{"audit", "--root", repo, "--service", server.URL, "--format", "json", "--workspace", "0b5e7d2c-4f1a-4c3e-9a8b-6d2f1e0c7a54", "--max-files", "3"}
	code, out, stderr := runCLI(t, append(base, "--max-checks", "1")...)
	if code != 0 {
		t.Fatalf("exit %d: %s\n%s", code, out, stderr)
	}
	first := auditReportOf(t, out)
	if len(first.Remaining) < 2 || len(first.SentEarlier) != 0 {
		t.Fatalf("first run = %+v", first)
	}
	sentFirst := first.Slices[0].Name
	code, out, stderr = runCLI(t, append(base, "--slice", first.Remaining[0])...)
	if code != 0 {
		t.Fatalf("exit %d: %s\n%s", code, out, stderr)
	}
	second := auditReportOf(t, out)
	if strings.Join(second.SentEarlier, " ") != sentFirst || len(second.Remaining) != len(first.Remaining)-1 {
		t.Errorf("second run: sent earlier %v, remaining %v", second.SentEarlier, second.Remaining)
	}
	for _, name := range second.Remaining {
		if name == sentFirst || name == first.Remaining[0] {
			t.Errorf("%s is named as not sent", name)
		}
	}
	if strings.Contains(stderr, "not sent yet: "+sentFirst) || !strings.Contains(stderr, "sent by an earlier run: "+sentFirst) {
		t.Errorf("stderr misnames what was sent: %s", stderr)
	}
	plan := auditPlanOf(t, "--root", repo, "--service", server.URL, "--workspace", "0b5e7d2c-4f1a-4c3e-9a8b-6d2f1e0c7a54", "--max-files", "3")
	sent := 0
	for _, slice := range plan.Slices {
		if slice.Sent != nil {
			sent++
			if slice.Sent.Status != "clean" || slice.Sent.At.IsZero() {
				t.Errorf("%s sent = %+v", slice.Name, slice.Sent)
			}
		}
	}
	if sent != 2 || len(requests()) != 2 {
		t.Errorf("plan marks %d slices sent after %d requests", sent, len(requests()))
	}
}

// The audit report names the workspace its checks were billed to.
func TestAuditReportNamesTheWorkspace(t *testing.T) {
	isolateUserConfig(t)
	repo := auditRepo(t)
	server, _ := auditServer(t, cleanAudit)
	workspace := "0b5e7d2c-4f1a-4c3e-9a8b-6d2f1e0c7a54"
	code, out, stderr := runCLI(t, "audit", "--root", repo, "--service", server.URL, "--format", "json", "--workspace", workspace)
	if code != 0 {
		t.Fatalf("exit %d: %s\n%s", code, out, stderr)
	}
	result := auditReportOf(t, out)
	if result.Workspace == nil || result.Workspace.ID != workspace || result.Workspace.Source != sourceFlag {
		t.Errorf("workspace = %+v", result.Workspace)
	}
	if !strings.Contains(stderr, "in workspace "+workspace) {
		t.Errorf("stderr does not name the workspace: %s", stderr)
	}
	plan := auditPlanOf(t, "--root", repo, "--workspace", "Acme")
	if plan.Workspace == nil || plan.Workspace.Name != "Acme" {
		t.Errorf("plan workspace = %+v", plan.Workspace)
	}
}

// With a module map, the plan lists the files no module matched and keeps
// configError, empty, in its JSON.
func TestAuditPlanListsUnmappedFilesAndKeepsConfigError(t *testing.T) {
	isolateUserConfig(t)
	repo := auditRepo(t)
	writeFile(t, repo, ".slopcop/audit-modules.json", `{"modules":[{"name":"server","paths":["server"]}]}`)
	code, out, stderr := runCLI(t, "audit", "--plan", "--format", "json", "--root", repo)
	if code != 0 {
		t.Fatalf("exit %d: %s", code, stderr)
	}
	var raw map[string]any
	if err := json.Unmarshal([]byte(out), &raw); err != nil {
		t.Fatal(err)
	}
	if value, ok := raw["configError"]; !ok || value != "" {
		t.Errorf("configError = %v (present %v)", value, ok)
	}
	plan := auditPlanOf(t, "--root", repo)
	if strings.Join(plan.Unmapped, " ") != "README.md client/app.ts docs/guide.md scratch/notes.md" {
		t.Errorf("unmapped = %v", plan.Unmapped)
	}
	if _, out, _ := runCLI(t, "audit", "--plan", "--root", repo); !strings.Contains(out, "4 files matched no module: README.md, client/app.ts") {
		t.Errorf("plan:\n%s", out)
	}
}

// Packing backfills: a small piece after a nearly full slice joins an
// earlier slice with room, and filling across pieces wins when it saves a
// check.
func TestAuditPackingSavesChecks(t *testing.T) {
	file := func(name string, size int64) auditFile { return auditFile{path: name, bytes: size} }
	piece := func(label string, files ...auditFile) auditPiece {
		return auditPiece{label: label, module: &auditModule{Name: label}, files: files}
	}
	budget := auditBudget{bytes: 100, files: 10}
	// First fit: the 10-byte piece fills the room the first slice left.
	slices := packAuditSlices([]auditPiece{
		piece("a", file("a/1", 60)), piece("b", file("b/1", 90)), piece("c", file("c/1", 10)),
	}, budget, true)
	if len(slices) != 2 || strings.Join(slices[0].Paths, " ") != "a/1 c/1" {
		t.Errorf("first fit = %+v", slices)
	}
	// Three modules of 60 bytes, each in two files: whole, they take three
	// slices; cut, two.
	slices = packAuditSlices([]auditPiece{
		piece("a", file("a/1", 30), file("a/2", 30)),
		piece("b", file("b/1", 30), file("b/2", 30)),
		piece("c", file("c/1", 30), file("c/2", 30)),
	}, budget, true)
	if len(slices) != 2 {
		t.Fatalf("filled = %+v", slices)
	}
	total := 0
	for _, slice := range slices {
		if slice.Bytes > budget.bytes {
			t.Errorf("%s holds %d bytes", slice.Name, slice.Bytes)
		}
		total += slice.Files
	}
	if total != 6 {
		t.Errorf("slices hold %d files", total)
	}
}

// A slice is named for what holds most of it, two directories deep, and for
// the next part too when the first holds less than half.
func TestAuditSliceNamesSayWhatTheyHold(t *testing.T) {
	file := func(name string, size int64) auditFile { return auditFile{path: name, bytes: size} }
	slice := newAuditSlice(1, []auditPiece{
		{label: "internal", files: []auditFile{file("internal/cli/a.go", 80), file("internal/cli/b.go", 80), file("internal/gitx/c.go", 10)}},
	}, false)
	if slice.Name != "01-internal-cli" {
		t.Errorf("name = %q", slice.Name)
	}
	slice = newAuditSlice(2, []auditPiece{
		{label: "(root)", files: []auditFile{file("go.mod", 30)}},
		{label: ".github", files: []auditFile{file(".github/workflows/ci.yml", 40)}},
		{label: "internal", files: []auditFile{file("internal/auth/hook.go", 45)}},
	}, false)
	if slice.Name != "02-internal-auth-and-github-workflows" {
		t.Errorf("name = %q", slice.Name)
	}
}

// --rest sends the slices no earlier run sent, and once every slice has
// been sent it sends nothing and names none as left.
func TestAuditRestSendsOnlyWhatIsLeft(t *testing.T) {
	isolateUserConfig(t)
	repo := auditRepo(t)
	server, requests := auditServer(t, cleanAudit)
	base := []string{"audit", "--root", repo, "--service", server.URL, "--format", "json", "--workspace", "0b5e7d2c-4f1a-4c3e-9a8b-6d2f1e0c7a54", "--max-files", "3"}
	code, out, stderr := runCLI(t, append(base, "--max-checks", "1")...)
	if code != 0 {
		t.Fatalf("exit %d: %s\n%s", code, out, stderr)
	}
	first := auditReportOf(t, out)
	code, out, stderr = runCLI(t, append(base, "--rest")...)
	if code != 0 {
		t.Fatalf("exit %d: %s\n%s", code, out, stderr)
	}
	second := auditReportOf(t, out)
	if len(second.Slices) != len(first.Remaining) || len(second.Remaining) != 0 || strings.Join(second.SentEarlier, " ") != first.Slices[0].Name {
		t.Errorf("--rest run = %+v", second)
	}
	if strings.Contains(stderr, "not sent yet") || !strings.Contains(stderr, "every slice of the plan has been sent") {
		t.Errorf("stderr = %s", stderr)
	}
	sent := len(requests())
	// A --slice rerun of a sent slice leaves nothing named as unsent.
	code, out, stderr = runCLI(t, append(base, "--slice", first.Slices[0].Name)...)
	if code != 0 || len(auditReportOf(t, out).Remaining) != 0 || strings.Contains(stderr, "not sent yet") {
		t.Errorf("--slice rerun: exit %d, %s\n%s", code, out, stderr)
	}
	code, out, stderr = runCLI(t, append(base, "--rest")...)
	if code != 0 || len(requests()) != sent+1 || len(auditReportOf(t, out).Slices) != 0 || auditReportOf(t, out).Status != auditStatusNothingSent || !strings.Contains(stderr, "nothing was sent") {
		t.Errorf("--rest with nothing left: exit %d after %d requests: %s\n%s", code, len(requests()), out, stderr)
	}
	if code, _, stderr := runCLI(t, append(base, "--rest", "--slice", "x")...); code == 0 || !strings.Contains(stderr, "cannot be combined") {
		t.Errorf("--rest with --slice exited %d: %s", code, stderr)
	}
}

// Editing a file starts its slice over: a send of the old contents does not
// cover the new ones.
func TestAuditLedgerForgetsASliceWhoseFilesChanged(t *testing.T) {
	isolateUserConfig(t)
	repo := auditRepo(t)
	server, _ := auditServer(t, cleanAudit)
	base := []string{"audit", "--root", repo, "--service", server.URL, "--format", "json", "--workspace", "0b5e7d2c-4f1a-4c3e-9a8b-6d2f1e0c7a54"}
	if code, out, stderr := runCLI(t, base...); code != 0 {
		t.Fatalf("exit %d: %s\n%s", code, out, stderr)
	}
	plan := auditPlanOf(t, "--root", repo, "--service", server.URL, "--workspace", "0b5e7d2c-4f1a-4c3e-9a8b-6d2f1e0c7a54")
	if plan.Slices[0].Sent == nil {
		t.Fatalf("the sent slice is not marked: %+v", plan.Slices[0])
	}
	// A new repository rule has checked no slice yet.
	writeFile(t, repo, ".slopcop/policies/rule.rqlp", "rule\n")
	if plan := auditPlanOf(t, "--root", repo, "--service", server.URL, "--workspace", "0b5e7d2c-4f1a-4c3e-9a8b-6d2f1e0c7a54"); plan.Slices[0].Sent != nil {
		t.Errorf("a slice is marked sent under a policy that never checked it: %+v", plan.Slices[0].Sent)
	}
	if err := os.Remove(filepath.Join(repo, ".slopcop", "policies", "rule.rqlp")); err != nil {
		t.Fatal(err)
	}
	// Same size, same path, new contents.
	writeFile(t, repo, "server/auth/login.go", "package auth\n\nfunc Logon() {}\n")
	runGit(t, repo, "commit", "-qam", "edit")
	if plan := auditPlanOf(t, "--root", repo, "--service", server.URL, "--workspace", "0b5e7d2c-4f1a-4c3e-9a8b-6d2f1e0c7a54"); plan.Slices[0].Sent != nil {
		t.Errorf("a slice whose file changed is still marked sent: %+v", plan.Slices[0].Sent)
	}
}

// A plan of a checkout with no origin still prints, with no service.
func TestAuditPlanWithoutAnOrigin(t *testing.T) {
	isolateUserConfig(t)
	repo := auditRepo(t)
	runGit(t, repo, "remote", "remove", "origin")
	if code, out, stderr := runCLI(t, "audit", "--plan", "--root", repo, "--base-exact", "HEAD"); code != 0 || !strings.Contains(out, "Audit plan at") {
		t.Errorf("exit %d: %s\n%s", code, out, stderr)
	}
}

// Without a known workspace, --rest has no ledger to read and refuses
// rather than send again what earlier runs sent.
func TestAuditRestNeedsTheWorkspace(t *testing.T) {
	isolateUserConfig(t)
	repo := auditRepo(t)
	server, requests := auditServer(t, cleanAudit)
	code, _, stderr := runCLI(t, "audit", "--root", repo, "--service", server.URL, "--rest")
	if code == 0 || len(requests()) != 0 || !strings.Contains(stderr, "--workspace") {
		t.Errorf("exit %d after %d requests: %s", code, len(requests()), stderr)
	}
}

// A plan says what its checks cost: nothing while the workspace's free
// checks cover them, the credits for the rest when they do not, and nothing
// at all when the service did not say.
func TestAuditCostText(t *testing.T) {
	plenty := &auditWorkspace{Credits: &service.Credits{FreeChecksLeft: 812, FreeChecksPerPeriod: 1000, Period: "month", ResetsAt: "2027-01-01T00:00:00Z", CheckPriceCredits: 0.01}}
	if got, want := auditCostText(10, 0, plenty), " The workspace has 812 of its 1000 free checks left this month, until 2027-01-01, so 10 checks cost nothing."; got != want {
		t.Errorf("plenty:\n got %q\nwant %q", got, want)
	}
	short := &auditWorkspace{Credits: &service.Credits{FreeChecksLeft: 4, FreeChecksPerPeriod: 1000, Period: "month", ResetsAt: "2027-01-01T00:00:00Z", AvailableCredits: 5, CheckPriceCredits: 0.01}}
	if got, want := auditCostText(10, 0, short), " The workspace has 4 free checks left this month, until 2027-01-01; the other 6 checks cost 0.01 credits each, 0.06 in all, from 5 credits available."; got != want {
		t.Errorf("short:\n got %q\nwant %q", got, want)
	}
	if got := auditCostText(10, 0, &auditWorkspace{}); got != "" {
		t.Errorf("no credits: %q", got)
	}
	if got := auditCostText(0, 0, plenty); got != "" {
		t.Errorf("nothing to send: %q", got)
	}
}
