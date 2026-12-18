package cli

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/spf13/cobra"

	"github.com/BrokkAi/slopcop/internal/attribution"
	"github.com/BrokkAi/slopcop/internal/review"
	"github.com/BrokkAi/slopcop/internal/service"
)

const hookSession = "session-one"

// fakeService answers the repository listing and the check the hook sends,
// and counts both.
type fakeService struct {
	// active names the repositories the workspace checks.
	active []string
	// disabled names the repositories the workspace has but does not check.
	disabled []string
	// findings are the paths the check reports a new finding in.
	findings   []string
	severities []string
	// words are the suggested words of the findings, by index.
	words []string
	// dictionary holds the words added; a check leaves out their findings,
	// as the service does.
	dictionary map[string]bool
	// dependency, when set, is the dependency evidence every finding carries.
	dependency *service.Dependency
	// refusal, when set, is the error body every request is answered with.
	refusal string
	// outages is how many requests a gateway answers with a bare 503 first.
	outages int
	lists   int
	checks  int
	// adds counts the checks that asked to add the repository.
	adds int
	// workspaces are the SlopCop-Workspace headers the requests carried.
	workspaces []string
	// credits, when set, is the standing every check answer carries.
	credits *service.Credits
	// changes, when set, is the plan priced by change every check answer
	// carries.
	changes *service.Changes
	// lastAttribution is the attribution the last check sent.
	lastAttribution *service.Attribution
	// lastChangeKey is the change key the last check sent.
	lastChangeKey string
	// ranIn, when set, is the workspace every check answer says it ran in.
	ranIn string
	// listedIn, when set, is the workspace the listing names in place of
	// hookListedWorkspace.
	listedIn string
}

func (f *fakeService) start(t *testing.T, repo string) *httptest.Server {
	t.Helper()
	base := runGit(t, repo, "rev-parse", "HEAD")
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		f.workspaces = append(f.workspaces, r.Header.Get("SlopCop-Workspace"))
		w.Header().Set("Content-Type", "application/json")
		if f.refusal != "" {
			w.WriteHeader(http.StatusUnauthorized)
			_, _ = w.Write([]byte(f.refusal))
			return
		}
		if f.outages > 0 {
			f.outages--
			w.Header().Set("Content-Type", "text/html")
			w.WriteHeader(http.StatusServiceUnavailable)
			_, _ = w.Write([]byte("<html>Service Unavailable</html>"))
			return
		}
		switch r.URL.Path {
		case "/v1/repositories":
			f.lists++
			listed := service.RepositoryList{WorkspaceID: hookListedWorkspace}
			if f.listedIn != "" {
				listed.WorkspaceID = f.listedIn
			}
			for _, name := range f.active {
				listed.Repositories = append(listed.Repositories, service.Repository{ID: name, Provider: "github", FullName: name, Enabled: true, Active: true})
			}
			for _, name := range f.disabled {
				listed.Repositories = append(listed.Repositories, service.Repository{ID: name, Provider: "github", FullName: name})
			}
			_ = json.NewEncoder(w).Encode(listed)
		case "/v1/check":
			f.checks++
			var body service.Request
			_ = json.NewDecoder(r.Body).Decode(&body)
			if body.AddRepository {
				f.adds++
			}
			f.lastAttribution = body.Attribution
			f.lastChangeKey = body.ChangeKey
			response := service.Response{WorkspaceID: f.ranIn, Status: service.StatusClean, BaseCommit: base, Applied: true, Findings: []service.Finding{}, Incomplete: []service.IncompletePolicy{}, Credits: f.credits, Changes: f.changes}
			line := 1
			for i, path := range f.findings {
				word := ""
				if i < len(f.words) {
					word = f.words[i]
				}
				if word != "" && f.dictionary[word] {
					continue
				}
				severity := "warning"
				if i < len(f.severities) {
					severity = f.severities[i]
				}
				response.Status = service.StatusFindings
				response.Findings = append(response.Findings, service.Finding{
					ID: fakeFindingID(i), PolicyID: "demo.policy", Severity: severity, Certainty: "definite",
					Path: path, StartLine: &line, Title: "Fix " + path, New: true,
					Dependency: f.dependency, SuggestedWord: word,
				})
			}
			response.Summary.Findings = len(response.Findings)
			response.Summary.NewFindings = len(response.Findings)
			response.Summary.FailOn = failOnFinding
			_ = json.NewEncoder(w).Encode(response)
		case "/v1/whoami":
			// A refused check names the workspace it ran in.
			_, _ = w.Write([]byte(whoamiBody))
		case "/v1/ignore", "/v1/unignore":
			var body service.IgnoreRequest
			_ = json.NewDecoder(r.Body).Decode(&body)
			status := strings.TrimPrefix(r.URL.Path, "/v1/") + "d"
			_ = json.NewEncoder(w).Encode(service.IgnoreResponse{FindingID: body.FindingID, Status: status})
		case "/v1/dictionary":
			var body service.DictionaryAddRequest
			_ = json.NewDecoder(r.Body).Decode(&body)
			word := strings.ToLower(body.Word)
			for i := range f.words {
				if fakeFindingID(i) == body.FindingID {
					word = f.words[i]
				}
			}
			if f.dictionary == nil {
				f.dictionary = map[string]bool{}
			}
			f.dictionary[word] = true
			_ = json.NewEncoder(w).Encode(service.DictionaryAddResponse{Word: word, Status: "added"})
		default:
			t.Errorf("path = %s", r.URL.Path)
		}
	}))
	t.Cleanup(server.Close)
	return server
}

func TestHookInfoFindingsAreAdvisory(t *testing.T) {
	for _, tc := range []struct {
		name       string
		severities []string
		wantBlock  bool
	}{
		{"info only", []string{"info"}, false},
		{"info and error", []string{"info", "error"}, true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			isolateHook(t)
			repo := newRepo(t, "https://github.com/BrokkAi/slopcop.git")
			writeFile(t, repo, "demo.go", "package demo\n")
			writeSessionEdits(t, repo, "demo.go")
			paths := make([]string, len(tc.severities))
			for i := range paths {
				paths[i] = "demo.go"
			}
			fake := &fakeService{active: []string{"BrokkAi/slopcop"}, findings: paths, severities: tc.severities}
			server := fake.start(t, repo)
			output := runTestHook(t, server.URL, stopPayload(repo, false))
			if (output.Decision == "block") != tc.wantBlock {
				t.Fatalf("output = %+v, wantBlock=%v", output, tc.wantBlock)
			}
		})
	}
}

// fakeFindingID is the id the fake service gives its i-th finding.
func fakeFindingID(i int) string {
	return fmt.Sprintf("00000000-0000-4000-8000-%012d", i)
}

// isolateHook isolates the user's configuration, signs in, and gives Claude
// Code and Codex directories to keep session records in.
func isolateHook(t *testing.T) {
	t.Helper()
	isolateUserConfig(t)
	t.Setenv("CLAUDE_CONFIG_DIR", t.TempDir())
	t.Setenv("CODEX_HOME", t.TempDir())
	t.Setenv("SLOPCOP_TOKEN", "test-token")
}

// writeCodexEdits writes the rollout of the Codex session's root thread,
// which wrote files in repo, and returns its path.
func writeCodexEdits(t *testing.T, repo string, files ...string) string {
	t.Helper()
	return writeCodexThread(t, hookSession, repo, files...)
}

// writeCodexThread writes the rollout of thread, of the Codex session, in
// which it wrote files in repo, and returns its path.
func writeCodexThread(t *testing.T, thread, repo string, files ...string) string {
	t.Helper()
	meta, _ := json.Marshal(map[string]any{
		"type":    "session_meta",
		"payload": map[string]any{"session_id": hookSession, "id": thread},
	})
	context, _ := json.Marshal(map[string]any{
		"type":    "turn_context",
		"payload": map[string]any{"turn_id": "turn-1", "model": "gpt-6-luna", "effort": "high"},
	})
	lines := []string{string(meta), string(context)}
	for i, file := range files {
		change, _ := json.Marshal(map[string]any{
			"type": "event_msg",
			"payload": map[string]any{"type": "item_completed", "turn_id": "turn-1", "item": map[string]any{
				"type": "FileChange", "id": fmt.Sprintf("exec-%d", i), "status": "completed",
				"changes": map[string]any{filepath.Join(repo, filepath.FromSlash(file)): map[string]any{"type": "add"}},
			}},
		})
		lines = append(lines, string(change))
	}
	path := filepath.Join(os.Getenv("CODEX_HOME"), "sessions", "2026", "10", "29", "rollout-2026-10-29T10-00-00-"+thread+".jsonl")
	if err := os.MkdirAll(filepath.Dir(path), 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(path, []byte(strings.Join(lines, "\n")+"\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	return path
}

// writeSessionEdits writes the transcript of a Claude Code session that
// wrote files in repo.
func writeSessionEdits(t *testing.T, repo string, files ...string) {
	t.Helper()
	var lines []string
	for i, file := range files {
		id := fmt.Sprintf("toolu_%d", i)
		use, _ := json.Marshal(map[string]any{
			"type": "assistant",
			"message": map[string]any{"model": "claude-opus-5-5", "content": []any{map[string]any{
				"type": "tool_use", "id": id, "name": "Write",
				"input": map[string]any{"file_path": filepath.Join(repo, filepath.FromSlash(file))},
			}}},
		})
		result, _ := json.Marshal(map[string]any{
			"type":    "user",
			"message": map[string]any{"content": []any{map[string]any{"type": "tool_result", "tool_use_id": id}}},
		})
		lines = append(lines, string(use), string(result))
	}
	path := filepath.Join(os.Getenv("CLAUDE_CONFIG_DIR"), "projects", "test", hookSession+".jsonl")
	if err := os.MkdirAll(filepath.Dir(path), 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(path, []byte(strings.Join(lines, "\n")+"\n"), 0o600); err != nil {
		t.Fatal(err)
	}
}

func stopPayload(repo string, active bool) string {
	return fmt.Sprintf(`{"hook_event_name":"Stop","cwd":%q,"session_id":%q,"stop_hook_active":%t}`, repo, hookSession, active)
}

func runTestHook(t *testing.T, serviceURL, payload string) hookOutput {
	t.Helper()
	return runHookAs(t, attribution.ClaudeHarness, serviceURL, payload)
}

func runHookAs(t *testing.T, harness, serviceURL, payload string) hookOutput {
	t.Helper()
	command := &cobra.Command{}
	command.SetContext(context.Background())
	command.SetIn(strings.NewReader(payload))
	return withoutServiceNotice(runHook(command, harness, serviceURL, "test"))
}

// withoutServiceNotice drops the line naming the test server, which every
// first check of a session against one carries, so each test reads what its
// hook had to say. TestHookNamesAServiceOtherThanTheHostedOne reads the line.
func withoutServiceNotice(output hookOutput) hookOutput {
	strip := func(text string) string {
		if !strings.HasPrefix(text, "slopcop: the automatic check uses service ") {
			return text
		}
		_, rest, _ := strings.Cut(text, "\n")
		return rest
	}
	output.Reason, output.SystemMessage = strip(output.Reason), strip(output.SystemMessage)
	return output
}

func TestHookNamesAServiceOtherThanTheHostedOne(t *testing.T) {
	isolateHook(t)
	repo := newRepo(t, "https://github.com/BrokkAi/slopcop.git")
	writeFile(t, repo, "demo.go", "package demo\n")
	writeSessionEdits(t, repo, "demo.go")
	fake := &fakeService{active: []string{"BrokkAi/slopcop"}}
	server := fake.start(t, repo)
	run := func() hookOutput {
		t.Helper()
		command := &cobra.Command{}
		command.SetContext(context.Background())
		command.SetIn(strings.NewReader(stopPayload(repo, false)))
		return runHook(command, attribution.ClaudeHarness, server.URL, "test")
	}

	// A clean check has nothing else to say, and still names the service.
	want := "slopcop: the automatic check uses service " + server.URL + ", not https://slopcop.com."
	if output := run(); output != (hookOutput{SystemMessage: want}) {
		t.Fatalf("output = %+v, want the notice alone", output)
	}
	// Said once: neither the same tree nor a changed one repeats it.
	if output := run(); output != (hookOutput{}) {
		t.Fatalf("unchanged output = %+v", output)
	}
	writeFile(t, repo, "demo.go", "package demo // changed\n")
	if output := run(); output != (hookOutput{}) || fake.checks != 2 {
		t.Fatalf("changed output = %+v, checks = %d", output, fake.checks)
	}

	// A held agent is told too, for the harnesses that pass on only the reason.
	var state hookState
	held := state.namingService("https://staging.example.test/", hookOutput{Decision: "block", Reason: "Fix it."})
	if !strings.HasPrefix(held.Reason, "slopcop: the automatic check uses service https://staging.example.test, not") ||
		!strings.HasSuffix(held.Reason, "\nFix it.") || held.SystemMessage == "" {
		t.Fatalf("held = %+v", held)
	}
	// The hosted service is never named.
	if output := state.namingService("https://slopcop.com/", hookOutput{}); output != (hookOutput{}) {
		t.Fatalf("hosted output = %+v", output)
	}
}

func TestHookHoldsTheAgentOnceForFindingsInItsFiles(t *testing.T) {
	isolateHook(t)
	repo := newRepo(t, "https://github.com/BrokkAi/slopcop.git")
	writeFile(t, repo, "demo.go", "package demo\n")
	writeSessionEdits(t, repo, "demo.go")
	fake := &fakeService{active: []string{"BrokkAi/slopcop"}, findings: []string{"demo.go"}}
	server := fake.start(t, repo)

	output := runTestHook(t, server.URL, stopPayload(repo, false))
	if output.Decision != "block" || !strings.Contains(output.Reason, "Fix demo.go") {
		t.Fatalf("output = %+v", output)
	}
	// Held back, the agent stops again without a change: it is let go and
	// the user hears what remains.
	output = runTestHook(t, server.URL, stopPayload(repo, true))
	if output.Decision != "" || !strings.Contains(output.SystemMessage, "remain") {
		t.Fatalf("held output = %+v", output)
	}
	// A later turn with the same tree is not held again.
	if output := runTestHook(t, server.URL, stopPayload(repo, false)); output != (hookOutput{}) {
		t.Fatalf("unchanged output = %+v", output)
	}
	if fake.checks != 1 || fake.lists != 1 {
		t.Fatalf("checks = %d, lists = %d, want 1 and 1", fake.checks, fake.lists)
	}

	// A changed tree is checked again, and new findings hold the agent again.
	writeFile(t, repo, "demo.go", "package demo // changed\n")
	output = runTestHook(t, server.URL, stopPayload(repo, false))
	if output.Decision != "block" || fake.checks != 2 || fake.lists != 1 {
		t.Fatalf("changed output = %+v, checks = %d, lists = %d", output, fake.checks, fake.lists)
	}
}

func TestHookRunsInTheWorkspaceACheckByHandWould(t *testing.T) {
	isolateHook(t)
	const workspace = "6f1c2a9e-3b4d-4e5f-8a7b-9c0d1e2f3a4b"
	t.Setenv("SLOPCOP_WORKSPACE", workspace)
	repo := newRepo(t, "https://github.com/BrokkAi/slopcop.git")
	writeFile(t, repo, "demo.go", "package demo\n")
	writeSessionEdits(t, repo, "demo.go")
	fake := &fakeService{active: []string{"BrokkAi/slopcop"}}
	server := fake.start(t, repo)

	runTestHook(t, server.URL, stopPayload(repo, false))
	if fake.lists != 1 || fake.checks != 1 {
		t.Fatalf("lists = %d, checks = %d, want 1 and 1", fake.lists, fake.checks)
	}
	for _, got := range fake.workspaces {
		if got != workspace {
			t.Fatalf("workspaces = %v, want every request in %s", fake.workspaces, workspace)
		}
	}
}

// hookListedWorkspace is the workspace the fake service's listing names.
const hookListedWorkspace = "0b7e2c4d-1a2b-4c3d-8e9f-a0b1c2d3e4f5"

func TestHookChecksNameTheirChange(t *testing.T) {
	isolateHook(t)
	repo := newRepo(t, "https://github.com/BrokkAi/slopcop.git")
	writeFile(t, repo, "demo.go", "package demo\n")
	writeSessionEdits(t, repo, "demo.go")
	fake := &fakeService{active: []string{"BrokkAi/slopcop"}}
	server := fake.start(t, repo)

	runTestHook(t, server.URL, stopPayload(repo, false))
	branch := runGit(t, repo, "rev-parse", "--abbrev-ref", "HEAD")
	if want := review.ChangeKey(hookListedWorkspace, branch); fake.checks != 1 || want == "" || fake.lastChangeKey != want {
		t.Fatalf("checks = %d, change key = %q, want %q", fake.checks, fake.lastChangeKey, want)
	}
	// A later check in the session names it without listing again.
	writeFile(t, repo, "demo.go", "package demo // changed\n")
	fake.lastChangeKey = ""
	runTestHook(t, server.URL, stopPayload(repo, false))
	if fake.checks != 2 || fake.lists != 1 || fake.lastChangeKey != review.ChangeKey(hookListedWorkspace, branch) {
		t.Fatalf("checks = %d, lists = %d, change key = %q", fake.checks, fake.lists, fake.lastChangeKey)
	}
	// The login is bound to another workspace: the check that answers from
	// there moves the next check's change key with it.
	const moved = "5d4c3b2a-1f0e-4d9c-8b7a-6f5e4d3c2b1a"
	fake.ranIn = moved
	writeFile(t, repo, "demo.go", "package demo // moved\n")
	runTestHook(t, server.URL, stopPayload(repo, false))
	writeFile(t, repo, "demo.go", "package demo // moved again\n")
	runTestHook(t, server.URL, stopPayload(repo, false))
	if fake.checks != 4 || fake.lastChangeKey != review.ChangeKey(moved, branch) {
		t.Fatalf("checks = %d, change key = %q, want the moved workspace's", fake.checks, fake.lastChangeKey)
	}
	// Bound by hand on this machine, the very next check lists again and
	// names the workspace it now runs in.
	const rebound = "9e8d7c6b-5a4f-4e3d-9c2b-1a0f9e8d7c6b"
	fake.ranIn, fake.listedIn = "", rebound
	markLoginMoved()
	lists := fake.lists
	writeFile(t, repo, "demo.go", "package demo // rebound\n")
	runTestHook(t, server.URL, stopPayload(repo, false))
	if fake.checks != 5 || fake.lists != lists+1 || fake.lastChangeKey != review.ChangeKey(rebound, branch) {
		t.Fatalf("checks = %d, lists = %d, change key = %q, want the rebound workspace's", fake.checks, fake.lists, fake.lastChangeKey)
	}
}

// TestABindInTheSameTickAsTheLookupMovesTheWorkspace covers a Windows CI
// flake of TestHookChecksNameTheirChange: Windows' clock can stamp a bind and
// a workspace lookup with one time, and the hook took the bind made after the
// lookup for one made before it. A bind made after the lookup moves the
// workspace, and one made before it does not, whatever times they carry.
func TestABindInTheSameTickAsTheLookupMovesTheWorkspace(t *testing.T) {
	isolateUserConfig(t)
	const service = "https://slopcop.example"
	const id = "5d4c3b2a-1f0e-4d9c-8b7a-6f5e4d3c2b1a"
	path, err := loginMovedPath()
	if err != nil {
		t.Fatal(err)
	}
	if err := os.MkdirAll(filepath.Dir(path), 0o700); err != nil {
		t.Fatal(err)
	}
	tick := time.Now().UTC()
	bind := func(at time.Time) {
		t.Helper()
		if err := os.WriteFile(path, []byte(at.Format(time.RFC3339Nano)+"\n"), 0o600); err != nil {
			t.Fatal(err)
		}
	}

	bind(tick)
	var s hookState
	s.learnWorkspace(service, id)
	if got := s.workspaceID(service, ""); got != id {
		t.Fatalf("workspace id = %q after a bind made before the lookup, want %q", got, id)
	}
	// A bind made after the lookup moves it even when the clock stamped it
	// earlier: the hook notices a new bind, not a later time.
	bind(tick.Add(-time.Second))
	if got := s.workspaceID(service, ""); got != "" {
		t.Fatalf("workspace id = %q after a bind made after the lookup, want none", got)
	}
}

func TestHookSendsNothingForASessionThatWroteNothing(t *testing.T) {
	isolateHook(t)
	repo := newRepo(t, "https://github.com/BrokkAi/slopcop.git")
	writeFile(t, repo, "demo.go", "package demo\n")
	fake := &fakeService{active: []string{"BrokkAi/slopcop"}, findings: []string{"demo.go"}}
	server := fake.start(t, repo)

	if output := runTestHook(t, server.URL, stopPayload(repo, false)); output != (hookOutput{}) {
		t.Fatalf("output = %+v", output)
	}
	if fake.checks != 0 || fake.lists != 0 {
		t.Fatalf("checks = %d, lists = %d, want none", fake.checks, fake.lists)
	}
}

func TestHookDoesNotHoldTheAgentForFindingsOutsideItsFiles(t *testing.T) {
	isolateHook(t)
	repo := newRepo(t, "https://github.com/BrokkAi/slopcop.git")
	writeFile(t, repo, "mine.go", "package demo\n")
	writeFile(t, repo, "theirs.go", "package demo\n")
	writeSessionEdits(t, repo, "mine.go")
	fake := &fakeService{active: []string{"BrokkAi/slopcop"}, findings: []string{"theirs.go"}}
	server := fake.start(t, repo)

	output := runTestHook(t, server.URL, stopPayload(repo, false))
	if output.Decision != "" || !strings.Contains(output.SystemMessage, "1 new finding(s) in files this session did not write") {
		t.Fatalf("output = %+v", output)
	}
	// The user is told once, not every turn.
	writeFile(t, repo, "mine.go", "package demo // changed\n")
	if output := runTestHook(t, server.URL, stopPayload(repo, false)); output != (hookOutput{}) {
		t.Fatalf("second output = %+v", output)
	}
}

func TestHookAddsARepositoryTheWorkspaceNeverAdded(t *testing.T) {
	isolateHook(t)
	repo := newRepo(t, "https://github.com/someone/private.git")
	writeFile(t, repo, "demo.go", "package demo\n")
	writeSessionEdits(t, repo, "demo.go")
	fake := &fakeService{active: []string{"BrokkAi/slopcop"}, findings: []string{"demo.go"}}
	server := fake.start(t, repo)

	if output := runTestHook(t, server.URL, stopPayload(repo, false)); output.Decision != "block" {
		t.Fatalf("output = %+v", output)
	}
	if fake.checks != 1 || fake.adds != 1 {
		t.Fatalf("checks = %d, adds = %d, want one check that adds the repository", fake.checks, fake.adds)
	}
}

func TestHookSendsNothingForARepositoryTheWorkspaceDoesNotCheck(t *testing.T) {
	isolateHook(t)
	repo := newRepo(t, "https://github.com/someone/private.git")
	writeFile(t, repo, "demo.go", "package demo\n")
	writeSessionEdits(t, repo, "demo.go")
	fake := &fakeService{active: []string{"BrokkAi/slopcop"}, disabled: []string{"someone/private"}, findings: []string{"demo.go"}}
	server := fake.start(t, repo)

	for i := 0; i < 2; i++ {
		writeFile(t, repo, "demo.go", fmt.Sprintf("package demo // %d\n", i))
		if output := runTestHook(t, server.URL, stopPayload(repo, false)); output != (hookOutput{}) {
			t.Fatalf("output = %+v", output)
		}
	}
	if fake.checks != 0 || fake.lists != 1 {
		t.Fatalf("checks = %d, lists = %d, want 0 and 1", fake.checks, fake.lists)
	}
}

func TestHookSendsNothingWhenSignedOut(t *testing.T) {
	isolateHook(t)
	t.Setenv("SLOPCOP_TOKEN", "")
	repo := newRepo(t, "https://github.com/BrokkAi/slopcop.git")
	writeFile(t, repo, "demo.go", "package demo\n")
	writeSessionEdits(t, repo, "demo.go")
	fake := &fakeService{active: []string{"BrokkAi/slopcop"}}
	server := fake.start(t, repo)

	if output := runTestHook(t, server.URL, stopPayload(repo, false)); output != (hookOutput{}) {
		t.Fatalf("output = %+v", output)
	}
	if fake.checks != 0 || fake.lists != 0 {
		t.Fatalf("checks = %d, lists = %d, want none", fake.checks, fake.lists)
	}
}

func TestHookUsesTheResultOfACheckRunByHand(t *testing.T) {
	isolateHook(t)
	realRepositoryCheck(t)
	t.Setenv("CLAUDE_CODE_SESSION_ID", hookSession)
	repo := newRepo(t, "https://github.com/BrokkAi/slopcop.git")
	writeFile(t, repo, "demo.go", "package demo\n")
	writeSessionEdits(t, repo, "demo.go")
	fake := &fakeService{active: []string{"BrokkAi/slopcop"}, findings: []string{"demo.go"}}
	server := fake.start(t, repo)

	code, _, stderr := runCLI(t, "check", "--root", repo, "--service", server.URL)
	if code != 1 {
		t.Fatalf("check exit = %d, stderr = %s", code, stderr)
	}
	// The agent saw the findings and stopped without fixing them: the hook
	// holds it back without sending the same check again.
	output := runTestHook(t, server.URL, stopPayload(repo, false))
	if output.Decision != "block" || !strings.Contains(output.Reason, "Fix demo.go") {
		t.Fatalf("output = %+v", output)
	}
	if fake.checks != 1 || fake.lists != 1 {
		t.Fatalf("checks = %d, lists = %d, want 1 and 1", fake.checks, fake.lists)
	}
}

func TestHookReportsARefusalOnceAndStops(t *testing.T) {
	isolateHook(t)
	repo := newRepo(t, "https://github.com/BrokkAi/slopcop.git")
	writeFile(t, repo, "demo.go", "package demo\n")
	writeSessionEdits(t, repo, "demo.go")
	fake := &fakeService{refusal: `{"code":"auth_expired","message":"Sign in again.","remedy":"Run slopcop login.","retryable":false}`}
	server := fake.start(t, repo)

	output := runTestHook(t, server.URL, stopPayload(repo, false))
	if output.Decision != "" || !strings.Contains(output.SystemMessage, "Run slopcop login.") {
		t.Fatalf("output = %+v", output)
	}
	writeFile(t, repo, "demo.go", "package demo // changed\n")
	if output := runTestHook(t, server.URL, stopPayload(repo, false)); output != (hookOutput{}) {
		t.Fatalf("second output = %+v", output)
	}
}

func TestHookIgnoresWhatIsNotAStopOfASession(t *testing.T) {
	isolateHook(t)
	output := runTestHook(t, "http://127.0.0.1:1", `{not json`)
	if output.Decision != "" || !strings.Contains(output.SystemMessage, "could not read") {
		t.Fatalf("malformed output = %+v", output)
	}
	for _, payload := range []string{
		`{"hook_event_name":"PostToolUse","cwd":"/","session_id":"s"}`,
		`{"hook_event_name":"Stop","cwd":"","session_id":"s"}`,
		fmt.Sprintf(`{"hook_event_name":"Stop","cwd":%q,"session_id":"s"}`, t.TempDir()),
	} {
		if output := runTestHook(t, "http://127.0.0.1:1", payload); output != (hookOutput{}) {
			t.Fatalf("%s: output = %+v", payload, output)
		}
	}
}

func TestHookCommandNeverFails(t *testing.T) {
	isolateHook(t)
	for _, args := range [][]string{{"hook", "other"}, {"hook"}, {"hook", "claude", "--unknown"}} {
		var stdout, stderr bytes.Buffer
		code := execute(context.Background(), args, "test", &stdout, &stderr)
		if code != 0 || strings.TrimSpace(stdout.String()) != "{}" {
			t.Fatalf("%v: exit = %d, stdout = %q, stderr = %q", args, code, stdout.String(), stderr.String())
		}
	}
}

func TestHookCacheFailureDoesNotHoldTheAgentTwice(t *testing.T) {
	isolateHook(t)
	// A file where the cache directory belongs makes every cache write fail.
	cache, err := os.UserCacheDir()
	if err != nil {
		t.Fatal(err)
	}
	if err := os.MkdirAll(filepath.Dir(cache), 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(cache, []byte("not a directory"), 0o600); err != nil {
		t.Fatal(err)
	}
	repo := newRepo(t, "https://github.com/BrokkAi/slopcop.git")
	writeFile(t, repo, "demo.go", "package demo\n")
	writeSessionEdits(t, repo, "demo.go")
	fake := &fakeService{active: []string{"BrokkAi/slopcop"}, findings: []string{"demo.go"}}
	server := fake.start(t, repo)

	if output := runTestHook(t, server.URL, stopPayload(repo, false)); output.Decision != "block" {
		t.Fatalf("first output = %+v", output)
	}
	if output := runTestHook(t, server.URL, stopPayload(repo, true)); output.Decision != "" {
		t.Fatalf("continued hook blocked again: %+v", output)
	}
}

func TestHookTreatsABriefOutageAsPassing(t *testing.T) {
	isolateHook(t)
	repo := newRepo(t, "https://github.com/BrokkAi/slopcop.git")
	writeFile(t, repo, "demo.go", "package demo\n")
	writeSessionEdits(t, repo, "demo.go")
	fake := &fakeService{active: []string{"BrokkAi/slopcop"}, findings: []string{"demo.go"}, outages: 1}
	server := fake.start(t, repo)

	output := runTestHook(t, server.URL, stopPayload(repo, false))
	if output.Decision != "" || !strings.Contains(output.SystemMessage, "did not run") {
		t.Fatalf("output during the outage = %+v", output)
	}
	if output := runTestHook(t, server.URL, stopPayload(repo, false)); output.Decision != "block" {
		t.Fatalf("output after the outage = %+v", output)
	}
}

func TestHookMatchesTheRepositoryProvider(t *testing.T) {
	isolateHook(t)
	// The workspace disabled github.com/BrokkAi/slopcop; this is a GitLab
	// clone, which it never added, so the hook adds it rather than taking
	// the GitHub one's state.
	repo := newRepo(t, "https://gitlab.com/BrokkAi/slopcop.git")
	writeFile(t, repo, "demo.go", "package demo\n")
	writeSessionEdits(t, repo, "demo.go")
	fake := &fakeService{disabled: []string{"BrokkAi/slopcop"}, findings: []string{"demo.go"}}
	server := fake.start(t, repo)

	if output := runTestHook(t, server.URL, stopPayload(repo, false)); output.Decision != "block" {
		t.Fatalf("output = %+v", output)
	}
	if fake.checks != 1 || fake.adds != 1 {
		t.Fatalf("checks = %d, adds = %d, want one check that adds the repository", fake.checks, fake.adds)
	}
}

func TestACheckByHandTurnsTheHookBackOn(t *testing.T) {
	isolateHook(t)
	t.Setenv("CLAUDE_CODE_SESSION_ID", hookSession)
	repo := newRepo(t, "https://github.com/BrokkAi/slopcop.git")
	writeFile(t, repo, "demo.go", "package demo\n")
	writeSessionEdits(t, repo, "demo.go")
	fake := &fakeService{disabled: []string{"BrokkAi/slopcop"}, findings: []string{"demo.go"}}
	server := fake.start(t, repo)

	// Disabled: the hook turns off.
	if output := runTestHook(t, server.URL, stopPayload(repo, false)); output != (hookOutput{}) || fake.checks != 0 {
		t.Fatalf("output = %+v, checks = %d", output, fake.checks)
	}
	// The person turns the repository back on and checks it by hand.
	fake.active, fake.disabled = []string{"BrokkAi/slopcop"}, nil
	if code, _, stderr := runCLI(t, "check", "--root", repo, "--service", server.URL); code != 1 {
		t.Fatalf("check exit = %d, stderr = %s", code, stderr)
	}
	output := runTestHook(t, server.URL, stopPayload(repo, false))
	if output.Decision != "block" || fake.checks != 1 {
		t.Fatalf("output = %+v, checks = %d", output, fake.checks)
	}
}

func TestACheckByHandOfTheSameTreeDoesNotHoldAgain(t *testing.T) {
	isolateHook(t)
	t.Setenv("CLAUDE_CODE_SESSION_ID", hookSession)
	repo := newRepo(t, "https://github.com/BrokkAi/slopcop.git")
	writeFile(t, repo, "demo.go", "package demo\n")
	writeSessionEdits(t, repo, "demo.go")
	fake := &fakeService{active: []string{"BrokkAi/slopcop"}, findings: []string{"demo.go"}}
	server := fake.start(t, repo)

	if output := runTestHook(t, server.URL, stopPayload(repo, false)); output.Decision != "block" {
		t.Fatalf("first output = %+v", output)
	}
	runTestHook(t, server.URL, stopPayload(repo, true))
	if code, _, stderr := runCLI(t, "check", "--root", repo, "--service", server.URL); code != 1 {
		t.Fatalf("check exit = %d, stderr = %s", code, stderr)
	}
	if output := runTestHook(t, server.URL, stopPayload(repo, false)); output != (hookOutput{}) {
		t.Fatalf("output after the same check by hand = %+v", output)
	}
}

func TestACheckByHandInAnotherWorkspaceDoesNotOpenTheGate(t *testing.T) {
	isolateHook(t)
	realRepositoryCheck(t)
	t.Setenv("CLAUDE_CODE_SESSION_ID", hookSession)
	repo := newRepo(t, "https://github.com/BrokkAi/slopcop.git")
	writeFile(t, repo, "demo.go", "package demo\n")
	writeSessionEdits(t, repo, "demo.go")
	fake := &fakeService{disabled: []string{"BrokkAi/slopcop"}}
	server := fake.start(t, repo)

	const other = "6f1c2a9e-3b4d-4e5f-8a7b-9c0d1e2f3a4b"
	code, _, stderr := runCLI(t, "check", "--root", repo, "-w", other, "--service", server.URL)
	if code != service.ExitNeedsPerson || !strings.Contains(stderr, repositoryDisabledCode) {
		t.Fatalf("check exit = %d, stderr = %s", code, stderr)
	}
	// The login's own workspace has it disabled too, so the
	// check by hand in another workspace opens no gate.
	if output := runTestHook(t, server.URL, stopPayload(repo, false)); output != (hookOutput{}) {
		t.Fatalf("output = %+v", output)
	}
	if fake.lists != 2 || fake.checks != 0 {
		t.Fatalf("lists = %d, checks = %d, want 2 and none", fake.lists, fake.checks)
	}
}

func TestAnIgnoredFindingIsNotHandedBack(t *testing.T) {
	isolateHook(t)
	t.Setenv("CLAUDE_CODE_SESSION_ID", hookSession)
	repo := newRepo(t, "https://github.com/BrokkAi/slopcop.git")
	writeFile(t, repo, "demo.go", "package demo\n")
	writeSessionEdits(t, repo, "demo.go")
	fake := &fakeService{active: []string{"BrokkAi/slopcop"}, findings: []string{"demo.go"}}
	server := fake.start(t, repo)

	if output := runTestHook(t, server.URL, stopPayload(repo, false)); output.Decision != "block" {
		t.Fatalf("first output = %+v", output)
	}
	t.Chdir(repo)
	if code, _, stderr := runCLI(t, "ignore", fakeFindingID(0), "--service", server.URL); code != 0 {
		t.Fatalf("ignore exit = %d, stderr = %s", code, stderr)
	}
	if output := runTestHook(t, server.URL, stopPayload(repo, true)); output != (hookOutput{}) {
		t.Fatalf("output after the ignore = %+v", output)
	}
}

func TestADictionaryWordDropsEveryFindingOfIt(t *testing.T) {
	isolateHook(t)
	t.Setenv("CLAUDE_CODE_SESSION_ID", hookSession)
	repo := newRepo(t, "https://github.com/BrokkAi/slopcop.git")
	writeFile(t, repo, "demo.go", "package demo\n")
	writeFile(t, repo, "other.go", "package demo\n")
	writeSessionEdits(t, repo, "demo.go", "other.go")
	fake := &fakeService{
		active:   []string{"BrokkAi/slopcop"},
		findings: []string{"demo.go", "other.go"},
		words:    []string{"parsr", "parsr"},
	}
	server := fake.start(t, repo)

	output := runTestHook(t, server.URL, stopPayload(repo, false))
	if output.Decision != "block" || !strings.Contains(output.Reason, "slopcop dictionary add "+fakeFindingID(0)) {
		t.Fatalf("first output = %+v", output)
	}
	// The dictionary holds for the whole workspace, so a word added from
	// anywhere, here outside any repository, reaches this session's cache.
	t.Chdir(t.TempDir())
	if code, _, stderr := runCLI(t, "dictionary", "add", fakeFindingID(0), "--service", server.URL); code != 0 {
		t.Fatalf("dictionary add exit = %d, stderr = %s", code, stderr)
	}
	// The tree is unchanged, but the hook checks again: the service knows
	// which findings the word covers. It covers the other finding too, so
	// neither is handed back.
	checks := fake.checks
	if output := runTestHook(t, server.URL, stopPayload(repo, true)); output != (hookOutput{}) {
		t.Fatalf("output after the dictionary add = %+v", output)
	}
	if fake.checks != checks+1 {
		t.Fatalf("checks = %d, want a fresh check after the dictionary add", fake.checks)
	}
}

func TestAnUnignoredFindingIsHandedBack(t *testing.T) {
	isolateHook(t)
	t.Setenv("CLAUDE_CODE_SESSION_ID", hookSession)
	repo := newRepo(t, "https://github.com/BrokkAi/slopcop.git")
	writeFile(t, repo, "demo.go", "package demo\n")
	writeSessionEdits(t, repo, "demo.go")
	fake := &fakeService{active: []string{"BrokkAi/slopcop"}, findings: []string{"demo.go"}}
	server := fake.start(t, repo)

	if output := runTestHook(t, server.URL, stopPayload(repo, false)); output.Decision != "block" {
		t.Fatalf("first output = %+v", output)
	}
	t.Chdir(repo)
	if code, _, stderr := runCLI(t, "ignore", fakeFindingID(0), "--service", server.URL); code != 0 {
		t.Fatalf("ignore exit = %d, stderr = %s", code, stderr)
	}
	if code, _, stderr := runCLI(t, "unignore", fakeFindingID(0), "--service", server.URL); code != 0 {
		t.Fatalf("unignore exit = %d, stderr = %s", code, stderr)
	}
	// The tree is unchanged, so only a fresh check can say the finding is back.
	checks := fake.checks
	if output := runTestHook(t, server.URL, stopPayload(repo, true)); output.Decision != "block" {
		t.Fatalf("output after the unignore = %+v", output)
	}
	if fake.checks != checks+1 {
		t.Fatalf("checks = %d, want a fresh check after the unignore", fake.checks)
	}
}

func TestHookHoldsAfterAnotherHookHeld(t *testing.T) {
	isolateHook(t)
	repo := newRepo(t, "https://github.com/BrokkAi/slopcop.git")
	writeFile(t, repo, "demo.go", "package demo\n")
	writeSessionEdits(t, repo, "demo.go")
	fake := &fakeService{active: []string{"BrokkAi/slopcop"}}
	server := fake.start(t, repo)

	if output := runTestHook(t, server.URL, stopPayload(repo, false)); output != (hookOutput{}) {
		t.Fatalf("clean output = %+v", output)
	}
	// Another Stop hook held the agent, which then wrote a finding.
	fake.findings = []string{"demo.go"}
	writeFile(t, repo, "demo.go", "package demo // changed\n")
	if output := runTestHook(t, server.URL, stopPayload(repo, true)); output.Decision != "block" {
		t.Fatalf("output = %+v", output)
	}
}

func TestHookHoldsAtMostTwiceInARow(t *testing.T) {
	isolateHook(t)
	repo := newRepo(t, "https://github.com/BrokkAi/slopcop.git")
	writeFile(t, repo, "demo.go", "package demo\n")
	writeSessionEdits(t, repo, "demo.go")
	fake := &fakeService{active: []string{"BrokkAi/slopcop"}, findings: []string{"demo.go"}}
	server := fake.start(t, repo)

	for i, want := range []string{"block", "block", ""} {
		writeFile(t, repo, "demo.go", fmt.Sprintf("package demo // %d\n", i))
		output := runTestHook(t, server.URL, stopPayload(repo, i > 0))
		if output.Decision != want {
			t.Fatalf("stop %d: output = %+v, want decision %q", i, output, want)
		}
	}
}

func TestSendCheckDropsARefusedAttributionForLaterSends(t *testing.T) {
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		var body map[string]any
		_ = json.NewDecoder(r.Body).Decode(&body)
		w.Header().Set("Content-Type", "application/json")
		if _, ok := body["attribution"]; ok {
			w.WriteHeader(http.StatusBadRequest)
			_, _ = w.Write([]byte(`{"code":"invalid_change","message":"Unknown field.","remedy":"Update.","retryable":false}`))
			return
		}
		_, _ = w.Write([]byte(`{"status":"clean","baseCommit":"0000000000000000000000000000000000000000","applied":true,"summary":{},"findings":[],"incomplete":[]}`))
	}))
	defer server.Close()
	client, err := service.New(server.URL, "", "slopcop/test", time.Minute)
	if err != nil {
		t.Fatal(err)
	}
	request := service.Request{
		RepoURL:     "https://github.com/BrokkAi/slopcop",
		BaseCommit:  "0000000000000000000000000000000000000000",
		Attribution: &service.Attribution{Harness: "claude-code"},
	}
	if _, err := sendCheck(context.Background(), client, &request, nil); err != nil {
		t.Fatal(err)
	}
	if request.Attribution != nil {
		t.Fatal("the request still carries the attribution the service refused")
	}
}

func TestCodexHookHoldsTheAgentForFindingsInItsFiles(t *testing.T) {
	isolateHook(t)
	repo := newRepo(t, "https://github.com/BrokkAi/slopcop.git")
	writeFile(t, repo, "demo.go", "package demo\n")
	writeFile(t, repo, "theirs.go", "package demo\n")
	rollout := writeCodexEdits(t, repo, "demo.go")
	// The hook's environment names another Codex home; the payload's
	// rollout path is the one read.
	t.Setenv("CODEX_HOME", t.TempDir())
	fake := &fakeService{active: []string{"BrokkAi/slopcop"}, findings: []string{"demo.go", "theirs.go"}}
	server := fake.start(t, repo)

	payload := func(active bool) string {
		return fmt.Sprintf(`{"hook_event_name":"Stop","cwd":%q,"session_id":%q,"transcript_path":%q,"stop_hook_active":%t,"turn_id":"turn-1","model":"gpt-6-luna"}`,
			repo, hookSession, rollout, active)
	}
	output := runHookAs(t, attribution.CodexHarness, server.URL, payload(false))
	if output.Decision != "block" || !strings.Contains(output.Reason, "Fix demo.go") || strings.Contains(output.Reason, "theirs.go") {
		t.Fatalf("output = %+v", output)
	}
	output = runHookAs(t, attribution.CodexHarness, server.URL, payload(true))
	if output.Decision != "" || !strings.Contains(output.SystemMessage, "remain") || fake.checks != 1 {
		t.Fatalf("held output = %+v, checks = %d", output, fake.checks)
	}
}

func TestCodexHookUsesTheResultOfACheckRunByHand(t *testing.T) {
	isolateHook(t)
	t.Setenv("CODEX_THREAD_ID", hookSession)
	repo := newRepo(t, "https://github.com/BrokkAi/slopcop.git")
	writeFile(t, repo, "demo.go", "package demo\n")
	writeCodexEdits(t, repo, "demo.go")
	fake := &fakeService{active: []string{"BrokkAi/slopcop"}, findings: []string{"demo.go"}}
	server := fake.start(t, repo)

	if code, _, stderr := runCLI(t, "check", "--root", repo, "--service", server.URL); code != 1 {
		t.Fatalf("check exit = %d, stderr = %s", code, stderr)
	}
	output := runHookAs(t, attribution.CodexHarness, server.URL, stopPayload(repo, false))
	if output.Decision != "block" || fake.checks != 1 {
		t.Fatalf("output = %+v, checks = %d", output, fake.checks)
	}
}

func TestCodexCheckByHandInASubagentIsTheSessions(t *testing.T) {
	isolateHook(t)
	const subagent = "01a182c8-0000-7000-8000-000000000002"
	repo := newRepo(t, "https://github.com/BrokkAi/slopcop.git")
	writeFile(t, repo, "demo.go", "package demo\n")
	writeCodexEdits(t, repo)
	writeCodexThread(t, subagent, repo, "demo.go")
	// The check runs in the subagent, whose commands name its own thread.
	t.Setenv("CODEX_THREAD_ID", subagent)
	fake := &fakeService{active: []string{"BrokkAi/slopcop"}, findings: []string{"demo.go"}}
	server := fake.start(t, repo)

	if code, _, stderr := runCLI(t, "check", "--root", repo, "--service", server.URL); code != 1 {
		t.Fatalf("check exit = %d, stderr = %s", code, stderr)
	}
	// The session's Stop hook finds the subagent's edit and its check.
	output := runHookAs(t, attribution.CodexHarness, server.URL, stopPayload(repo, false))
	if output.Decision != "block" || fake.checks != 1 {
		t.Fatalf("output = %+v, checks = %d", output, fake.checks)
	}
}

func TestCodexHookWaitsForALateRollout(t *testing.T) {
	isolateHook(t)
	repo := newRepo(t, "https://github.com/BrokkAi/slopcop.git")
	writeFile(t, repo, "demo.go", "package demo\n")
	edited, err := os.ReadFile(writeCodexEdits(t, repo, "demo.go"))
	if err != nil {
		t.Fatal(err)
	}
	rollout := writeCodexEdits(t, repo)
	fake := &fakeService{active: []string{"BrokkAi/slopcop"}, findings: []string{"demo.go"}}
	server := fake.start(t, repo)

	// Codex writes the turn's edit just after the hook first reads.
	done := make(chan error)
	go func() {
		time.Sleep(rolloutSettle / 4)
		done <- os.WriteFile(rollout, edited, 0o600)
	}()
	payload := fmt.Sprintf(`{"hook_event_name":"Stop","cwd":%q,"session_id":%q,"transcript_path":%q}`, repo, hookSession, rollout)
	output := runHookAs(t, attribution.CodexHarness, server.URL, payload)
	if err := <-done; err != nil {
		t.Fatal(err)
	}
	if output.Decision != "block" || fake.checks != 1 {
		t.Fatalf("output = %+v, checks = %d", output, fake.checks)
	}
}

func TestHookStatesArePrunedOnceADay(t *testing.T) {
	dir := t.TempDir()
	old := time.Now().Add(-2 * hookStateLifetime)
	stale := func(name string) string {
		path := filepath.Join(dir, name)
		if err := os.WriteFile(path, []byte("{}"), 0o600); err != nil {
			t.Fatal(err)
		}
		if err := os.Chtimes(path, old, old); err != nil {
			t.Fatal(err)
		}
		return path
	}
	first := stale("first.json")
	saveHookState(filepath.Join(dir, "current.json"), hookState{})
	if _, err := os.Stat(first); !os.IsNotExist(err) {
		t.Fatalf("an over session's state was kept: %v", err)
	}
	second := stale("second.json")
	saveHookState(filepath.Join(dir, "current.json"), hookState{})
	if _, err := os.Stat(second); err != nil {
		t.Fatalf("pruned again within the day: %v", err)
	}
}

func TestBoundedHookText(t *testing.T) {
	got := boundedHookText(strings.Repeat("界", maxHookOutputRunes+1))
	if len([]rune(got)) != maxHookOutputRunes || !strings.HasSuffix(got, "…") {
		t.Fatalf("bounded length = %d", len([]rune(got)))
	}
}
