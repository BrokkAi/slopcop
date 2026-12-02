package cli

import (
	"bytes"
	"database/sql"
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/BrokkAi/slopcop/internal/attribution"
)

const (
	openCodeRootSession  = "ses_1a2b3c4d5e6fV1RootSessionAA"
	openCodeChildSession = "ses_1a2b3c4d5e6fV1ChildSessionA"
)

// writeOpenCodeSession builds an OpenCode 1 database under a new
// XDG_DATA_HOME from the attribution package's fixture, in which the root
// session and its subagent wrote a.go and pkg/c.go, among others, in repo.
func writeOpenCodeSession(t *testing.T, repo string) {
	t.Helper()
	writeOpenCodeFixture(t, "opencode-v1-session.sql", repo)
}

// writeOpenCodeFixture builds an OpenCode database under a new XDG_DATA_HOME
// from a fixture in the attribution package's testdata, with {{repo}}
// replaced by repo.
func writeOpenCodeFixture(t *testing.T, fixture, repo string) {
	t.Helper()
	data, err := os.ReadFile(filepath.Join("..", "attribution", "testdata", fixture))
	if err != nil {
		t.Fatal(err)
	}
	home := t.TempDir()
	t.Setenv("XDG_DATA_HOME", home)
	t.Setenv("OPENCODE_DB", "")
	path := filepath.Join(home, "opencode", "opencode.db")
	if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
		t.Fatal(err)
	}
	db, err := sql.Open("sqlite", path)
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	if _, err := db.Exec(strings.ReplaceAll(string(data), "{{repo}}", filepath.ToSlash(repo))); err != nil {
		t.Fatal(err)
	}
}

// openCodeStopPayload is the payload SlopCop's OpenCode plugin sends when a
// session goes idle.
func openCodeStopPayload(session, repo string, active bool) string {
	return fmt.Sprintf(`{"hook_event_name":"Stop","session_id":%q,"cwd":%q,"stop_hook_active":%t}`, session, repo, active)
}

func TestOpenCodeHookHoldsTheAgentForFindingsInItsFiles(t *testing.T) {
	isolateHook(t)
	repo := newRepo(t, "https://github.com/BrokkAi/slopcop.git")
	writeFile(t, repo, "a.go", "package demo\n")
	writeOpenCodeSession(t, repo)
	fake := &fakeService{active: []string{"BrokkAi/slopcop"}, findings: []string{"a.go"}}
	server := fake.start(t, repo)

	output := runHookAs(t, attribution.OpenCodeHarness, server.URL, openCodeStopPayload(openCodeRootSession, repo, false))
	if output.Decision != "block" || !strings.Contains(output.Reason, "Fix a.go") {
		t.Fatalf("output = %+v", output)
	}
	output = runHookAs(t, attribution.OpenCodeHarness, server.URL, openCodeStopPayload(openCodeRootSession, repo, true))
	if output.Decision != "" || !strings.Contains(output.SystemMessage, "remain") || fake.checks != 1 {
		t.Fatalf("held output = %+v, checks = %d", output, fake.checks)
	}
}

// A subagent's session goes idle when its task ends; its parent's stop
// checks its edits.
func TestOpenCodeHookLeavesASubagentsStopAlone(t *testing.T) {
	isolateHook(t)
	repo := newRepo(t, "https://github.com/BrokkAi/slopcop.git")
	writeFile(t, repo, "a.go", "package demo\n")
	writeOpenCodeSession(t, repo)
	fake := &fakeService{active: []string{"BrokkAi/slopcop"}, findings: []string{"a.go"}}
	server := fake.start(t, repo)

	output := runHookAs(t, attribution.OpenCodeHarness, server.URL, openCodeStopPayload(openCodeChildSession, repo, false))
	if output != (hookOutput{}) || fake.checks != 0 {
		t.Fatalf("output = %+v, checks = %d", output, fake.checks)
	}
}

func TestOpenCodeHookAnswersWithoutAPayload(t *testing.T) {
	cmd := newHookCommand(new(string), "test")
	cmd.SetIn(strings.NewReader(""))
	var out bytes.Buffer
	cmd.SetOut(&out)
	cmd.SetArgs([]string{"opencode"})
	if err := cmd.Execute(); err != nil {
		t.Fatal(err)
	}
	var answer hookOutput
	if err := json.Unmarshal(out.Bytes(), &answer); err != nil || answer.SystemMessage == "" {
		t.Fatalf("answer = %s, %v", out.String(), err)
	}
}

func TestTheOpenCodeGateReadsOpenCodesTools(t *testing.T) {
	t.Setenv("GROK_HOOK_EVENT", "")
	t.Setenv("COPILOT_HOOK_DEPTH", "")
	unchecked := armedRepo(t, false)
	elsewhere := t.TempDir()
	blocked := func(cwd, tool string, args map[string]any) bool {
		t.Helper()
		// The payload SlopCop's OpenCode plugin sends before a tool runs.
		payload, _ := json.Marshal(map[string]any{"cwd": cwd, "tool_name": tool, "tool_input": args})
		cmd := newGateCommand()
		cmd.SetIn(bytes.NewReader(payload))
		cmd.SetArgs([]string{"--hook", "opencode"})
		var errOut bytes.Buffer
		cmd.SetErr(&errOut)
		return cmd.Execute() != nil && strings.Contains(errOut.String(), "push blocked")
	}
	push := "git " + "push origin HEAD"
	for _, c := range []struct {
		name  string
		cwd   string
		tool  string
		args  map[string]any
		block bool
	}{
		{"a push in the session's checkout", unchecked, "bash", map[string]any{"command": push}, true},
		{"a push whose workdir is the checkout", elsewhere, "bash", map[string]any{"command": push, "workdir": unchecked}, true},
		{"a push whose workdir is a relative path", filepath.Dir(unchecked), "bash", map[string]any{"command": push, "workdir": filepath.Base(unchecked)}, true},
		{"a push whose workdir is elsewhere", unchecked, "bash", map[string]any{"command": push, "workdir": elsewhere}, false},
		{"another command", unchecked, "bash", map[string]any{"command": "ls"}, false},
		{"a GitHub MCP pull request", unchecked, "github_create_pull_request", map[string]any{"title": "x"}, true},
		{"a GitHub MCP push under another server name", unchecked, "my-gh_push_files", map[string]any{}, true},
		{"Claude Code's name for the shell", unchecked, "Bash", map[string]any{"command": push}, false},
		{"another tool", unchecked, "read", map[string]any{"filePath": "a.go"}, false},
	} {
		if got := blocked(c.cwd, c.tool, c.args); got != c.block {
			t.Errorf("%s: blocked = %t, want %t", c.name, got, c.block)
		}
	}
}

func TestOpenCodeReadsAPOSIXDrivePathAsWindowsDoes(t *testing.T) {
	for in, want := range map[string]string{
		"/c/repo":          "C:/repo",
		"/C:/repo":         "C:/repo",
		`/d:\repo`:         `D:/repo`,
		"/cygdrive/e/repo": "E:/repo",
		"/mnt/f/repo":      "F:/repo",
		"/c":               "C:/",
		"/tmp/repo":        "/tmp/repo",
		"/cd/repo":         "/cd/repo",
		"repo":             "repo",
	} {
		if got := openCodeWindowsPath(in); got != want {
			t.Errorf("openCodeWindowsPath(%q) = %q, want %q", in, got, want)
		}
	}
}

// capturedPluginCall is one call SlopCop's OpenCode plugin made to slopcop in
// a live OpenCode 1.18.26 session, from testdata.
type capturedPluginCall struct {
	Command string          `json:"command"`
	Payload json.RawMessage `json:"payload"`
}

// capturedPluginCalls reads the calls captured live, with {{repo}} replaced
// by repo.
func capturedPluginCalls(t *testing.T, repo string) []capturedPluginCall {
	t.Helper()
	data, err := os.ReadFile(filepath.Join("testdata", "opencode-1.18.26-plugin-payloads.json"))
	if err != nil {
		t.Fatal(err)
	}
	quoted, _ := json.Marshal(repo)
	data = bytes.ReplaceAll(data, []byte(`"{{repo}}"`), quoted)
	var captured struct {
		Calls []capturedPluginCall `json:"calls"`
	}
	if err := json.Unmarshal(data, &captured); err != nil {
		t.Fatal(err)
	}
	return captured.Calls
}

// The Stops captured live: the session's first stop is held for a finding in
// a file it wrote, the stop after the hold lets it go, and the subagent's is
// left to its parent.
func TestOpenCodeHookOnCapturedStops(t *testing.T) {
	isolateHook(t)
	repo := newRepo(t, "https://github.com/BrokkAi/slopcop.git")
	writeFile(t, repo, "notes.txt", "first\nsecond\n")
	writeOpenCodeFixture(t, "opencode-1.18.26-session.sql", repo)
	fake := &fakeService{active: []string{"BrokkAi/slopcop"}, findings: []string{"notes.txt"}}
	server := fake.start(t, repo)

	var stops []string
	for _, call := range capturedPluginCalls(t, repo) {
		if call.Command == "hook opencode" {
			stops = append(stops, string(call.Payload))
		}
	}
	if len(stops) != 4 {
		t.Fatalf("captured %d stops, want 4", len(stops))
	}
	if output := runHookAs(t, attribution.OpenCodeHarness, server.URL, stops[0]); output.Decision != "block" || !strings.Contains(output.Reason, "notes.txt") {
		t.Fatalf("first stop: output = %+v", output)
	}
	if output := runHookAs(t, attribution.OpenCodeHarness, server.URL, stops[1]); output.Decision != "" || !strings.Contains(output.SystemMessage, "remain") {
		t.Fatalf("stop after the hold: output = %+v", output)
	}
	checks := fake.checks
	if output := runHookAs(t, attribution.OpenCodeHarness, server.URL, stops[2]); output != (hookOutput{}) || fake.checks != checks {
		t.Fatalf("subagent's stop: output = %+v, checks = %d, want %d", output, fake.checks, checks)
	}
}

// The gate calls captured live: OpenCode's bash tool names its workdir, and
// only the push is blocked.
func TestOpenCodeGateOnCapturedCalls(t *testing.T) {
	t.Setenv("GROK_HOOK_EVENT", "")
	t.Setenv("COPILOT_HOOK_DEPTH", "")
	unchecked := armedRepo(t, false)
	var blocked []bool
	for _, call := range capturedPluginCalls(t, unchecked) {
		if call.Command != "gate --hook opencode" {
			continue
		}
		cmd := newGateCommand()
		cmd.SetIn(bytes.NewReader(call.Payload))
		cmd.SetArgs([]string{"--hook", "opencode"})
		var errOut bytes.Buffer
		cmd.SetErr(&errOut)
		blocked = append(blocked, cmd.Execute() != nil && strings.Contains(errOut.String(), "push blocked"))
	}
	if want := []bool{false, false, true}; fmt.Sprint(blocked) != fmt.Sprint(want) {
		t.Fatalf("blocked = %v, want %v", blocked, want)
	}
}
