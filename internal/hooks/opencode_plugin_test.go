package hooks

import (
	"encoding/json"
	"net/url"
	"os"
	"os/exec"
	"path/filepath"
	"reflect"
	"runtime"
	"sort"
	"strings"
	"testing"
)

// fakeSlopcop answers the plugin as slopcop would and logs each payload it
// was handed: the first Stop is held, the next gets a message for the user,
// and a gate blocks a payload that names a push.
const fakeSlopcop = `#!/bin/sh
log="$FAKE_LOG"
n=$(ls "$log" | wc -l | tr -d ' ')
cat > "$log/$n-$1.json"
case "$1" in
hook) if [ "$n" = 0 ] || grep -q ses_3 "$log/$n-$1.json"; then echo '{"decision":"block","reason":"Fix a.go"}'; else echo '{"systemMessage":"slopcop: 1 new finding(s) remain"}'; fi ;;
gate) if grep -q "git push" "$log/$n-$1.json"; then echo "slopcop: push blocked: no check" >&2; exit 2; fi ;;
esac
`

// pushCommand is the shell command the gated tool call runs.
const pushCommand = "git " + "push origin HEAD"

// drive runs the plugin as OpenCode would, with a client that records what
// the plugin sends it.
const drive = `
const { SlopCop } = await import(process.env.PLUGIN_URL)
const calls = []
let aborted = false
const client = {
  tui: { showToast: async (o) => { calls.push(["toast", o.body.message]) } },
  session: {
    messages: async () => ({ data: [
      { info: { id: "msg_1", role: "user", agent: "plan", model: { providerID: "openai", modelID: "gpt-6-luna", variant: "high" } } },
      { info: { id: "msg_2", role: "assistant", agent: "plan", modelID: "gpt-6-luna", ...(aborted ? { error: { name: "MessageAbortedError", data: { message: "" } } } : {}) } },
    ] }),
    promptAsync: async (o) => {
      if (o.path.id === "ses_3") return { error: { name: "BadRequest" } }
      const { parts, ...turn } = o.body
      calls.push(["prompt", o.path.id, parts[0].text, JSON.stringify(turn)])
    },
  },
}
const directory = process.env.SESSION_DIR
const hooks = await SlopCop({ client, directory })
const shell = { env: {} }
await hooks["shell.env"]({ cwd: directory, sessionID: "ses_1" }, shell)
const idle = { event: { type: "session.idle", properties: { sessionID: "ses_1" } } }
await hooks.event(idle)
await hooks.event(idle)
await hooks.event({ event: { type: "session.status", properties: { sessionID: "ses_1" } } })
// A turn the user cancelled also goes idle; it runs no hook.
aborted = true
await hooks.event(idle)
aborted = false
const before = async (tool, args) => {
  try {
    await hooks["tool.execute.before"]({ tool, sessionID: "ses_1", callID: "call_1" }, { args })
    return ""
  } catch (error) {
    return error.message
  }
}
const gate = {
  push: await before("bash", { command: process.env.PUSH_COMMAND, workdir: "sub" }),
  list: await before("bash", { command: "ls" }),
  read: await before("read", { filePath: "a.go" }),
  pr: await before("github_create_pull_request", { title: "x" }),
}
// A stop while the session's check still runs is checked after it.
const other = { event: { type: "session.idle", properties: { sessionID: "ses_2" } } }
await Promise.all([hooks.event(other), hooks.event(other)])
// A hold OpenCode refuses to send goes to the user.
await hooks.event({ event: { type: "session.idle", properties: { sessionID: "ses_3" } } })
console.log(JSON.stringify({ calls, env: shell.env, gate }))
`

func TestTheOpenCodePluginHandsEventsToSlopcop(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("the fake slopcop is a shell script")
	}
	node, err := exec.LookPath("node")
	if err != nil {
		t.Skip("node is not installed")
	}
	bin, log, dir := t.TempDir(), t.TempDir(), t.TempDir()
	if err := os.WriteFile(filepath.Join(bin, "slopcop"), []byte(fakeSlopcop), 0o755); err != nil {
		t.Fatal(err)
	}
	plugin := filepath.Join(t.TempDir(), "slopcop.js")
	if err := os.WriteFile(plugin, openCodePlugin, 0o644); err != nil {
		t.Fatal(err)
	}
	cmd := exec.Command(node, "--input-type=module", "-e", drive)
	cmd.Env = append(os.Environ(),
		"PATH="+bin+string(os.PathListSeparator)+os.Getenv("PATH"),
		"FAKE_LOG="+log,
		"SESSION_DIR="+dir,
		"PUSH_COMMAND="+pushCommand,
		"PLUGIN_URL="+(&url.URL{Scheme: "file", Path: filepath.ToSlash(plugin)}).String(),
	)
	out, err := cmd.Output()
	if err != nil {
		t.Fatalf("node: %v\n%s", err, out)
	}
	var got struct {
		Calls [][]string        `json:"calls"`
		Env   map[string]string `json:"env"`
		Gate  map[string]string `json:"gate"`
	}
	if err := json.Unmarshal(out, &got); err != nil {
		t.Fatalf("decode %s: %v", out, err)
	}
	// A hold goes to the agent as a prompt in its session; a message for the
	// user as a toast.
	// The prompt keeps the agent, model and variant of the session's last
	// turn.
	turn := `{"agent":"plan","model":{"providerID":"openai","modelID":"gpt-6-luna"},"variant":"high"}`
	remain := []string{"toast", "slopcop: 1 new finding(s) remain"}
	wantCalls := [][]string{{"prompt", "ses_1", "Fix a.go", turn}, remain, remain, remain, {"toast", "Fix a.go"}}
	if !reflect.DeepEqual(got.Calls, wantCalls) {
		t.Errorf("calls = %q, want %q", got.Calls, wantCalls)
	}
	if got.Env["OPENCODE_SESSION_ID"] != "ses_1" {
		t.Errorf("shell env = %v", got.Env)
	}
	if !strings.Contains(got.Gate["push"], "push blocked") || got.Gate["list"] != "" || got.Gate["read"] != "" || got.Gate["pr"] != "" {
		t.Errorf("gate = %q", got.Gate)
	}

	// What slopcop was handed: two Stops, the second after the hold, none for
	// the cancelled turn, a gate payload for each gated tool but none for
	// read, and both of the other session's Stops, one after the other.
	entries, err := os.ReadDir(log)
	if err != nil {
		t.Fatal(err)
	}
	var names []string
	for _, entry := range entries {
		names = append(names, entry.Name())
	}
	sort.Strings(names)
	wantNames := []string{"0-hook.json", "1-hook.json", "2-gate.json", "3-gate.json", "4-gate.json", "5-hook.json", "6-hook.json", "7-hook.json"}
	if !reflect.DeepEqual(names, wantNames) {
		t.Fatalf("slopcop ran as %v, want %v", names, wantNames)
	}
	payload := func(name string) map[string]any {
		data, err := os.ReadFile(filepath.Join(log, name))
		if err != nil {
			t.Fatal(err)
		}
		var decoded map[string]any
		if err := json.Unmarshal(data, &decoded); err != nil {
			t.Fatalf("%s: %v", name, err)
		}
		return decoded
	}
	for name, active := range map[string]bool{"0-hook.json": false, "1-hook.json": true} {
		want := map[string]any{"hook_event_name": "Stop", "session_id": "ses_1", "cwd": dir, "stop_hook_active": active}
		if got := payload(name); !reflect.DeepEqual(got, want) {
			t.Errorf("%s = %v, want %v", name, got, want)
		}
	}
	for _, name := range []string{"5-hook.json", "6-hook.json"} {
		if got := payload(name); got["session_id"] != "ses_2" || got["stop_hook_active"] != false {
			t.Errorf("%s = %v", name, got)
		}
	}
	want := map[string]any{"cwd": dir, "tool_name": "bash", "tool_input": map[string]any{"command": pushCommand, "workdir": "sub"}}
	if got := payload("2-gate.json"); !reflect.DeepEqual(got, want) {
		t.Errorf("gate payload = %v, want %v", got, want)
	}
	if got := payload("4-gate.json"); got["tool_name"] != "github_create_pull_request" {
		t.Errorf("MCP gate payload = %v", got)
	}
}
