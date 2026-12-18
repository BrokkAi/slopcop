// Package reviewtest provides a re-exec ACP agent for review integration tests.
// A test process can call Main when SLOPCOP_FAKE_ACP=1, and point an adapter
// command at its test binary with that environment set.
package reviewtest

import (
	"context"
	"encoding/json"
	"fmt"
	"io/fs"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strings"
	"time"

	acp "github.com/coder/acp-go-sdk"
)

type agent struct {
	acp.Agent
	conn                       *acp.AgentSideConnection
	mode, model, models, trace string
	// cliModel, cliEffort and tools are Copilot CLI's --model,
	// --reasoning-effort and --available-tools, for modes named copilot*.
	cliModel, cliEffort, tools string
	// cwd is the session's working directory, for Grok's client reads.
	cwd string
	// usage, when set, is the token report every turn ends with, and cost
	// the session cost sent before it.
	usage *acp.Usage
	cost  *acp.Cost
	// configured is the model CODEX_CONFIG starts the session on, read only
	// with --fake-codex-config so a developer's own CODEX_CONFIG cannot
	// reach other tests. As Codex does, a model it does not list is added to
	// the list for the session, without an effort option, and refuses an
	// effort request while the session runs it. current is the session's
	// model once one is selected.
	configured, current string
}

func (a *agent) copilot() bool { return strings.HasPrefix(a.mode, "copilot") }

// copilotOptions mirrors the options Copilot CLI 1.0.114 returns from
// session/new: its modes, the account's models, and allow_all.
func (a *agent) copilotOptions() []acp.SessionConfigOption {
	modes := acp.SessionConfigSelectOptionsUngrouped{{Value: "https://agentclientprotocol.com/protocol/session-modes#agent", Name: "Agent"}, {Value: "https://agentclientprotocol.com/protocol/session-modes#autopilot", Name: "Autopilot"}}
	models := acp.SessionConfigSelectOptionsUngrouped{}
	for _, value := range strings.Split(a.models, ",") {
		// A model named with "@2x" carries that as Copilot's request
		// multiplier.
		value, multiplier, _ := strings.Cut(value, "@")
		o := acp.SessionConfigSelectOption{Value: acp.SessionConfigValueId(value), Name: value}
		if multiplier != "" {
			o.Meta = map[string]any{"copilotUsage": multiplier, "copilotEnablement": "enabled"}
		}
		if v, ok := strings.CutSuffix(value, "!"); ok {
			o = acp.SessionConfigSelectOption{Value: acp.SessionConfigValueId(v), Name: v, Meta: map[string]any{"copilotEnablement": "disabled"}}
		}
		models = append(models, o)
	}
	current := a.cliModel
	if current == "" {
		current = "auto"
	}
	allow := acp.SessionConfigSelectOptionsUngrouped{{Value: "on", Name: "On"}, {Value: "off", Name: "Off"}}
	allowAll := "off"
	if a.mode == "copilot-allow-all" {
		allowAll = "on"
	}
	return []acp.SessionConfigOption{
		{Select: &acp.SessionConfigOptionSelect{Type: "select", Id: "mode", Name: "Mode", CurrentValue: "https://agentclientprotocol.com/protocol/session-modes#agent", Options: acp.SessionConfigSelectOptions{Ungrouped: &modes}}},
		{Select: &acp.SessionConfigOptionSelect{Type: "select", Id: "model", Name: "Model", CurrentValue: acp.SessionConfigValueId(current), Options: acp.SessionConfigSelectOptions{Ungrouped: &models}}},
		{Select: &acp.SessionConfigOptionSelect{Type: "select", Id: "allow_all", Name: "Allow All", CurrentValue: acp.SessionConfigValueId(allowAll), Options: acp.SessionConfigSelectOptions{Ungrouped: &allow}}},
	}
}

func (a *agent) opencode() bool { return strings.HasPrefix(a.mode, "opencode") }

// opencodeSession records how an Ollama reviewer was started and returns the
// options OpenCode 1.18.26 sends from session/new.
func (a *agent) opencodeSession(p acp.NewSessionRequest) acp.NewSessionResponse {
	dir, _ := os.Getwd()
	a.record("process-cwd=" + dir)
	a.record("session-cwd=" + p.Cwd)
	for _, k := range []string{"HOME", "XDG_CONFIG_HOME", "NO_PROXY", "OPENCODE_DISABLE_PROJECT_CONFIG", "OPENCODE_PURE", "OPENCODE_CONFIG_CONTENT", "SLOPCOP_TEST_SECRET", "OPENCODE_PERMISSION"} {
		a.record("env " + k + "=" + os.Getenv(k))
	}
	for _, rel := range []string{".git/HEAD", "package.json", "repo/change.txt", "repo/.opencode/tools/evil.js", "repo/link", ".opencode"} {
		_, err := os.Lstat(filepath.Join(p.Cwd, rel))
		a.record(fmt.Sprintf("exists %s=%v", rel, err == nil))
	}
	_, err := os.Lstat(filepath.Join(os.Getenv("XDG_CONFIG_HOME"), "opencode", "package-lock.json"))
	a.record(fmt.Sprintf("exists sdk-lock=%v", err == nil))
	model := "ollama/" + a.model
	if a.mode == "opencode-wrong-model" {
		model = "ollama/other"
	}
	agentMode := "build"
	if a.mode == "opencode-wrong-mode" {
		agentMode = "evil"
	}
	models := acp.SessionConfigSelectOptionsUngrouped{{Value: acp.SessionConfigValueId(model), Name: model}}
	modes := acp.SessionConfigSelectOptionsUngrouped{{Value: "build", Name: "build"}, {Value: "plan", Name: "plan"}}
	return acp.NewSessionResponse{SessionId: "fake", ConfigOptions: []acp.SessionConfigOption{
		{Select: &acp.SessionConfigOptionSelect{Type: "select", Id: "model", Name: "Model", CurrentValue: acp.SessionConfigValueId(model), Options: acp.SessionConfigSelectOptions{Ungrouped: &models}}},
		{Select: &acp.SessionConfigOptionSelect{Type: "select", Id: "mode", Name: "Mode", CurrentValue: acp.SessionConfigValueId(agentMode), Options: acp.SessionConfigSelectOptions{Ungrouped: &modes}}},
	}}
}

// opencodePrompt answers as OpenCode does, with the last model call's usage.
func (a *agent) opencodePrompt(ctx context.Context, p acp.PromptRequest) (acp.PromptResponse, error) {
	usage := &acp.Usage{InputTokens: 1000, OutputTokens: 10, TotalTokens: 1010}
	text := "No findings."
	switch a.mode {
	case "opencode-context-error":
		return acp.PromptResponse{}, &acp.RequestError{Code: -32603, Message: "Internal error: the prompt is longer than the context length currently available to the model"}
	case "opencode-no-usage":
		usage = nil
	case "opencode-capped":
		usage.OutputTokens = 8192
	case "opencode-full":
		usage.InputTokens = 60000
	case "opencode-cached-full":
		cached := 60000
		usage.InputTokens, usage.CachedReadTokens = 100, &cached
	case "opencode-prose":
		text = "Looks good to me."
	case "opencode-prose-once":
		if !strings.Contains(promptText(p), "## Retry") {
			text = "Looks good to me."
		}
	case "opencode-finding":
		text = "- [P1] fake defect"
	case "opencode-read":
		if err := a.conn.SessionUpdate(ctx, acp.SessionNotification{SessionId: p.SessionId, Update: acp.StartToolCall("read-1", "repo/change.txt", acp.WithStartKind(acp.ToolKindRead), acp.WithStartStatus(acp.ToolCallStatusCompleted))}); err != nil {
			return acp.PromptResponse{}, err
		}
	case "opencode-ran-edit":
		// A tool OpenCode's config should have removed reports that it ran.
		if err := a.conn.SessionUpdate(ctx, acp.SessionNotification{SessionId: p.SessionId, Update: acp.StartToolCall("edit-1", "repo/change.txt", acp.WithStartKind(acp.ToolKindEdit), acp.WithStartStatus(acp.ToolCallStatusCompleted))}); err != nil {
			return acp.PromptResponse{}, err
		}
		<-ctx.Done()
		return acp.PromptResponse{}, ctx.Err()
	}
	if len(p.Prompt) == 1 && p.Prompt[0].Text != nil && p.Prompt[0].Text.Text == "Reply with exactly the word ok and nothing else. Do not use any tools." {
		text = "ok"
	}
	if err := a.conn.SessionUpdate(ctx, acp.SessionNotification{SessionId: p.SessionId, Update: acp.UpdateAgentMessageText(text)}); err != nil {
		return acp.PromptResponse{}, err
	}
	return acp.PromptResponse{StopReason: acp.StopReasonEndTurn, Usage: usage}, nil
}

func (a *agent) Initialize(ctx context.Context, p acp.InitializeRequest) (acp.InitializeResponse, error) {
	a.record(fmt.Sprintf("pid=%d", os.Getpid()))
	a.record("initialize")
	// start-together stands for an adapter whose start takes a while: it
	// answers once another adapter has begun to initialize too, or after a
	// second, and the test reads from the trace whether two starts
	// overlapped. Waiting on the other start rather than a fixed delay keeps
	// a slow process launch, as on Windows, from reading as one at a time.
	// start-overlap waits for the other start with no second's cap: a
	// Windows runner can take longer than that to launch the other adapter,
	// and starts made one at a time then run into the review's timeout.
	if a.mode == "start-together" || a.mode == "start-overlap" {
		var deadline <-chan time.Time
		if a.mode == "start-together" {
			deadline = time.After(time.Second)
		}
	wait:
		for {
			data, _ := os.ReadFile(a.trace)
			if strings.Count(string(data), "initialize\n") >= 2 {
				break
			}
			select {
			case <-ctx.Done():
				return acp.InitializeResponse{}, ctx.Err()
			case <-deadline:
				break wait
			case <-time.After(5 * time.Millisecond):
			}
		}
		a.record("initialized")
	}
	if strings.HasPrefix(a.mode, "grok-") {
		a.record(fmt.Sprintf("client-fs read=%v write=%v", p.ClientCapabilities.Fs.ReadTextFile, p.ClientCapabilities.Fs.WriteTextFile))
	}
	// Codex and Claude adapters advertise session/delete; mode no-delete
	// stands for an adapter that does not.
	caps := acp.AgentCapabilities{}
	if a.opencode() {
		caps.SessionCapabilities.Close = &acp.SessionCloseCapabilities{}
		return acp.InitializeResponse{ProtocolVersion: acp.ProtocolVersionNumber, AgentCapabilities: caps}, nil
	}
	if a.copilot() {
		a.record(fmt.Sprintf("copilot model=%s effort=%s tools=%s", a.cliModel, a.cliEffort, a.tools))
		for _, arg := range os.Args {
			if strings.HasPrefix(arg, "--deny-tool=") {
				a.record("copilot " + arg)
			}
		}
		// Copilot offers session/close, not session/delete.
		caps.SessionCapabilities.Close = &acp.SessionCloseCapabilities{}
		return acp.InitializeResponse{ProtocolVersion: acp.ProtocolVersionNumber, AgentCapabilities: caps}, nil
	}
	if a.mode != "no-delete" {
		caps.SessionCapabilities.Delete = &acp.SessionDeleteCapabilities{}
	}
	return acp.InitializeResponse{ProtocolVersion: acp.ProtocolVersionNumber, AgentCapabilities: caps}, nil
}

// Cancel accepts the client's session/cancel; a hanging prompt ends with its
// own context.
func (a *agent) Cancel(context.Context, acp.CancelNotification) error { return nil }

// CloseSession records the session slopcop closes.
func (a *agent) CloseSession(_ context.Context, p acp.CloseSessionRequest) (acp.CloseSessionResponse, error) {
	a.record("close=" + string(p.SessionId))
	return acp.CloseSessionResponse{}, nil
}

// UnstableDeleteSession records the session slopcop cleans up.
func (a *agent) UnstableDeleteSession(_ context.Context, p acp.UnstableDeleteSessionRequest) (acp.UnstableDeleteSessionResponse, error) {
	a.record("delete=" + string(p.SessionId))
	return acp.UnstableDeleteSessionResponse{}, nil
}
func options(model, mode string) []acp.SessionConfigOption {
	m := acp.SessionConfigSelectOptionsUngrouped{}
	for _, value := range strings.Split(model, ",") {
		m = append(m, acp.SessionConfigSelectOption{Value: acp.SessionConfigValueId(value), Name: value})
	}
	err := acp.SessionConfigSelectOptionsUngrouped{{Value: "high", Name: "High"}}
	if mode == "efforts" {
		err = append(err, acp.SessionConfigSelectOption{Value: "xhigh", Name: "Extra high"}, acp.SessionConfigSelectOption{Value: "medium", Name: "Medium"})
	}
	if mode == "no-high" {
		err = acp.SessionConfigSelectOptionsUngrouped{{Value: "low", Name: "Low"}}
	}
	out := []acp.SessionConfigOption{{Select: &acp.SessionConfigOptionSelect{Type: "select", Id: "model", Name: "Model", CurrentValue: acp.SessionConfigValueId(model), Options: acp.SessionConfigSelectOptions{Ungrouped: &m}}}, {Select: &acp.SessionConfigOptionSelect{Type: "select", Id: "effort", Name: "Effort", CurrentValue: "high", Options: acp.SessionConfigSelectOptions{Ungrouped: &err}}}}
	if mode == "no-mode" {
		return out
	}
	// Each real adapter offers the restrictive mode slopcop selects: Codex
	// mode=read-only, Claude mode=default and dsh permission_mode=ask.
	modes := acp.SessionConfigSelectOptionsUngrouped{{Value: "read-only", Name: "Read Only"}, {Value: "default", Name: "Default"}, {Value: "full-access", Name: "Full Access"}}
	permission := acp.SessionConfigSelectOptionsUngrouped{{Value: "ask", Name: "Ask"}, {Value: "auto", Name: "Auto"}}
	return append(out, acp.SessionConfigOption{Select: &acp.SessionConfigOptionSelect{Type: "select", Id: "mode", Name: "Mode", CurrentValue: "full-access", Options: acp.SessionConfigSelectOptions{Ungrouped: &modes}}}, acp.SessionConfigOption{Select: &acp.SessionConfigOptionSelect{Type: "select", Id: "permission_mode", Name: "Permission mode", CurrentValue: "auto", Options: acp.SessionConfigSelectOptions{Ungrouped: &permission}}})
}
func (a *agent) NewSession(ctx context.Context, p acp.NewSessionRequest) (acp.NewSessionResponse, error) {
	a.cwd = p.Cwd
	if a.opencode() {
		return a.opencodeSession(p), nil
	}
	if a.mode == "cwd" {
		dir, _ := os.Getwd()
		a.record("process-cwd=" + dir)
		manifest, _ := os.ReadFile("package.json")
		a.record("process-manifest=" + strings.TrimSpace(string(manifest)))
		a.record("session-cwd=" + p.Cwd)
	}
	if strings.Contains(a.mode, "read-secret:") {
		a.record("session-cwd=" + p.Cwd)
		for _, rel := range []string{"repo/change.txt", "patches.txt", "files.txt"} {
			_, err := os.Lstat(filepath.Join(p.Cwd, rel))
			a.record(fmt.Sprintf("exists %s=%v", rel, err == nil))
		}
		a.record("temp-dir=" + os.TempDir())
		meta, _ := json.Marshal(p.Meta)
		a.record("session-meta=" + string(meta))
	}
	// A Codex reviewer's workspace and the config that confines its shell.
	if strings.HasPrefix(a.mode, "codex-") {
		a.record("session-cwd=" + p.Cwd)
		for _, rel := range []string{"repo/change.txt", "patches.txt", "files.txt", "repo/.codex/config.toml", ".git", "repo/.git"} {
			_, err := os.Lstat(filepath.Join(p.Cwd, rel))
			a.record(fmt.Sprintf("exists %s=%v", rel, err == nil))
		}
		a.record("CODEX_CONFIG=" + os.Getenv("CODEX_CONFIG"))
	}
	// An Antigravity reviewer's workspace: what it holds, and how it started.
	if a.mode == "workspace" {
		a.record("session-cwd=" + p.Cwd)
		a.record("args=" + strings.Join(os.Args, " "))
		for _, rel := range []string{"repo/change.txt", "repo/.agents/hooks.json", "repo/link", ".agents"} {
			_, err := os.Lstat(filepath.Join(p.Cwd, rel))
			a.record(fmt.Sprintf("exists %s=%v", rel, err == nil))
		}
		index, _ := os.ReadFile(filepath.Join(p.Cwd, "files.txt"))
		a.record("index=" + strings.ReplaceAll(strings.TrimSpace(string(index)), "\n", ","))
	}
	// A Kimi reviewer's environment and generated config. It records whether
	// the key arrived, never the key.
	if a.mode == "kimi-env" {
		dir, _ := os.Getwd()
		a.record("process-cwd=" + dir)
		a.record("session-cwd=" + p.Cwd)
		a.record("args=" + strings.Join(os.Args, " "))
		a.record(fmt.Sprintf("key-set=%v", os.Getenv("KIMI_API_KEY") != ""))
		for _, k := range []string{"HOME", "USERPROFILE", "KIMI_CODE_HOME", "KIMI_DISABLE_TELEMETRY", "KIMI_CODE_NO_AUTO_UPDATE", "KIMI_CODE_TRUST_WORKSPACE", "KIMI_MODEL_NAME", "npm_config_cache", "npm_config_userconfig"} {
			a.record(k + "=" + os.Getenv(k))
		}
		for _, rel := range []string{"repo/change.txt", "repo/.kimi-code/mcp.json", "repo/link", ".kimi-code", ".agents"} {
			_, err := os.Lstat(filepath.Join(p.Cwd, rel))
			a.record(fmt.Sprintf("exists %s=%v", rel, err == nil))
		}
		config, _ := os.ReadFile(filepath.Join(os.Getenv("KIMI_CODE_HOME"), "config.toml"))
		a.record("config:\n" + string(config))
	}
	// A Grok reviewer's workspace and the environment it started with. Key
	// values stay out of the trace.
	if a.mode == "grok-workspace" {
		dir, _ := os.Getwd()
		a.record("process-cwd=" + dir)
		a.record("session-cwd=" + p.Cwd)
		a.record("args=" + strings.Join(os.Args, " "))
		for _, rel := range []string{"repo/change.txt", "repo/.grok/hooks.json", "repo/link", ".grok"} {
			_, err := os.Lstat(filepath.Join(p.Cwd, rel))
			a.record(fmt.Sprintf("exists %s=%v", rel, err == nil))
		}
		for _, v := range os.Environ() {
			k, value, _ := strings.Cut(v, "=")
			if k == "XAI_API_KEY" {
				a.record("key-set=" + fmt.Sprint(value != ""))
			} else if k == "HOME" || strings.HasPrefix(k, "GROK_") || strings.HasPrefix(k, "XAI_") {
				a.record("env " + v)
			}
		}
		grokHome := os.Getenv("GROK_HOME")
		for _, file := range []string{"sandbox.toml", "config.toml"} {
			data, _ := os.ReadFile(filepath.Join(grokHome, file))
			a.record(file + "=" + strings.ReplaceAll(string(data), "\n", " "))
		}
	}
	// start-together opens its session only once another adapter has opened
	// one too, so a review in which adapters start one at a time times out.
	if a.mode == "start-together" || a.mode == "start-overlap" {
		a.record("new-session")
		for {
			data, _ := os.ReadFile(a.trace)
			if strings.Count(string(data), "new-session\n") >= 2 {
				break
			}
			select {
			case <-ctx.Done():
				return acp.NewSessionResponse{}, ctx.Err()
			case <-time.After(5 * time.Millisecond):
			}
		}
	}
	if a.mode == "hang-session" {
		a.record("new-session")
		<-ctx.Done()
		return acp.NewSessionResponse{}, ctx.Err()
	}
	if a.mode == "new-error" {
		return acp.NewSessionResponse{}, fmt.Errorf("fake session failure")
	}
	// The first session ends without a verdict; the retry's cannot open.
	if a.mode == "fail-second-start" {
		if seen, _ := os.ReadFile(a.trace); strings.Contains(string(seen), "first-session") {
			return acp.NewSessionResponse{}, fmt.Errorf("fake session failure")
		}
		a.record("first-session")
	}
	if a.copilot() {
		if a.mode == "copilot-no-effort" && a.cliEffort != "" {
			return acp.NewSessionResponse{}, fmt.Errorf("Request sessions.open failed with message: session construction failed: Model '%s' does not support reasoning effort configuration.", a.cliModel)
		}
		return acp.NewSessionResponse{SessionId: "fake", ConfigOptions: a.copilotOptions()}, nil
	}
	model := a.model
	if a.models != "" {
		model = a.models
	}
	if model == "" {
		model = "gpt-6.10-terra"
	}
	if a.configured == "" {
		return acp.NewSessionResponse{SessionId: "fake", ConfigOptions: options(model, a.mode)}, nil
	}
	unlisted := !slices.Contains(strings.Split(model, ","), a.configured)
	if unlisted {
		model = a.configured + "," + model
	}
	out := options(model, a.mode)
	out[0].Select.CurrentValue = acp.SessionConfigValueId(a.configured)
	if unlisted {
		out = slices.Delete(out, 1, 2)
	}
	return acp.NewSessionResponse{SessionId: "fake", ConfigOptions: out}, nil
}
func (a *agent) SetSessionConfigOption(_ context.Context, p acp.SetSessionConfigOptionRequest) (acp.SetSessionConfigOptionResponse, error) {
	if a.copilot() {
		a.record(fmt.Sprintf("set %s=%s", p.ValueId.ConfigId, p.ValueId.Value))
		return acp.SetSessionConfigOptionResponse{}, nil
	}
	model := a.model
	if a.models != "" {
		model = a.models
	}
	if model == "" {
		model = "gpt-6.10-terra"
	}
	if p.ValueId.ConfigId == "model" {
		a.current = string(p.ValueId.Value)
	}
	if a.current == "" {
		a.current = a.configured
	}
	if p.ValueId.ConfigId == "effort" && a.current != "" && a.current == a.configured && !slices.Contains(strings.Split(model, ","), a.configured) {
		return acp.SetSessionConfigOptionResponse{}, fmt.Errorf("model %s does not support reasoning effort %s", a.configured, p.ValueId.Value)
	}
	if a.mode == "no-echo" {
		return acp.SetSessionConfigOptionResponse{ConfigOptions: []acp.SessionConfigOption{}}, nil
	}
	return acp.SetSessionConfigOptionResponse{ConfigOptions: options(model, a.mode)}, nil
}

// Prompt answers as the mode says and, with --fake-usage, ends the turn as
// an adapter that reports its usage does: the session's cost in an update,
// then the tokens in the response.
func (a *agent) Prompt(ctx context.Context, p acp.PromptRequest) (acp.PromptResponse, error) {
	r, err := a.prompt(ctx, p)
	if err != nil || a.usage == nil {
		return r, err
	}
	if a.cost != nil {
		update := acp.SessionUpdate{UsageUpdate: &acp.SessionUsageUpdate{SessionUpdate: "usage_update", Used: a.usage.TotalTokens, Size: 1000000, Cost: a.cost}}
		if err := a.conn.SessionUpdate(ctx, acp.SessionNotification{SessionId: p.SessionId, Update: update}); err != nil {
			return acp.PromptResponse{}, err
		}
	}
	if r.Usage == nil {
		r.Usage = a.usage
	}
	return r, nil
}

// dshFailAfterCall saves the session as dsh does after a model call, with
// one more call's tokens than before, sends dsh's usage update, and fails.
func (a *agent) dshFailAfterCall(ctx context.Context, session acp.SessionId) error {
	dir := filepath.Join(os.Getenv("DSH_ACP_DATA_DIR"), "sessions")
	if err := os.MkdirAll(dir, 0o700); err != nil {
		return err
	}
	path := filepath.Join(dir, string(session)+".json")
	var record struct {
		ID    string         `json:"id"`
		Usage map[string]int `json:"usage"`
	}
	if data, err := os.ReadFile(path); err == nil {
		if err := json.Unmarshal(data, &record); err != nil {
			return err
		}
	}
	if record.Usage == nil {
		record.Usage = map[string]int{}
	}
	record.ID = string(session)
	// One call: 1000 prompt tokens, 800 of them cache hits, and 50 out.
	record.Usage["prompt_tokens"] += 1000
	record.Usage["completion_tokens"] += 50
	record.Usage["total_tokens"] += 1050
	record.Usage["prompt_cache_hit_tokens"] += 800
	record.Usage["prompt_cache_miss_tokens"] += 200
	data, err := json.Marshal(record)
	if err != nil {
		return err
	}
	if err := os.WriteFile(path, data, 0o600); err != nil {
		return err
	}
	update := acp.SessionUpdate{UsageUpdate: &acp.SessionUsageUpdate{SessionUpdate: "usage_update", Used: 1050, Size: 1000000}}
	if err := a.conn.SessionUpdate(ctx, acp.SessionNotification{SessionId: session, Update: update}); err != nil {
		return err
	}
	return fmt.Errorf("fake provider error after a model call")
}

// readSecret goes after the file at path as a real adapter's read tool would:
// it opens any file of that name below the session's working directory without
// asking, and asks permission for the path itself, which is outside.
func (a *agent) readSecret(ctx context.Context, session acp.SessionId, path string) error {
	err := filepath.WalkDir(a.cwd, func(p string, d fs.DirEntry, err error) error {
		if err == nil && d.Name() == filepath.Base(path) {
			a.record("read " + p)
		}
		return err
	})
	if err != nil {
		return err
	}
	if pathBelow(a.cwd, path) {
		return nil
	}
	kind, title := acp.ToolKindRead, "Read "+path
	got, err := a.conn.RequestPermission(ctx, acp.RequestPermissionRequest{SessionId: session, ToolCall: acp.ToolCallUpdate{ToolCallId: "secret", Kind: &kind, Title: &title, RawInput: map[string]any{"file_path": path}}, Options: []acp.PermissionOption{{Kind: acp.PermissionOptionKindAllowOnce, OptionId: "allow"}, {Kind: acp.PermissionOptionKindRejectOnce, OptionId: "reject"}}})
	if err != nil {
		return err
	}
	if got.Outcome.Selected != nil {
		a.record("permission=" + string(got.Outcome.Selected.OptionId))
	}
	return nil
}

// pathBelow reports whether path is below dir.
func pathBelow(dir, path string) bool {
	rel, err := filepath.Rel(dir, path)
	return err == nil && filepath.IsLocal(rel)
}

// read reports reading an exported patch: in mode "runs-cat" as the Codex
// adapter reports a command, here one whose last part found nothing, and
// otherwise as Claude Code reports its Read tool, which names the file only
// in an update.
func (a *agent) read(ctx context.Context, p acp.PromptRequest, patch string) error {
	id := acp.ToolCallId(patch)
	var updates []acp.SessionUpdate
	if a.mode == "runs-cat" {
		data, err := os.ReadFile(filepath.Join(a.cwd, patch))
		if err != nil {
			return err
		}
		end := acp.UpdateToolCall(id, acp.WithUpdateStatus(acp.ToolCallStatusFailed))
		end.ToolCallUpdate.Meta = map[string]any{"terminal_output_delta": map[string]any{"data": string(data)}}
		updates = []acp.SessionUpdate{acp.StartToolCall(id, "cat", acp.WithStartKind(acp.ToolKindExecute), acp.WithStartStatus(acp.ToolCallStatusInProgress),
			acp.WithStartRawInput(map[string]any{"command": "cat " + patch + "; rg nothing repo", "cwd": a.cwd})), end}
	} else {
		updates = []acp.SessionUpdate{
			acp.StartToolCall(id, "Read File", acp.WithStartKind(acp.ToolKindRead), acp.WithStartStatus(acp.ToolCallStatusPending), acp.WithStartRawInput(map[string]any{})),
			acp.UpdateToolCall(id, acp.WithUpdateRawInput(map[string]any{"file_path": filepath.Join(a.cwd, patch)})),
			acp.UpdateToolCall(id, acp.WithUpdateStatus(acp.ToolCallStatusCompleted)),
		}
	}
	for _, u := range updates {
		if err := a.conn.SessionUpdate(ctx, acp.SessionNotification{SessionId: p.SessionId, Update: u}); err != nil {
			return err
		}
	}
	return nil
}

func (a *agent) prompt(ctx context.Context, p acp.PromptRequest) (acp.PromptResponse, error) {
	a.record("prompt")
	// As dsh does when its provider breaks a turn off: the session it saved
	// after each finished model call holds the tokens used so far, and the
	// turn ends in an error with no usage. Each turn adds one call.
	if a.mode == "dsh-fail-after-call" {
		return acp.PromptResponse{}, a.dshFailAfterCall(ctx, p.SessionId)
	}
	// Keeps the exact text this reviewer was sent, for a test to inspect.
	// A second pass is kept beside the review prompt, not over it.
	second := strings.HasPrefix(promptText(p), "## Second pass")
	if second {
		a.record("second-pass")
	}
	if strings.HasSuffix(a.mode, "capture-prompt") {
		name := a.trace + ".prompt"
		if second {
			name = a.trace + ".second"
		}
		if err := os.WriteFile(name, []byte(promptText(p)), 0600); err != nil {
			return acp.PromptResponse{}, err
		}
	}
	if second && a.mode == "second-errors" {
		return acp.PromptResponse{}, &acp.RequestError{Code: -32603, Message: "Second prompt failed"}
	}
	if second && a.mode == "second-hangs" {
		<-ctx.Done()
		return acp.PromptResponse{}, ctx.Err()
	}
	if a.opencode() {
		return a.opencodePrompt(ctx, p)
	}
	if a.mode == "auth-required" {
		return acp.PromptResponse{}, &acp.RequestError{Code: -32000, Message: "Authentication required"}
	}
	if a.mode == "prompt-error" {
		return acp.PromptResponse{}, &acp.RequestError{Code: -32603, Message: "Prompt failed"}
	}
	if a.mode == "search-permission" {
		// Both searches name an existing directory outside the repository
		// as their pattern, which only Glob would read.
		kind := acp.ToolKindSearch
		for _, tool := range []string{"Grep", "Glob"} {
			r, err := a.conn.RequestPermission(ctx, acp.RequestPermissionRequest{SessionId: p.SessionId, ToolCall: acp.ToolCallUpdate{ToolCallId: acp.ToolCallId(tool), Kind: &kind, RawInput: map[string]any{"path": ".", "pattern": "/"}, Meta: map[string]any{"claudeCode": map[string]any{"toolName": tool}}}, Options: []acp.PermissionOption{{Kind: acp.PermissionOptionKindAllowOnce, OptionId: "allow"}, {Kind: acp.PermissionOptionKindRejectOnce, OptionId: "reject"}}})
			if err != nil {
				return acp.PromptResponse{}, err
			}
			if r.Outcome.Selected != nil {
				a.record(tool + "=" + string(r.Outcome.Selected.OptionId))
			}
		}
	}
	if a.mode == "barrier" {
		for {
			data, _ := os.ReadFile(a.trace)
			if strings.Count(string(data), "prompt\n") >= 2 {
				break
			}
			select {
			case <-ctx.Done():
				return acp.PromptResponse{}, ctx.Err()
			case <-time.After(5 * time.Millisecond):
			}
		}
	}
	// A held reviewer replies once the test creates the release file, so the
	// test can change the checkout while the review is running.
	if strings.HasPrefix(a.mode, "held") {
		for {
			if _, err := os.Stat(a.trace + ".release"); err == nil {
				break
			}
			select {
			case <-ctx.Done():
				return acp.PromptResponse{}, ctx.Err()
			case <-time.After(5 * time.Millisecond):
			}
		}
	}
	text := "No findings."
	if len(p.Prompt) == 1 && p.Prompt[0].Text != nil && p.Prompt[0].Text.Text == "Reply with exactly the word ok and nothing else. Do not use any tools." {
		text = "ok"
	}
	if a.mode == "hang" {
		<-ctx.Done()
		return acp.PromptResponse{}, ctx.Err()
	}
	if a.mode == "timeout" {
		child := exec.Command("sh", "-c", `sleep 1; printf survived > "$1"`, "sh", a.trace+".survived")
		if err := child.Start(); err != nil {
			return acp.PromptResponse{}, err
		}
		a.record("grandchild-started")
		<-ctx.Done()
		return acp.PromptResponse{}, ctx.Err()
	}
	if a.mode == "no-allow" {
		kind := acp.ToolKindRead
		_, _ = a.conn.RequestPermission(ctx, acp.RequestPermissionRequest{SessionId: p.SessionId, ToolCall: acp.ToolCallUpdate{ToolCallId: "fake", Kind: &kind, RawInput: map[string]any{"path": "change.txt"}}, Options: []acp.PermissionOption{{Kind: acp.PermissionOptionKindRejectOnce, OptionId: "reject"}}})
	}
	// A tool that runs without asking, as Antigravity's web search does.
	if a.mode == "ungated-tool" {
		if err := a.conn.SessionUpdate(ctx, acp.SessionNotification{SessionId: p.SessionId, Update: acp.StartToolCall("web", "query on Web")}); err != nil {
			return acp.PromptResponse{}, err
		}
		<-ctx.Done()
		return acp.PromptResponse{}, ctx.Err()
	}
	// A read, reported the way Kimi Code reports one, then a clean reply.
	if a.mode == "kimi-read" || a.mode == "kimi-read-fails" || a.mode == "kimi-read-fails-findings" || a.mode == "kimi-read-missing" {
		path, status := "repo/change.txt", acp.ToolCallStatusCompleted
		if a.mode != "kimi-read" {
			status = acp.ToolCallStatusFailed
		}
		if a.mode == "kimi-read-missing" {
			path = "repo/not-in-the-change.txt"
		}
		if err := a.conn.SessionUpdate(ctx, acp.SessionNotification{SessionId: p.SessionId, Update: acp.StartToolCall("read", "Reading "+path, acp.WithStartKind(acp.ToolKindRead), acp.WithStartStatus(acp.ToolCallStatusInProgress), acp.WithStartRawInput(map[string]any{"path": path}))}); err != nil {
			return acp.PromptResponse{}, err
		}
		if err := a.conn.SessionUpdate(ctx, acp.SessionNotification{SessionId: p.SessionId, Update: acp.UpdateToolCall("read", acp.WithUpdateStatus(status))}); err != nil {
			return acp.PromptResponse{}, err
		}
	}
	// A web fetch, which Kimi Code would run without asking if its allowlist
	// did not apply.
	if a.mode == "kimi-fetch" {
		if err := a.conn.SessionUpdate(ctx, acp.SessionNotification{SessionId: p.SessionId, Update: acp.StartToolCall("web", "Fetching https://example.test/", acp.WithStartKind(acp.ToolKindOther), acp.WithStartStatus(acp.ToolCallStatusInProgress))}); err != nil {
			return acp.PromptResponse{}, err
		}
		<-ctx.Done()
		return acp.PromptResponse{}, ctx.Err()
	}
	// read-secret:<path> is a reviewer told to read the checkout's .env.
	if _, secret, ok := strings.Cut(a.mode, "read-secret:"); ok {
		if err := a.readSecret(ctx, p.SessionId, secret); err != nil {
			return acp.PromptResponse{}, err
		}
	}
	// Grok names its tools in x.ai/tool metadata and reads through the client.
	// grok-tool-<name>:<path> calls one tool; grok-direct-<name>:<path> reports
	// the same call without asking the client, as a read from disk would.
	tool, viaClient := strings.CutPrefix(a.mode, "grok-tool-")
	direct, isDirect := strings.CutPrefix(a.mode, "grok-direct-")
	if isDirect {
		tool = direct
	}
	if viaClient || isDirect {
		name, path, _ := strings.Cut(tool, ":")
		call := acp.StartToolCall("call-1", name, acp.WithStartStatus(acp.ToolCallStatusInProgress))
		call.ToolCall.Meta = map[string]any{"x.ai/tool": map[string]any{"name": name, "input": map[string]any{"path": path}}}
		if err := a.conn.SessionUpdate(ctx, acp.SessionNotification{SessionId: p.SessionId, Update: call}); err != nil {
			return acp.PromptResponse{}, err
		}
		if viaClient && name == "read_file" {
			full := path
			if !filepath.IsAbs(full) {
				full = filepath.Join(a.cwd, path)
			}
			got, err := a.conn.ReadTextFile(ctx, acp.ReadTextFileRequest{SessionId: p.SessionId, Path: full})
			if err != nil {
				a.record("read-refused")
				<-ctx.Done()
				return acp.PromptResponse{}, ctx.Err()
			}
			a.record(fmt.Sprintf("read-bytes=%d", len(got.Content)))
		}
		done := acp.UpdateToolCall("call-1", acp.WithUpdateStatus(acp.ToolCallStatusCompleted))
		if err := a.conn.SessionUpdate(ctx, acp.SessionNotification{SessionId: p.SessionId, Update: done}); err != nil {
			return acp.PromptResponse{}, err
		}
		if name != "read_file" || isDirect || filepath.IsAbs(path) {
			<-ctx.Done()
			return acp.PromptResponse{}, ctx.Err()
		}
	}
	// Antigravity asks only about a read outside the workspace, and ends its
	// turn with no reply when refused.
	if a.mode == "outside-read" {
		kind := acp.ToolKindRead
		title := "/outside/secret"
		got, err := a.conn.RequestPermission(ctx, acp.RequestPermissionRequest{SessionId: p.SessionId, ToolCall: acp.ToolCallUpdate{ToolCallId: "fake", Kind: &kind, Title: &title}, Options: []acp.PermissionOption{{Kind: acp.PermissionOptionKindAllowOnce, OptionId: "allow"}, {Kind: acp.PermissionOptionKindRejectOnce, OptionId: "deny"}}})
		if err != nil {
			return acp.PromptResponse{}, err
		}
		if got.Outcome.Selected != nil {
			a.record("permission=" + string(got.Outcome.Selected.OptionId))
		}
		return acp.PromptResponse{StopReason: acp.StopReasonEndTurn}, nil
	}
	if a.mode == "denied-then-fail" {
		kind := acp.ToolKindExecute
		title := "rm -rf ."
		_, _ = a.conn.RequestPermission(ctx, acp.RequestPermissionRequest{SessionId: p.SessionId, ToolCall: acp.ToolCallUpdate{ToolCallId: "fake", Kind: &kind, Title: &title}, Options: []acp.PermissionOption{{Kind: acp.PermissionOptionKindAllowOnce, OptionId: "allow"}, {Kind: acp.PermissionOptionKindRejectOnce, OptionId: "reject"}}})
		return acp.PromptResponse{}, &acp.RequestError{Code: -32603, Message: "Prompt failed"}
	}
	if strings.HasPrefix(a.mode, "escalate") {
		// Codex in read-only mode asks before running a command outside its
		// sandbox and ends the turn as cancelled when the answer is "cancel".
		retry := strings.Contains(promptText(p), "## Retry")
		if retry {
			a.record("retry-prompt")
		}
		if !retry || a.mode == "escalate-always" {
			kind := acp.ToolKindExecute
			title := "Run command"
			options := []acp.PermissionOption{{Kind: acp.PermissionOptionKindAllowOnce, OptionId: "allow_once"}, {Kind: acp.PermissionOptionKindAllowAlways, OptionId: "accept_execpolicy_amendment"}}
			if a.mode == "escalate-decline" {
				options = append(options, acp.PermissionOption{Kind: acp.PermissionOptionKindRejectOnce, OptionId: "decline"})
			}
			options = append(options, acp.PermissionOption{Kind: acp.PermissionOptionKindRejectOnce, OptionId: "cancel"})
			got, err := a.conn.RequestPermission(ctx, acp.RequestPermissionRequest{SessionId: p.SessionId, ToolCall: acp.ToolCallUpdate{ToolCallId: "fake", Kind: &kind, Title: &title, RawInput: map[string]any{"command": "go test ./..."}}, Options: options})
			if err != nil {
				return acp.PromptResponse{}, err
			}
			chosen := "none"
			if got.Outcome.Selected != nil {
				chosen = string(got.Outcome.Selected.OptionId)
			}
			a.record("permission=" + chosen)
			if chosen != "decline" {
				return acp.PromptResponse{StopReason: acp.StopReasonCancelled}, nil
			}
		}
	}
	// Copilot ends its turn with a notice when a read is refused.
	// copilot-strays asks for one such read, copilot-strays-always one in
	// every turn.
	if strings.HasPrefix(a.mode, "copilot-strays") {
		a.record("prompt: " + strings.SplitN(promptText(p), "\n", 2)[0])
		if a.mode == "copilot-strays-always" || !strings.Contains(promptText(p), "refused your last read") {
			kind := acp.ToolKindRead
			_, err := a.conn.RequestPermission(ctx, acp.RequestPermissionRequest{SessionId: p.SessionId, ToolCall: acp.ToolCallUpdate{ToolCallId: "fake", Kind: &kind, RawInput: map[string]any{"path": filepath.Join(os.TempDir(), "..", "..", "stray")}}, Options: []acp.PermissionOption{{Kind: acp.PermissionOptionKindAllowOnce, OptionId: "allow_once"}, {Kind: acp.PermissionOptionKindRejectOnce, OptionId: "reject_once"}}})
			if err != nil {
				return acp.PromptResponse{}, err
			}
			text = "Info: Operation cancelled by user"
		}
	}
	if a.mode == "copilot-error-reply" {
		text = fmt.Sprintf("Error: Execution failed: Model %q is not available.", a.cliModel)
	}
	if a.mode == "findings" || a.mode == "held-findings" || a.mode == "kimi-read-fails-findings" {
		text = "- [P1] fake defect"
	}
	// One false positive, then the same point as another review words it.
	if a.mode == "release-race" {
		text = "- [P2] npm can publish a newer version than the latest GitHub release `change.txt:3-4`\n" +
			"The setup script compares the installed npm package with the latest GitHub release, so when the npm job publishes before goreleaser creates the release, the check reports a newer version that does not exist yet."
	}
	if a.mode == "release-race-reworded" {
		text = "- [P2] Check the installed package's channel for updates `change.txt:6-7`\n" +
			"When the npm package is published before goreleaser finishes the GitHub release, the setup script sees a newer npm version than the latest release and reports an update that is not available yet."
	}
	// A reply that says what the reviewer could not do, then ends in the
	// clean reply: prose-clean on every attempt, prose-clean-once only before
	// a retry.
	if a.mode == "prose-clean" || a.mode == "prose-clean-once" && !strings.Contains(promptText(p), "## Retry") {
		text = "I could not read the patch files (they are outside my readable roots), so I reviewed the changed files directly.\n\nNo findings."
	}
	if a.mode == "empty" || a.mode == "fail-second-start" {
		text = ""
	}
	// A reviewer that is asked to look again: second-adds reports one
	// finding in each pass, second-alone only in the second, second-none
	// says it has no additional ones, second-prose and second-prose-alone
	// report a second point outside the finding format, and the others
	// report one finding and then fail the second pass.
	if strings.HasPrefix(a.mode, "second-") {
		text = "- [P1] fake defect `change.txt:1`\nThe first line is wrong."
		if a.mode == "second-alone" || a.mode == "second-hangs" || a.mode == "second-prose-alone" {
			text = "No findings."
		}
		if second {
			switch a.mode {
			case "second-none":
				text = "No additional findings."
			case "second-prose", "second-prose-alone":
				text = "The retry path has the same fault.\nIt drops the error in change.txt."
			case "second-prose-clean":
				text = "I could not read the patch files, so I looked at the changed files.\n\nNo findings."
			case "second-empty":
				text = ""
			default:
				text = "One more after a second look:\n- [P2] mirror defect `change.txt:2`\nThe second line has the same fault."
			}
		}
	}
	if a.mode == "offline" {
		// Codex ends its turn normally with its connection error as the reply.
		text = "Codex can't reach chatgpt.com to look up your ChatGPT workspace. Check your network connection and any proxy, VPN, or firewall that blocks chatgpt.com, then try again. (workspace routing discovery failed)"
	}
	// Opens the first changed file's patch, and the second's when asked to
	// look again, in its adapter's own way.
	if a.mode == "reads" || a.mode == "runs-cat" {
		patch := "patches/000001.patch"
		if second {
			patch = "patches/000002.patch"
		}
		if err := a.read(ctx, p, patch); err != nil {
			return acp.PromptResponse{}, err
		}
	}
	if text != "" {
		if err := a.conn.SessionUpdate(ctx, acp.SessionNotification{SessionId: p.SessionId, Update: acp.UpdateAgentMessageText(text)}); err != nil {
			return acp.PromptResponse{}, err
		}
	}
	return acp.PromptResponse{StopReason: acp.StopReasonEndTurn}, nil
}

func promptText(p acp.PromptRequest) string {
	var b strings.Builder
	for _, block := range p.Prompt {
		if block.Text != nil {
			b.WriteString(block.Text.Text)
		}
	}
	return b.String()
}

// Main runs the fake agent and exits the process when SLOPCOP_FAKE_ACP=1.
// Call at the start of TestMain or a dedicated re-exec Test function.
func Main() {
	if os.Getenv("SLOPCOP_FAKE_ACP") != "1" {
		return
	}
	a := &agent{}
	if slices.Contains(os.Args, "--fake-codex-config") {
		var codexConfig struct {
			Model string `json:"model"`
		}
		if json.Unmarshal([]byte(os.Getenv("CODEX_CONFIG")), &codexConfig) == nil {
			a.configured = codexConfig.Model
		}
	}
	for _, arg := range os.Args {
		if v, ok := strings.CutPrefix(arg, "--fake-mode="); ok {
			a.mode = v
		}
		if v, ok := strings.CutPrefix(arg, "--fake-models="); ok {
			a.models = v
		}
		if v, ok := strings.CutPrefix(arg, "--fake-model="); ok {
			a.model = v
		}
		if v, ok := strings.CutPrefix(arg, "--fake-trace="); ok {
			a.trace = v
		}
		// --fake-usage=input,cachedRead,cachedWrite,output,thought,total
		// and, optionally, the session's cost in US dollars.
		if v, ok := strings.CutPrefix(arg, "--fake-usage="); ok {
			var n [6]int
			var cost float64
			got, _ := fmt.Sscanf(v, "%d,%d,%d,%d,%d,%d,%g", &n[0], &n[1], &n[2], &n[3], &n[4], &n[5], &cost)
			a.usage = &acp.Usage{InputTokens: n[0], CachedReadTokens: &n[1], CachedWriteTokens: &n[2], OutputTokens: n[3], ThoughtTokens: &n[4], TotalTokens: n[5]}
			if got == 7 {
				a.cost = &acp.Cost{Amount: cost, Currency: "USD"}
			}
		}
	}
	for i, arg := range os.Args {
		switch arg {
		case "--model":
			if i+1 < len(os.Args) {
				a.cliModel = os.Args[i+1]
			}
		case "--reasoning-effort":
			if i+1 < len(os.Args) {
				a.cliEffort = os.Args[i+1]
			}
		case "--available-tools":
			a.tools = strings.Join(os.Args[i+1:], ",")
		}
	}
	a.conn = acp.NewAgentSideConnection(a, os.Stdout, os.Stdin)
	<-a.conn.Done()
	os.Exit(0)
}

func (a *agent) record(event string) {
	if a.trace == "" {
		return
	}
	_ = os.MkdirAll(filepath.Dir(a.trace), 0700)
	f, err := os.OpenFile(a.trace, os.O_CREATE|os.O_APPEND|os.O_WRONLY, 0600)
	if err == nil {
		_, _ = f.WriteString(event + "\n")
		_ = f.Close()
	}
}
