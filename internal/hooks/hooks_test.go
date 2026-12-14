package hooks

import (
	"bytes"
	"encoding/json"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"slices"
	"strconv"
	"strings"
	"testing"
	"time"
)

func isolateHome(t *testing.T) string {
	t.Helper()
	home := t.TempDir()
	t.Setenv("HOME", home)
	t.Setenv("USERPROFILE", home)
	t.Setenv("CLAUDE_CONFIG_DIR", "")
	t.Setenv("CODEX_HOME", "")
	t.Setenv("GROK_HOME", "")
	t.Setenv("COPILOT_HOME", "")
	t.Setenv("XDG_CONFIG_HOME", "")
	if err := os.MkdirAll(filepath.Join(home, ".claude"), 0o755); err != nil {
		t.Fatal(err)
	}
	return home
}

func writeConfig(t *testing.T, path, content string) {
	t.Helper()
	if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(path, []byte(content), 0o640); err != nil {
		t.Fatal(err)
	}
}

func readConfig(t *testing.T, path string) []byte {
	t.Helper()
	data, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	return data
}

func TestInstallIsIdempotentAndRemoveUndoesIt(t *testing.T) {
	home := isolateHome(t)
	path := filepath.Join(home, ".claude", "settings.json")

	result, err := Install()
	if err != nil {
		t.Fatal(err)
	}
	if len(result.ChangedPaths) != 1 || result.ChangedPaths[0] != path {
		t.Fatalf("result = %+v", result)
	}
	data := readConfig(t, path)
	if bytes.Count(data, []byte(`"command": "slopcop hook claude || true"`)) != 1 || !bytes.Contains(data, []byte(`"timeout": 720`)) {
		t.Fatalf("settings.json =\n%s", data)
	}
	if !bytes.Contains(data, []byte(`"command": "slopcop gate --hook claude"`)) {
		t.Fatalf("settings.json has no push gate:\n%s", data)
	}
	if !GateInstalled("") {
		t.Fatal("GateInstalled = false after user-level install")
	}

	result, err = Install()
	if err != nil || len(result.ChangedPaths) != 0 {
		t.Fatalf("second install = %+v, %v", result, err)
	}
	if !bytes.Equal(data, readConfig(t, path)) {
		t.Fatal("second install rewrote settings.json")
	}

	result, err = Remove()
	if err != nil || len(result.ChangedPaths) != 1 {
		t.Fatalf("remove = %+v, %v", result, err)
	}
	if got := string(readConfig(t, path)); got != "{}\n" {
		t.Fatalf("remove left %q", got)
	}
	if GateInstalled("") {
		t.Fatal("GateInstalled = true after removal")
	}
	result, err = Remove()
	if err != nil || len(result.ChangedPaths) != 0 {
		t.Fatalf("second remove = %+v, %v", result, err)
	}
}

func TestInstallAndRemovePreserveUserConfiguration(t *testing.T) {
	home := isolateHome(t)
	path := filepath.Join(home, ".claude", "settings.json")
	writeConfig(t, path, `{
  "theme": "dark",
  "hooks": {
    "Stop": [
      {"matcher": "mine", "hooks": [
        {"type": "command", "command": "my-stop"},
        {"type": "command", "command": "slopcop hook claude", "timeout": 1},
        {"type": "command", "command": "slopcop hook claude"}
      ]},
      {"matcher": "only-slopcop", "hooks": [{"type": "command", "command": "slopcop hook claude"}]}
    ],
    "PostToolUse": [{"hooks": [{"type": "command", "command": "slopcop hook claude"}]}]
  },
  "unknown": {"keep": 12345678901234567890}
}
`)

	if _, err := Install(); err != nil {
		t.Fatal(err)
	}
	installed := readConfig(t, path)
	// The legacy handlers under Stop become one guarded handler; the one
	// under PostToolUse is not SlopCop's Stop hook and stays.
	if bytes.Count(installed, []byte(`"command": "slopcop hook claude || true"`)) != 1 ||
		bytes.Count(installed, []byte(`"command": "slopcop hook claude"`)) != 1 {
		t.Fatalf("Stop dedup or unrelated event preservation failed:\n%s", installed)
	}
	for _, want := range []string{`"theme": "dark"`, `"command": "my-stop"`, `"matcher": "mine"`, `"keep": 12345678901234567890`} {
		if !bytes.Contains(installed, []byte(want)) {
			t.Errorf("installed settings lack %s", want)
		}
	}
	if bytes.Contains(installed, []byte("only-slopcop")) {
		t.Error("a group made empty by deduplication was retained")
	}

	if _, err := Remove(); err != nil {
		t.Fatal(err)
	}
	removed := readConfig(t, path)
	if bytes.Contains(removed, []byte(`"slopcop hook claude || true"`)) || bytes.Count(removed, []byte(`"command": "slopcop hook claude"`)) != 1 {
		t.Fatalf("remove did not limit itself to Stop:\n%s", removed)
	}
	for _, want := range []string{`"theme": "dark"`, `"command": "my-stop"`, `"PostToolUse"`, `"keep": 12345678901234567890`} {
		if !bytes.Contains(removed, []byte(want)) {
			t.Errorf("removed settings lack %s", want)
		}
	}
}

func TestInstallKeepsKeyOrderAndText(t *testing.T) {
	home := isolateHome(t)
	path := filepath.Join(home, ".claude", "settings.json")
	writeConfig(t, path, `{"zeta": 1, "statusLine": {"command": "a && b > c <d>"}, "alpha": [true, null, 1.50]}`)

	if _, err := Install(); err != nil {
		t.Fatal(err)
	}
	if _, err := Remove(); err != nil {
		t.Fatal(err)
	}
	want := `{
  "zeta": 1,
  "statusLine": {
    "command": "a && b > c <d>"
  },
  "alpha": [
    true,
    null,
    1.50
  ]
}
`
	if got := string(readConfig(t, path)); got != want {
		t.Fatalf("settings.json =\n%s\nwant\n%s", got, want)
	}
}

func TestNullOrEmptySettingsAreAnEmptyObject(t *testing.T) {
	home := isolateHome(t)
	path := filepath.Join(home, ".claude", "settings.json")
	for _, content := range []string{"null", "", "  \n"} {
		writeConfig(t, path, content)
		if _, err := Install(); err != nil {
			t.Fatalf("Install of %q: %v", content, err)
		}
		if !bytes.Contains(readConfig(t, path), []byte(`"command": "slopcop hook claude || true"`)) {
			t.Fatalf("Install of %q did not add the hook", content)
		}
	}
}

func TestMalformedSettingsAreNotOverwritten(t *testing.T) {
	home := isolateHome(t)
	path := filepath.Join(home, ".claude", "settings.json")
	for _, content := range []string{`{"hooks":`, `{"hooks":"wrong"}`, `{"hooks":{"Stop":[{"hooks":"wrong"}]}}`, `[]`, `{} {}`} {
		writeConfig(t, path, content)
		if _, err := Install(); err == nil {
			t.Fatalf("Install accepted %s", content)
		}
		if got := string(readConfig(t, path)); got != content {
			t.Fatalf("file changed from %q to %q", content, got)
		}
	}
}

func TestInstallWritesThroughASymbolicLink(t *testing.T) {
	home := isolateHome(t)
	dotfiles := filepath.Join(home, "dotfiles", "settings.json")
	writeConfig(t, dotfiles, `{"theme": "dark"}`)
	link := filepath.Join(home, ".claude", "settings.json")
	if err := os.Symlink(dotfiles, link); err != nil {
		t.Skipf("symbolic links are unavailable: %v", err)
	}

	if _, err := Install(); err != nil {
		t.Fatal(err)
	}
	info, err := os.Lstat(link)
	if err != nil {
		t.Fatal(err)
	}
	if info.Mode()&os.ModeSymlink == 0 {
		t.Fatal("install replaced the symbolic link with a file")
	}
	if !bytes.Contains(readConfig(t, dotfiles), []byte("slopcop hook claude")) {
		t.Fatal("install did not write the linked file")
	}
}

func TestInstallUsesClaudeConfigDirAndPreservesMode(t *testing.T) {
	home := isolateHome(t)
	custom := filepath.Join(home, "custom-claude")
	t.Setenv("CLAUDE_CONFIG_DIR", custom)
	if err := os.MkdirAll(custom, 0o755); err != nil {
		t.Fatal(err)
	}
	path := filepath.Join(custom, "settings.json")
	writeConfig(t, path, `{"custom":true}`)
	if err := os.Chmod(path, 0o640); err != nil {
		t.Fatal(err)
	}

	if _, err := Install(); err != nil {
		t.Fatal(err)
	}
	if !bytes.Contains(readConfig(t, path), []byte("slopcop hook claude")) {
		t.Fatal("install did not use CLAUDE_CONFIG_DIR")
	}
	if _, err := os.Stat(filepath.Join(home, ".claude", "settings.json")); !os.IsNotExist(err) {
		t.Fatalf("install wrote ~/.claude/settings.json: %v", err)
	}
	info, err := os.Stat(path)
	if err != nil {
		t.Fatal(err)
	}
	// Windows reports only a read-only bit, so 0o640 reads back as 0o666.
	if runtime.GOOS != "windows" && info.Mode().Perm() != 0o640 {
		t.Fatalf("mode = %o", info.Mode().Perm())
	}
}

func TestInstallAddsTheCodexHook(t *testing.T) {
	home := isolateHome(t)
	codex := filepath.Join(home, "custom-codex")
	t.Setenv("CODEX_HOME", codex)
	if err := os.MkdirAll(codex, 0o755); err != nil {
		t.Fatal(err)
	}
	path := filepath.Join(codex, "hooks.json")
	writeConfig(t, path, `{"description": "keep", "hooks": {"Stop": [{"matcher": "mine", "hooks": [{"type": "command", "command": "mine"}]}]}}`)

	result, err := Install()
	if err != nil {
		t.Fatal(err)
	}
	if !result.NeedsTrust || len(result.Installed) != 2 || len(result.ChangedPaths) != 2 {
		t.Fatalf("result = %+v", result)
	}
	data := readConfig(t, path)
	for _, want := range []string{
		`"description": "keep"`, `"command": "mine"`,
		`"command": "slopcop hook codex || true"`, `"commandWindows": "slopcop hook codex || exit /b 0"`, `"timeout": 720`,
	} {
		if !bytes.Contains(data, []byte(want)) {
			t.Errorf("hooks.json lacks %s:\n%s", want, data)
		}
	}
	if _, err := os.Stat(filepath.Join(home, ".codex")); !os.IsNotExist(err) {
		t.Fatalf("install used ~/.codex instead of CODEX_HOME: %v", err)
	}

	// An unchanged hook keeps its hash, so Codex keeps trusting it; init
	// still reminds, since Codex says nothing of a hook it skips.
	result, err = Install()
	if err != nil || !result.NeedsTrust || len(result.ChangedPaths) != 0 {
		t.Fatalf("second install = %+v, %v", result, err)
	}
	if _, err := Remove(); err != nil {
		t.Fatal(err)
	}
	removed := readConfig(t, path)
	if bytes.Contains(removed, []byte("slopcop hook")) || !bytes.Contains(removed, []byte(`"command": "mine"`)) {
		t.Fatalf("hooks.json after removal:\n%s", removed)
	}
}

func TestInstallAddsTheGrokHookInAFileOfItsOwn(t *testing.T) {
	home := isolateHome(t)
	grok := filepath.Join(home, "custom-grok")
	t.Setenv("GROK_HOME", grok)
	mine := filepath.Join(grok, "hooks", "mine.json")
	writeConfig(t, mine, `{"hooks": {"Stop": [{"hooks": [{"type": "command", "command": "mine"}]}]}}`)

	result, err := Install()
	if err != nil {
		t.Fatal(err)
	}
	if result.NeedsTrust || len(result.Installed) != 2 || len(result.Gates) != 2 ||
		!slices.Contains(result.Gates, "grok") || !slices.Contains(result.Gates, "claude") {
		t.Fatalf("result = %+v", result)
	}
	path := filepath.Join(grok, "hooks", "slopcop.json")
	data, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	for _, want := range []string{
		`"Stop"`, `"command": "slopcop hook grok || true"`,
		`"PreToolUse"`, `"command": "slopcop gate --hook grok"`,
		`"matcher": "^(run_terminal_command|Bash|mcp__.+__(create_pull_request|push_files))$"`,
		`"timeout": 720`,
	} {
		if !bytes.Contains(data, []byte(want)) {
			t.Errorf("slopcop.json lacks %s:\n%s", want, data)
		}
	}
	if _, err := os.Stat(filepath.Join(home, ".grok")); !os.IsNotExist(err) {
		t.Fatalf("install used ~/.grok instead of GROK_HOME: %v", err)
	}

	if _, err := Remove(); err != nil {
		t.Fatal(err)
	}
	removed, err := os.ReadFile(path)
	if err != nil || bytes.Contains(removed, []byte("slopcop hook")) || bytes.Contains(removed, []byte("slopcop gate")) {
		t.Fatalf("slopcop.json after removal: %s, %v", removed, err)
	}
	if kept := readConfig(t, mine); !bytes.Contains(kept, []byte(`"command": "mine"`)) {
		t.Fatalf("the user's hook file changed:\n%s", kept)
	}
}

func TestAnUnreadableSettingsFileLeavesTheOtherHarnessUpdated(t *testing.T) {
	home := isolateHome(t)
	if err := os.MkdirAll(filepath.Join(home, ".codex"), 0o755); err != nil {
		t.Fatal(err)
	}
	codex := filepath.Join(home, ".codex", "hooks.json")
	writeConfig(t, codex, `{"hooks":`)
	claude := filepath.Join(home, ".claude", "settings.json")

	result, err := Install()
	if err == nil || !strings.Contains(err.Error(), "hooks.json") {
		t.Fatalf("Install error = %v", err)
	}
	if len(result.ChangedPaths) != 1 || result.ChangedPaths[0] != claude || result.NeedsTrust {
		t.Fatalf("result = %+v", result)
	}
	if !bytes.Contains(readConfig(t, claude), []byte("slopcop hook claude")) {
		t.Fatal("Install left Claude Code without the hook")
	}

	result, err = Remove()
	if err == nil || len(result.ChangedPaths) != 1 || bytes.Contains(readConfig(t, claude), []byte("slopcop hook")) {
		t.Fatalf("Remove = %+v, %v", result, err)
	}
	if got := string(readConfig(t, codex)); got != `{"hooks":` {
		t.Fatalf("hooks.json changed to %q", got)
	}

	// The other way round: a broken Claude Code settings file, which comes
	// first, does not keep Codex from its hook.
	writeConfig(t, claude, `{"hooks":`)
	writeConfig(t, codex, `{}`)
	result, err = Install()
	if err == nil || len(result.ChangedPaths) != 1 || result.ChangedPaths[0] != codex {
		t.Fatalf("Install = %+v, %v", result, err)
	}
}

func TestInstallNeedsNoHomeWithTheHarnessDirectoriesSet(t *testing.T) {
	dir := t.TempDir()
	t.Setenv("HOME", "")
	t.Setenv("USERPROFILE", "")
	t.Setenv("CLAUDE_CONFIG_DIR", dir)
	t.Setenv("CODEX_HOME", "")
	t.Setenv("GROK_HOME", "")
	t.Setenv("COPILOT_HOME", "")
	result, err := Install()
	if err != nil || len(result.ChangedPaths) != 1 {
		t.Fatalf("result = %+v, err = %v", result, err)
	}
}

func TestHandlersStayTheSame(t *testing.T) {
	// Codex trusts a hook by its handler's hash: a change here makes every
	// Codex user trust the hook again.
	for name, want := range map[string]string{
		"claude": `{"type":"command","command":"slopcop hook claude || true","timeout":720,"statusMessage":"Checking the change with SlopCop"}`,
		"codex":  `{"type":"command","command":"slopcop hook codex || true","commandWindows":"slopcop hook codex || exit /b 0","timeout":720,"statusMessage":"Checking the change with SlopCop"}`,
	} {
		var h harness
		for _, candidate := range harnesses() {
			if candidate.name == name {
				h = candidate
			}
		}
		var out bytes.Buffer
		if err := encodeValue(&out, h.handler(), ""); err != nil {
			t.Fatal(err)
		}
		var compact bytes.Buffer
		if err := json.Compact(&compact, out.Bytes()); err != nil {
			t.Fatal(err)
		}
		if compact.String() != want {
			t.Errorf("%s handler = %s\nwant %s", name, compact.String(), want)
		}
	}
	if seconds, _ := strconv.Atoi(hookTimeoutSeconds); CheckTimeout+time.Minute > time.Duration(seconds)*time.Second {
		t.Errorf("CheckTimeout %v leaves too little of the hook's %ss", CheckTimeout, hookTimeoutSeconds)
	}
}

func TestNoHarnessInstallsNothing(t *testing.T) {
	home := t.TempDir()
	t.Setenv("HOME", home)
	t.Setenv("USERPROFILE", home)
	t.Setenv("CLAUDE_CONFIG_DIR", "")
	t.Setenv("CODEX_HOME", "")
	t.Setenv("GROK_HOME", "")
	t.Setenv("COPILOT_HOME", "")
	result, err := Install()
	if err != nil || len(result.ChangedPaths) != 0 || len(result.Installed) != 0 {
		t.Fatalf("result = %+v, err = %v", result, err)
	}
	if entries, err := os.ReadDir(home); err != nil || len(entries) != 0 {
		t.Fatalf("home entries = %v, err = %v", entries, err)
	}
}

func TestCommandNeverExitsTwo(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("the fake slopcop is a shell script")
	}
	bin := t.TempDir()
	t.Setenv("PATH", bin+string(os.PathListSeparator)+os.Getenv("PATH"))
	// A slopcop from before the hook exits 2 on it.
	script := "#!/bin/sh\necho 'unknown command \"hook\"' >&2\nexit 2\n"
	if err := os.WriteFile(filepath.Join(bin, "slopcop"), []byte(script), 0o755); err != nil {
		t.Fatal(err)
	}
	for _, h := range []harness{{name: "claude"}, {name: "codex"}} {
		if out, err := exec.Command("sh", "-c", h.command()).CombinedOutput(); err != nil {
			t.Fatalf("%q failed: %v\n%s", h.command(), err, out)
		}
	}
}

func TestCommandProblemProbesTheSlopcopOnPath(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("the fake slopcop is a shell script")
	}
	bin := t.TempDir()
	t.Setenv("PATH", bin)
	if problem := CommandProblem([]string{"claude"}); !strings.Contains(problem, "no slopcop is on PATH") {
		t.Fatalf("problem with none on PATH = %q", problem)
	}
	fake := filepath.Join(bin, "slopcop")
	for _, tc := range []struct {
		name, script string
		ok           bool
	}{
		{"knows the hook", "#!/bin/sh\necho '{\"systemMessage\":\"could not read the payload\"}'\n", true},
		// A slopcop from before Codex answers {} for a harness it does not
		// know.
		{"knows only Claude Code", "#!/bin/sh\n[ \"$2\" = claude ] && echo '{\"systemMessage\":\"x\"}' || echo '{}'\n", false},
		{"has no hook", "#!/bin/sh\necho 'unknown command \"hook\"' >&2\nexit 2\n", false},
	} {
		if err := os.WriteFile(fake, []byte(tc.script), 0o755); err != nil {
			t.Fatal(err)
		}
		if problem := CommandProblem([]string{"claude", "codex"}); (problem == "") != tc.ok {
			t.Fatalf("%s: problem = %q", tc.name, problem)
		}
	}
}

func TestRepositoryHooksInstallAndRemove(t *testing.T) {
	repo := t.TempDir()
	for i := 0; i < 2; i++ {
		if _, err := Repository(repo, true, nil); err != nil {
			t.Fatal(err)
		}
	}
	claude := readConfig(t, filepath.Join(repo, ".claude/settings.local.json"))
	if bytes.Count(claude, []byte("slopcop gate --hook claude")) != 1 || bytes.Count(claude, []byte("slopcop hook claude")) != 1 {
		t.Fatalf("duplicate or missing hook: %s", claude)
	}
	if !bytes.Contains(claude, []byte(`"matcher": "^(Bash|mcp__.+__(create_pull_request|push_files))$"`)) {
		t.Fatalf("gate matcher: %s", claude)
	}
	codex := readConfig(t, filepath.Join(repo, ".codex/hooks.json"))
	if bytes.Count(codex, []byte("slopcop gate --hook codex")) != 1 || bytes.Count(codex, []byte(`"slopcop hook codex || true"`)) != 1 ||
		!bytes.Contains(codex, []byte(`"matcher": "Bash"`)) {
		t.Fatalf("duplicate or missing Codex hook or gate: %s", codex)
	}
	if _, err := Repository(repo, false, nil); err != nil {
		t.Fatal(err)
	}
	for _, path := range []string{".claude/settings.local.json", ".codex/hooks.json"} {
		if data := readConfig(t, filepath.Join(repo, path)); bytes.Contains(data, []byte("slopcop")) {
			t.Fatalf("hook remains in %s: %s", path, data)
		}
	}
}

// TestRepositoryGateMovesToTheNewMatcher covers a gate installed when its
// matcher was Bash: install moves it to a group with the current matcher and
// keeps another hook that shared its old group.
func TestRepositoryGateMovesToTheNewMatcher(t *testing.T) {
	repo := t.TempDir()
	settings := filepath.Join(repo, ".claude/settings.local.json")
	if err := os.MkdirAll(filepath.Dir(settings), 0o755); err != nil {
		t.Fatal(err)
	}
	old := `{"hooks":{"PreToolUse":[{"matcher":"Bash","hooks":[{"type":"command","command":"slopcop gate --hook claude"},{"type":"command","command":"other-guard"}]}]}}`
	if err := os.WriteFile(settings, []byte(old), 0o600); err != nil {
		t.Fatal(err)
	}
	for i := 0; i < 2; i++ {
		if _, err := Repository(repo, true, nil); err != nil {
			t.Fatal(err)
		}
	}
	data := readConfig(t, settings)
	var parsed struct {
		Hooks struct {
			PreToolUse []struct {
				Matcher string `json:"matcher"`
				Hooks   []struct {
					Command string `json:"command"`
				} `json:"hooks"`
			} `json:"PreToolUse"`
		} `json:"hooks"`
	}
	if err := json.Unmarshal(data, &parsed); err != nil {
		t.Fatal(err)
	}
	groups := map[string][]string{}
	for _, group := range parsed.Hooks.PreToolUse {
		for _, handler := range group.Hooks {
			groups[group.Matcher] = append(groups[group.Matcher], handler.Command)
		}
	}
	if len(groups) != 2 || len(groups["Bash"]) != 1 || groups["Bash"][0] != "other-guard" ||
		len(groups[claudeGateMatcher]) != 1 || groups[claudeGateMatcher][0] != "slopcop gate --hook claude" {
		t.Fatalf("groups = %v\n%s", groups, data)
	}
}

func TestInstallAddsTheCopilotHookToItsSettings(t *testing.T) {
	home := isolateHome(t)
	copilot := filepath.Join(home, "custom-copilot")
	t.Setenv("COPILOT_HOME", copilot)
	settings := filepath.Join(copilot, "settings.json")
	writeConfig(t, settings, `{"model": "auto", "hooks": {"Stop": [{"hooks": [{"type": "command", "command": "mine"}]}]}}`)

	result, err := Install()
	if err != nil {
		t.Fatal(err)
	}
	if result.NeedsTrust || !slices.Contains(result.Installed, "copilot") || !slices.Contains(result.Gates, "copilot") {
		t.Fatalf("result = %+v", result)
	}
	data := readConfig(t, settings)
	for _, want := range []string{
		`"model": "auto"`, `"command": "mine"`,
		`"command": "slopcop hook copilot || true"`, `"timeout": 720`,
		`"command": "slopcop gate --hook copilot"`,
		`"matcher": "^(Bash|mcp__.+__(create_pull_request|push_files))$"`,
	} {
		if !bytes.Contains(data, []byte(want)) {
			t.Errorf("settings.json lacks %s:\n%s", want, data)
		}
	}
	if _, err := os.Stat(filepath.Join(home, ".copilot")); !os.IsNotExist(err) {
		t.Fatalf("install used ~/.copilot instead of COPILOT_HOME: %v", err)
	}
	if p := Find()["copilot"]; !p.Configured || !p.Stop || !p.Gate || p.NeedsTrust {
		t.Fatalf("Find = %+v", p)
	}

	if _, err := Remove(); err != nil {
		t.Fatal(err)
	}
	removed := readConfig(t, settings)
	if bytes.Contains(removed, []byte("slopcop")) || !bytes.Contains(removed, []byte(`"command": "mine"`)) || !bytes.Contains(removed, []byte(`"model": "auto"`)) {
		t.Fatalf("settings.json after removal:\n%s", removed)
	}
}

func TestInstallAddsTheCursorHooksBesideTheUsersOwn(t *testing.T) {
	home := isolateHome(t)
	path := filepath.Join(home, ".cursor", "hooks.json")
	writeConfig(t, path, `{"version": 1, "hooks": {"stop": [{"command": "./hooks/mine.sh", "loop_limit": 2}], "afterFileEdit": [{"command": "./hooks/format.sh"}]}}`)

	result, err := Install()
	if err != nil {
		t.Fatal(err)
	}
	if result.NeedsTrust || !slices.Contains(result.Installed, "cursor") || !slices.Contains(result.Gates, "cursor") {
		t.Fatalf("result = %+v", result)
	}
	want := `{
  "version": 1,
  "hooks": {
    "stop": [
      {
        "command": "./hooks/mine.sh",
        "loop_limit": 2
      },
      {
        "command": "slopcop hook cursor || true",
        "timeout": 720
      }
    ],
    "afterFileEdit": [
      {
        "command": "./hooks/format.sh"
      },
      {
        "command": "slopcop hook cursor || true",
        "timeout": 30
      }
    ],
    "beforeShellExecution": [
      {
        "command": "slopcop gate --hook cursor"
      }
    ]
  }
}
`
	if got := string(readConfig(t, path)); got != want {
		t.Fatalf("hooks.json =\n%s\nwant\n%s", got, want)
	}
	if again, err := Install(); err != nil || len(again.ChangedPaths) != 0 {
		t.Fatalf("second install = %+v, %v", again, err)
	}
	if p := Find()["cursor"]; !p.Configured || !p.Stop || !p.Gate || p.NeedsTrust {
		t.Fatalf("Find = %+v", p)
	}
	if !GateInstalled("") {
		t.Fatal("GateInstalled = false")
	}

	if _, err := Remove(); err != nil {
		t.Fatal(err)
	}
	removed := `{
  "version": 1,
  "hooks": {
    "stop": [
      {
        "command": "./hooks/mine.sh",
        "loop_limit": 2
      }
    ],
    "afterFileEdit": [
      {
        "command": "./hooks/format.sh"
      }
    ]
  }
}
`
	if got := string(readConfig(t, path)); got != removed {
		t.Fatalf("hooks.json after removal =\n%s\nwant\n%s", got, removed)
	}
}

func TestCursorHooksFileStartsAtVersionOne(t *testing.T) {
	home := isolateHome(t)
	if err := os.MkdirAll(filepath.Join(home, ".cursor"), 0o755); err != nil {
		t.Fatal(err)
	}
	if _, err := Install(); err != nil {
		t.Fatal(err)
	}
	path := filepath.Join(home, ".cursor", "hooks.json")
	var file struct {
		Version int                          `json:"version"`
		Hooks   map[string][]json.RawMessage `json:"hooks"`
	}
	if err := json.Unmarshal(readConfig(t, path), &file); err != nil {
		t.Fatal(err)
	}
	if file.Version != 1 || len(file.Hooks["stop"]) != 1 || len(file.Hooks["afterFileEdit"]) != 1 || len(file.Hooks["beforeShellExecution"]) != 1 {
		t.Fatalf("hooks.json = %+v", file)
	}
	if !bytes.HasPrefix(readConfig(t, path), []byte("{\n  \"version\": 1,")) {
		t.Fatalf("version is not first:\n%s", readConfig(t, path))
	}
}

func TestTheCursorStopHookNeedsItsEditRecorder(t *testing.T) {
	home := isolateHome(t)
	writeConfig(t, filepath.Join(home, ".cursor", "hooks.json"),
		`{"version":1,"hooks":{"stop":[{"command":"slopcop hook cursor || true","timeout":720}],"beforeShellExecution":[{"command":"slopcop gate --hook cursor"}]}}`)
	if p := Find()["cursor"]; !p.Configured || p.Stop || !p.Gate {
		t.Fatalf("Find = %+v, want the Stop hook missing without afterFileEdit", p)
	}
}

func TestLegacyRepositoryHooksNamesFilesItCannotRead(t *testing.T) {
	root := t.TempDir()
	claude := filepath.Join(root, ".claude", "settings.local.json")
	codex := filepath.Join(root, ".codex", "hooks.json")
	hook := `{"hooks":{"Stop":[{"hooks":[{"type":"command","command":"slopcop hook claude || true"}]}]}}`
	for name, test := range map[string]struct {
		content             string
		holding, unreadable []string
	}{
		"a hook":        {hook, []string{claude}, nil},
		"no hook":       {`{"hooks":{"Stop":[]}}`, nil, nil},
		"empty":         {"", nil, nil},
		"malformed":     {`{"hooks":`, nil, []string{claude}},
		"another shape": {`{"hooks":{"Stop":{}}}`, nil, []string{claude}},
	} {
		t.Run(name, func(t *testing.T) {
			writeConfig(t, claude, test.content)
			holding, unreadable := LegacyRepositoryHooks(root, nil)
			if !slices.Equal(holding, test.holding) || !slices.Equal(unreadable, test.unreadable) {
				t.Fatalf("holding %v, unreadable %v", holding, unreadable)
			}
			// A file is listed as unreadable exactly when the cleanup fails
			// on it, and is then named once.
			_, err := Repository(root, false, nil)
			if (err != nil) != (len(test.unreadable) > 0) {
				t.Fatalf("Repository = %v", err)
			}
			if err != nil && strings.Count(err.Error(), claude) != 1 {
				t.Fatalf("the error does not name the file once: %v", err)
			}
		})
	}

	writeConfig(t, claude, "{")
	skip := func(path string) bool { return path == claude }
	if holding, unreadable := LegacyRepositoryHooks(root, skip); len(holding)+len(unreadable) != 0 {
		t.Fatalf("a skipped file is listed: %v, %v", holding, unreadable)
	}
	// A directory in the file's place is there and cannot be read.
	if err := os.MkdirAll(codex, 0o755); err != nil {
		t.Fatal(err)
	}
	if _, unreadable := LegacyRepositoryHooks(root, skip); !slices.Equal(unreadable, []string{codex}) {
		t.Fatalf("unreadable = %v", unreadable)
	}
	// A file named .codex is not Codex's directory, so it holds no settings.
	if err := os.RemoveAll(filepath.Dir(codex)); err != nil {
		t.Fatal(err)
	}
	writeConfig(t, filepath.Dir(codex), "")
	if _, unreadable := LegacyRepositoryHooks(root, skip); len(unreadable) != 0 {
		t.Fatalf("unreadable = %v", unreadable)
	}
}

func TestRepositoryRemovesTheGateBesideAMalformedStopEvent(t *testing.T) {
	root := t.TempDir()
	claude := filepath.Join(root, ".claude", "settings.local.json")
	writeConfig(t, claude, `{"hooks":{"Stop":{},"PreToolUse":[{"matcher":"Bash","hooks":[{"type":"command","command":"slopcop gate --hook claude"}]}]}}`)
	result, err := Repository(root, false, nil)
	if err == nil || !strings.Contains(err.Error(), "hooks.Stop") || !slices.Equal(result.ChangedPaths, []string{claude}) {
		t.Fatalf("Repository = %+v, %v", result, err)
	}
	if bytes.Contains(readConfig(t, claude), []byte("slopcop gate")) {
		t.Fatal("the push gate is still registered")
	}
}
