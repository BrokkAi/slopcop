package cli

import (
	"bytes"
	"context"
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/spf13/cobra"
)

// cursorPayload reads a Cursor hook payload from the attribution package's
// testdata, with {{REPO}} replaced by repo and the fields in set replaced.
// The payloads follow Cursor's hooks documentation.
func cursorPayload(t *testing.T, name, repo string, set map[string]any) string {
	t.Helper()
	data, err := os.ReadFile(filepath.Join("..", "attribution", "testdata", name))
	if err != nil {
		t.Fatal(err)
	}
	quoted, _ := json.Marshal(repo)
	var payload map[string]any
	if err := json.Unmarshal([]byte(strings.ReplaceAll(string(data), "{{REPO}}", string(quoted[1:len(quoted)-1]))), &payload); err != nil {
		t.Fatal(err)
	}
	for key, value := range set {
		payload[key] = value
	}
	out, _ := json.Marshal(payload)
	return string(out)
}

// runCursorHookWith runs `slopcop hook cursor` on payload and returns the
// answer as Cursor reads it.
func runCursorHookWith(t *testing.T, serviceURL, payload string) cursorHookAnswer {
	t.Helper()
	if os.Getenv("GROK_HOOK_EVENT") != "" {
		t.Fatal("GROK_HOOK_EVENT is set; the hook would stand down")
	}
	command := &cobra.Command{}
	command.SetContext(context.Background())
	command.SetIn(strings.NewReader(payload))
	return cursorAnswer(withoutServiceNotice(runCursorHook(command, serviceURL, "test")))
}

func TestCursorHookFollowsUpOnFindingsInTheFilesItEdited(t *testing.T) {
	isolateHook(t)
	t.Setenv("GROK_HOOK_EVENT", "")
	repo := newRepo(t, "https://github.com/BrokkAi/slopcop.git")
	writeFile(t, repo, "calc.py", "def add(a, b):\n    return a + b\n")
	fake := &fakeService{active: []string{"BrokkAi/slopcop"}, findings: []string{"calc.py"}}
	server := fake.start(t, repo)

	// Before any recorded edit, the conversation wrote nothing here.
	if answer := runCursorHookWith(t, server.URL, cursorPayload(t, "cursor-stop-docs.json", repo, nil)); answer != (cursorHookAnswer{}) || fake.checks != 0 {
		t.Fatalf("answer before an edit = %+v, checks = %d", answer, fake.checks)
	}
	if answer := runCursorHookWith(t, server.URL, cursorPayload(t, "cursor-afterFileEdit-docs.json", repo, nil)); answer != (cursorHookAnswer{}) {
		t.Fatalf("afterFileEdit answer = %+v", answer)
	}
	answer := runCursorHookWith(t, server.URL, cursorPayload(t, "cursor-stop-docs.json", repo, nil))
	if !strings.Contains(answer.FollowupMessage, "Fix calc.py") || fake.checks != 1 {
		t.Fatalf("answer = %+v, checks = %d", answer, fake.checks)
	}
	if got := fake.lastAttribution; got == nil || got.Harness != "cursor" || len(got.Models) != 1 ||
		got.Models[0].Model != "claude-opus-4-7" || got.Models[0].Effort != "max" {
		t.Fatalf("attribution = %+v", got)
	}
	// The follow-up's turn ends in another stop, with loop_count 1: the
	// finding is said once, not sent again as a follow-up.
	answer = runCursorHookWith(t, server.URL, cursorPayload(t, "cursor-stop-docs.json", repo, map[string]any{"loop_count": 1}))
	if answer.FollowupMessage != "" || !strings.Contains(answer.SystemMessage, "remain") || fake.checks != 1 {
		t.Fatalf("answer after the follow-up = %+v, checks = %d", answer, fake.checks)
	}
}

func TestCursorHookLeavesAnAbortedTurnAlone(t *testing.T) {
	isolateHook(t)
	t.Setenv("GROK_HOOK_EVENT", "")
	repo := newRepo(t, "https://github.com/BrokkAi/slopcop.git")
	writeFile(t, repo, "calc.py", "def add(a, b):\n    return a + b\n")
	fake := &fakeService{active: []string{"BrokkAi/slopcop"}, findings: []string{"calc.py"}}
	server := fake.start(t, repo)
	runCursorHookWith(t, server.URL, cursorPayload(t, "cursor-afterFileEdit-docs.json", repo, nil))
	for _, status := range []string{"aborted", "error"} {
		if answer := runCursorHookWith(t, server.URL, cursorPayload(t, "cursor-stop-docs.json", repo, map[string]any{"status": status})); answer != (cursorHookAnswer{}) {
			t.Fatalf("%s: answer = %+v", status, answer)
		}
	}
	if fake.checks != 0 {
		t.Fatalf("checks = %d", fake.checks)
	}
}

func TestCursorHookSaysWhenItCannotReadThePayload(t *testing.T) {
	isolateHook(t)
	t.Setenv("GROK_HOOK_EVENT", "")
	answer := runCursorHookWith(t, "http://127.0.0.1:1", "")
	if answer.FollowupMessage != "" || !strings.Contains(answer.SystemMessage, "payload") {
		t.Fatalf("answer = %+v", answer)
	}
}

// cursorGate runs `slopcop gate --hook cursor` on payload and returns the
// permission it answers with.
func cursorGate(t *testing.T, payload string) map[string]string {
	t.Helper()
	cmd := newGateCommand()
	cmd.SetIn(strings.NewReader(payload))
	cmd.SetArgs([]string{"--hook", "cursor"})
	var out, errOut bytes.Buffer
	cmd.SetOut(&out)
	cmd.SetErr(&errOut)
	if err := cmd.Execute(); err != nil {
		t.Fatalf("gate failed: %v\n%s", err, errOut.String())
	}
	var answer map[string]string
	if err := json.Unmarshal(out.Bytes(), &answer); err != nil {
		t.Fatalf("gate answer %q: %v", out.String(), err)
	}
	return answer
}

func TestCursorGateAnswersEveryShellCommand(t *testing.T) {
	t.Setenv("GROK_HOOK_EVENT", "")
	unchecked, checked := armedRepo(t, false), armedRepo(t, true)

	denied := cursorGate(t, cursorPayload(t, "cursor-beforeShellExecution-docs.json", unchecked, nil))
	if denied["permission"] != "deny" || !strings.Contains(denied["agent_message"], "push blocked") || denied["user_message"] != denied["agent_message"] {
		t.Fatalf("push from an unchecked tree = %+v", denied)
	}
	// Cursor blocks a command whose permission hook answers nothing it can
	// read, so an allowed command is answered too.
	for _, payload := range []string{
		cursorPayload(t, "cursor-beforeShellExecution-docs.json", checked, nil),
		cursorPayload(t, "cursor-beforeShellExecution-docs.json", unchecked, map[string]any{"command": "git status"}),
	} {
		if answer := cursorGate(t, payload); answer["permission"] != "allow" {
			t.Fatalf("answer = %+v for %s", answer, payload)
		}
	}
	// Without cwd, the command runs in the first workspace root.
	if answer := cursorGate(t, cursorPayload(t, "cursor-beforeShellExecution-docs.json", unchecked, map[string]any{"cwd": ""})); answer["permission"] != "deny" {
		t.Fatalf("push without cwd = %+v", answer)
	}
	if answer := cursorGate(t, "not json"); answer["permission"] != "deny" || !strings.Contains(answer["agent_message"], "invalid cursor hook input") {
		t.Fatalf("invalid payload = %+v", answer)
	}
}

// The grok TUI also runs .cursor/hooks.json, beside its own hooks in ~/.grok
// where SlopCop's grok hook and gate do the work, so the Cursor hooks stand
// down there.
func TestCursorHooksStandDownUnderTheGrokTUI(t *testing.T) {
	isolateHook(t)
	repo := newRepo(t, "https://github.com/BrokkAi/slopcop.git")
	writeFile(t, repo, "calc.py", "def add(a, b):\n    return a + b\n")
	fake := &fakeService{active: []string{"BrokkAi/slopcop"}, findings: []string{"calc.py"}}
	server := fake.start(t, repo)
	t.Setenv("GROK_HOOK_EVENT", "")
	runCursorHookWith(t, server.URL, cursorPayload(t, "cursor-afterFileEdit-docs.json", repo, nil))

	t.Setenv("GROK_HOOK_EVENT", "Stop")
	command := &cobra.Command{}
	command.SetContext(context.Background())
	command.SetIn(strings.NewReader(cursorPayload(t, "cursor-stop-docs.json", repo, nil)))
	if output := runCursorHook(command, server.URL, "test"); output != (hookOutput{}) || fake.checks != 0 {
		t.Fatalf("output = %+v, checks = %d", output, fake.checks)
	}

	t.Setenv("GROK_HOOK_EVENT", "PreToolUse")
	cmd := newGateCommand()
	cmd.SetIn(strings.NewReader(cursorPayload(t, "cursor-beforeShellExecution-docs.json", armedRepo(t, false), nil)))
	cmd.SetArgs([]string{"--hook", "cursor"})
	var out bytes.Buffer
	cmd.SetOut(&out)
	if err := cmd.Execute(); err != nil || out.Len() != 0 {
		t.Fatalf("gate under grok: err = %v, output %q", err, out.String())
	}
}

// A workspace can hold several repositories; an edit in any of them is
// checked, not only one in the first root.
func TestCursorHookChecksEveryRepositoryInTheWorkspace(t *testing.T) {
	isolateHook(t)
	t.Setenv("GROK_HOOK_EVENT", "")
	first := newRepo(t, "https://github.com/BrokkAi/other.git")
	second := newRepo(t, "https://github.com/BrokkAi/slopcop.git")
	writeFile(t, second, "calc.py", "def add(a, b):\n    return a + b\n")
	fake := &fakeService{active: []string{"BrokkAi/slopcop"}, findings: []string{"calc.py"}}
	server := fake.start(t, second)

	runCursorHookWith(t, server.URL, cursorPayload(t, "cursor-afterFileEdit-docs.json", second, nil))
	stop := cursorPayload(t, "cursor-stop-docs.json", second, map[string]any{"workspace_roots": []string{first, second}})
	answer := runCursorHookWith(t, server.URL, stop)
	if !strings.Contains(answer.FollowupMessage, "Fix calc.py") || fake.checks != 1 {
		t.Fatalf("answer = %+v, checks = %d", answer, fake.checks)
	}
}

// The payloads Cursor Agent CLI 2026.12.02 sent, captured live: afterFileEdit
// names the model's family and stop the model as selected, with no model_id
// or model_params. The check gets the family with the selected effort.
func TestCursorHookOnCapturedPayloads(t *testing.T) {
	isolateHook(t)
	t.Setenv("GROK_HOOK_EVENT", "")
	repo := newRepo(t, "https://github.com/BrokkAi/slopcop.git")
	writeFile(t, repo, "calc.py", "def add(a, b):\n    return a + b\n")
	fake := &fakeService{active: []string{"BrokkAi/slopcop"}, findings: []string{"calc.py"}}
	server := fake.start(t, repo)

	runCursorHookWith(t, server.URL, cursorPayload(t, "cursor-afterFileEdit-2026.12.02.json", repo, nil))
	answer := runCursorHookWith(t, server.URL, cursorPayload(t, "cursor-stop-2026.12.02.json", repo, nil))
	if !strings.Contains(answer.FollowupMessage, "Fix calc.py") || fake.checks != 1 {
		t.Fatalf("answer = %+v, checks = %d", answer, fake.checks)
	}
	got := fake.lastAttribution
	if got == nil || got.HarnessVersion != "2026.12.02-5c6ebdc" || len(got.Models) != 1 ||
		got.Models[0].Model != "grok-4.7" || got.Models[0].Effort != "medium" {
		t.Fatalf("attribution = %+v", got)
	}
}

// Cursor Agent CLI sends beforeShellExecution with an empty cwd (captured
// live with 2026.08.25), so the gate judges the command in the workspace root.
func TestCursorGateOnACapturedPayload(t *testing.T) {
	t.Setenv("GROK_HOOK_EVENT", "")
	unchecked := armedRepo(t, false)
	if answer := cursorGate(t, cursorPayload(t, "cursor-beforeShellExecution-2026.08.25.json", unchecked, nil)); answer["permission"] != "allow" {
		t.Fatalf("status = %+v", answer)
	}
	sends := cursorPayload(t, "cursor-beforeShellExecution-2026.08.25.json", unchecked, map[string]any{"command": "git status && git " + "push"})
	if answer := cursorGate(t, sends); answer["permission"] != "deny" || !strings.Contains(answer["agent_message"], "push blocked") {
		t.Fatalf("sends = %+v", answer)
	}
}
