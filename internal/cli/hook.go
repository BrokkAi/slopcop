package cli

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/url"
	"os"
	"strings"
	"sync"
	"time"
	"unicode/utf8"

	"github.com/spf13/cobra"

	"github.com/BrokkAi/slopcop/internal/attribution"
	"github.com/BrokkAi/slopcop/internal/config"
	"github.com/BrokkAi/slopcop/internal/gitx"
	agenthooks "github.com/BrokkAi/slopcop/internal/hooks"
	"github.com/BrokkAi/slopcop/internal/report"
	"github.com/BrokkAi/slopcop/internal/service"
)

const (
	maxHookInputBytes  = 1 << 20
	maxHookOutputRunes = 30000
	// maxHolds is how many stops in a row the hook holds the agent back
	// at: the first, and once more after the agent changed the tree.
	maxHolds = 2
)

// rolloutSettle is how long the Codex hook waits for a rollout that shows no
// edits yet before it reads it again.
var rolloutSettle = 300 * time.Millisecond

// hookHarnesses maps the harness `slopcop hook` takes to the harness its
// attribution names.
var hookHarnesses = map[string]string{
	"claude": attribution.ClaudeHarness,
	"codex":  attribution.CodexHarness,
	"grok":   attribution.GrokHarness,
	"kimi":   attribution.KimiHarness,
	// Copilot CLI runs a hook registered under Claude Code's Stop event
	// with Claude Code's payload: hook_event_name, session_id, cwd,
	// transcript_path and stop_hook_active (checked live with 1.0.114).
	"copilot": attribution.CopilotHarness,
	// The Grok Build desktop app, formerly Cursor, keeps Cursor's hooks,
	// with a payload and answer of their own; see runCursorHook.
	"cursor": attribution.CursorHarness,
	// SlopCop's OpenCode plugin runs the hook when a session goes idle,
	// with Claude Code's payload: hook_event_name Stop, session_id, cwd and
	// stop_hook_active.
	"opencode": attribution.OpenCodeHarness,
}

// repositoryProviders names the provider the service lists a repository
// under, by the host of its canonical URL. The service checks no other host.
var repositoryProviders = map[string]string{
	"github.com":    "github",
	"gitlab.com":    "gitlab",
	"bitbucket.org": "bitbucket",
}

type hookInput struct {
	// Harness is the attribution harness the hook ran under.
	Harness        string `json:"-"`
	Event          string `json:"hook_event_name"`
	CWD            string `json:"cwd"`
	SessionID      string `json:"session_id"`
	TranscriptPath string `json:"transcript_path"`
	StopHookActive bool   `json:"stop_hook_active"`
	// StopHookActiveCamel is stop_hook_active as Grok names it.
	StopHookActiveCamel bool `json:"stopHookActive"`
}

type hookOutput struct {
	Decision      string `json:"decision,omitempty"`
	Reason        string `json:"reason,omitempty"`
	SystemMessage string `json:"systemMessage,omitempty"`
}

func newHookCommand(serviceURL *string, version string) *cobra.Command {
	return &cobra.Command{
		Use:    "hook <claude|codex|grok|kimi|copilot|cursor|opencode>",
		Short:  "Run a check from a Claude Code, Codex, Grok, Kimi Code, Copilot CLI, Grok Build desktop (formerly Cursor) or OpenCode Stop hook",
		Hidden: true,
		// A harness reads exit 2 from a Stop hook as an order to keep going,
		// so the hook takes any arguments and always exits 0 with its
		// answer on stdout.
		DisableFlagParsing: true,
		Args:               cobra.ArbitraryArgs,
		Run: func(cmd *cobra.Command, args []string) {
			var output hookOutput
			if len(args) == 1 && hookHarnesses[args[0]] == attribution.CursorHarness {
				_ = json.NewEncoder(cmd.OutOrStdout()).Encode(cursorAnswer(runCursorHook(cmd, *serviceURL, version)))
				return
			}
			if len(args) == 1 && hookHarnesses[args[0]] != "" {
				output = runHook(cmd, hookHarnesses[args[0]], *serviceURL, version)
			}
			if len(args) == 1 && hookHarnesses[args[0]] == attribution.KimiHarness {
				_ = json.NewEncoder(cmd.OutOrStdout()).Encode(kimiAnswer(output))
				return
			}
			_ = json.NewEncoder(cmd.OutOrStdout()).Encode(output)
		},
	}
}

// runHook answers one Stop hook. Whatever goes wrong, a panic included,
// becomes a message for the user, never a failure that keeps the agent going.
func runHook(cmd *cobra.Command, harness, serviceURL, version string) (output hookOutput) {
	defer func() {
		if recovered := recover(); recovered != nil {
			output = hookOutput{SystemMessage: fmt.Sprintf("slopcop: the automatic check failed: %v", recovered)}
		}
	}()
	var input hookInput
	if err := json.NewDecoder(io.LimitReader(cmd.InOrStdin(), maxHookInputBytes)).Decode(&input); err != nil {
		return hookOutput{SystemMessage: "slopcop: could not read the Stop hook's payload, so no check ran."}
	}
	if input.Event != "Stop" || strings.TrimSpace(input.CWD) == "" || input.SessionID == "" {
		return hookOutput{}
	}
	// Grok also runs the hooks in ~/.claude/settings.json, so SlopCop's
	// Claude Code hook fires there beside its Grok hook. Grok sets
	// GROK_HOOK_EVENT for every hook it runs.
	if harness == attribution.ClaudeHarness && os.Getenv("GROK_HOOK_EVENT") != "" {
		return hookOutput{}
	}
	// Copilot CLI runs the hooks in a repository's .claude/settings.json and
	// .claude/settings.local.json too, where an earlier release put SlopCop's
	// Claude Code hook, and hands them its own session. When its own hook is
	// installed, that one handles the stop; otherwise this one does, as
	// Copilot's.
	if harness == attribution.ClaudeHarness && underCopilotHook() {
		if copilotHookInstalled(false) {
			// The repository's hooks have done their part.
			if repoRoot, err := gitx.Toplevel(input.CWD); err == nil {
				_ = cleanupInstalledLegacyRepository(repoRoot)
			}
			return hookOutput{}
		}
		harness = attribution.CopilotHarness
	}
	// OpenCode's subagents go idle when their task ends. Their edits are
	// read with the session that started them, whose stop checks them, and
	// a block would send the findings to a subagent that has finished.
	if harness == attribution.OpenCodeHarness && attribution.OpenCodeSubagent(input.SessionID) {
		return hookOutput{}
	}
	input.Harness = harness
	input.StopHookActive = input.StopHookActive || input.StopHookActiveCamel
	return stopHook(cmd.Context(), input, serviceURL, version)
}

// stopHook checks the change when this session wrote files in the
// repository, or the working tree has a changed dependency manifest or
// lockfile, and hands the agent the new findings in those files. It sends
// nothing when no one is signed in, when the session wrote nothing here,
// when the workspace does not check the repository, or when it already has
// the result for this tree; and it says nothing unless there is something to
// act on, but for naming, once, a service other than the hosted one that a
// check went to. The cheapest of those tests come first.
func stopHook(ctx context.Context, input hookInput, serviceURL, version string) hookOutput {
	repoRoot, err := gitx.Toplevel(input.CWD)
	if err != nil {
		return hookOutput{}
	}
	_ = cleanupInstalledLegacyRepository(repoRoot)
	cfg, err := config.Load()
	if err != nil || resolveToken(cfg, resolveServiceURL(cfg, serviceURL)) == "" {
		return hookOutput{}
	}
	path := hookStatePath(input.Harness, input.SessionID, repoRoot)
	state, loaded := loadHookState(path)
	// The same choice prepareCheck makes, made early so a session that is
	// off for this workspace costs nothing more.
	state.inWorkspace(chooseWorkspace("", cfg, resolveServiceURL(cfg, serviceURL), checkoutRepoURL(repoRoot)).Value)
	if state.Off {
		return hookOutput{}
	}
	attributed := attribution.DetectHook(input.Harness, repoRoot, input.SessionID, input.TranscriptPath)
	written := writtenFiles(attributed)
	if len(written) == 0 && input.Harness == attribution.CodexHarness {
		// Codex writes its rollout as it goes and does not flush it before
		// its Stop hooks, so the turn's last edits can land a moment late.
		time.Sleep(rolloutSettle)
		attributed = attribution.DetectHook(input.Harness, repoRoot, input.SessionID, input.TranscriptPath)
		written = writtenFiles(attributed)
	}
	for path := range changedDependencyFiles(repoRoot) {
		written[path] = true
	}
	if len(written) == 0 {
		return hookOutput{}
	}
	opts := &checkOptions{root: repoRoot, timeout: agenthooks.CheckTimeout}
	prepared, err := prepareCheck(opts, cfg, serviceURL, version, "")
	if err != nil {
		// No origin, no commits: a check by hand says why.
		return hookOutput{}
	}
	fresh := prepared.fingerprint != state.Fingerprint
	omittedScope := omittedScopeDigest(prepared.omittedFiles)
	scopeChanged := omittedScope != state.OmittedScope
	if prepared.onlyOmitted() {
		if !fresh && !scopeChanged {
			return hookOutput{}
		}
		state.Fingerprint, state.Status = prepared.fingerprint, "skipped"
		state.OmittedScope = omittedScope
		state.Findings = nil
		saveHookState(path, state)
		return hookOutput{SystemMessage: boundedHookText(hookOmittedFilesNotice(prepared.omittedFiles) + "\nslopcop: " + omittedOnlyOutcome(prepared).skipped.Message)}
	}
	// A change whose every file the repository's exclusions keep out of
	// checks has nothing in scope, so it is not sent, as a check by hand
	// does not send it. The hook is static-only.
	if skip, err := prepared.nothingInScope(modeStatic); err == nil && skip {
		if !fresh && !scopeChanged {
			return hookOutput{}
		}
		paths, source, err := excludedOnlySource(ctx, prepared)
		if err != nil {
			return hookOutput{}
		}
		state.Fingerprint, state.Status = prepared.fingerprint, "skipped"
		state.OmittedScope = omittedScope
		state.Findings = nil
		saveHookState(path, state)
		message := "slopcop: " + excludedOnlySummary(len(paths), source) + "; nothing to check."
		if notice := dependencyLockfilesNotice(nil, prepared.unsentDependencies); notice != "" {
			message += "\n" + notice
		}
		return hookOutput{SystemMessage: boundedHookText(message)}
	}
	if fresh {
		prepared.request.Attribution = attributed
		prepared.request.LocalReview = hookReviewPlan(configuredReviewers(cfg), version)
		if message, ok := sendHookCheck(ctx, prepared, &state); !ok {
			if notice := hookOmittedFilesNotice(prepared.omittedFiles); notice != "" {
				message = boundedHookText(notice + "\n" + message)
			}
			output := hookOutput{SystemMessage: message}
			if message != "" {
				output = state.namingService(prepared.client.BaseURL, output)
			}
			output.SystemMessage = boundedHookText(output.SystemMessage)
			saveHookState(path, state)
			return output
		}
	}
	output := state.answer(written, fresh, input.StopHookActive, loaded, prepared.failOn, prepared.pushLevel)
	if fresh {
		output = state.namingService(prepared.client.BaseURL, output)
	}
	if state.added != "" {
		// The user reads the system message; a held agent is told too, in
		// the reason, which is all some harnesses pass on.
		if output.Decision == "block" {
			output.Reason = boundedHookText(state.added + "\n" + output.Reason)
		}
		output.SystemMessage = boundedHookText(strings.TrimSpace(state.added + "\n" + output.SystemMessage))
	}
	if state.lowCredits != "" {
		// First, so a long findings message cannot truncate it, and in the
		// reason too when the agent is held: some harnesses pass on only that.
		if output.Decision == "block" {
			output.Reason = boundedHookText(state.lowCredits + "\n" + output.Reason)
		}
		output.SystemMessage = boundedHookText(strings.TrimSpace(state.lowCredits + "\n" + output.SystemMessage))
	}
	if fresh || scopeChanged {
		if notice := hookOmittedFilesNotice(prepared.omittedFiles); notice != "" {
			output.SystemMessage = boundedHookText(notice + "\n" + output.SystemMessage)
		}
		// Unread lockfiles are part of the scope, so the hook says so too.
		if notice := dependencyLockfilesNotice(nil, prepared.unsentDependencies); notice != "" {
			output.SystemMessage = boundedHookText(notice + "\n" + output.SystemMessage)
		}
	}
	state.OmittedScope = omittedScope
	saveHookState(path, state)
	return output
}

func hookOmittedFilesNotice(files []report.OmittedFile) string {
	notice := omittedFilesNotice(files)
	if notice == "" {
		return ""
	}
	var out strings.Builder
	out.WriteString(notice)
	runes := utf8.RuneCountInString(notice)
	for i, file := range files {
		line := fmt.Sprintf("\n  %q (%d bytes): %s", file.Path, file.Bytes, file.Reason)
		lineRunes := utf8.RuneCountInString(line)
		// Leave room for other hook messages and make truncation explicit.
		if runes+lineRunes > maxHookOutputRunes/2-100 {
			fmt.Fprintf(&out, "\n  … %d additional omitted file(s); run slopcop check --format json for the complete list.", len(files)-i)
			break
		}
		out.WriteString(line)
		runes += lineRunes
	}
	return out.String()
}

// writtenFiles is the set of repository-relative files a session's edits
// wrote.
func writtenFiles(attributed *service.Attribution) map[string]bool {
	written := map[string]bool{}
	if attributed == nil {
		return written
	}
	for _, model := range attributed.Models {
		for _, file := range model.Files {
			written[file] = true
		}
	}
	return written
}

// sendHookCheck sends the check, unless the workspace does not check the
// repository, and records its result in state. When no result comes back it
// returns what to tell the user, if anything.
func sendHookCheck(ctx context.Context, prepared preparedCheck, state *hookState) (string, bool) {
	ctx, cancel := context.WithTimeout(ctx, prepared.client.Timeout())
	defer cancel()
	// The hook runs in the workspace a check by hand would. A workspace
	// the account does not have will not appear later in the session; a
	// failure to ask the service can pass.
	if err := useWorkspace(ctx, prepared.client, prepared.choice); err != nil {
		var serviceError *service.Error
		var transport *url.Error
		if !errors.As(err, &serviceError) && !errors.As(err, &transport) && ctx.Err() == nil {
			state.Off = true
		}
		return hookFailure(err, state), false
	}
	// A session whose state does not know the workspace's id, as saved by an
	// earlier version or before the login was bound to another workspace,
	// lists the repositories again so its checks name the right change.
	if !state.Active || state.workspaceID(prepared.client.BaseURL, prepared.client.Workspace) == "" {
		repository, err := repositoryStatus(ctx, prepared.client, prepared.request.RepoURL)
		if err != nil {
			return hookFailure(err, state), false
		}
		state.learnWorkspace(prepared.client.BaseURL, repository.listedIn)
		switch {
		case repository.Active:
		case repository.State == statusNotAdded:
			// A repository the workspace has never added is added by this
			// check, so the session is not stopped to ask. One it disabled,
			// or has past its limit, stays off.
			prepared.request.AddRepository = true
		default:
			state.Off = true
			return "", false
		}
	}
	// The hook's check names its change as a check by hand does.
	setChangeLink(&prepared.request, state.workspaceID(prepared.client.BaseURL, prepared.client.Workspace), prepared.repoRoot, prepared.snapshot.Branch)
	response, err := sendCheck(ctx, prepared.client, &prepared.request, nil)
	if err != nil {
		return hookFailure(err, state), false
	}
	if !response.KnownStatus() {
		return fmt.Sprintf("slopcop: the service answered status %q, which this version of slopcop does not know. Update slopcop.", response.Status), false
	}
	if response.RepositoryAdded {
		// The hook adds a repository with no one watching, so it says
		// which workspace now checks and bills it. It happens once: the
		// workspace has the repository from here on.
		first, second := addedLines(prepared.request.RepoURL, addedWorkspace(ctx, prepared.client, prepared.request.RepoURL, prepared.choice))
		state.added = first + " (the automatic check)\n" + second
	}
	if turned := response.PullRequestChecksTurnedOn; turned != nil && *turned {
		// The service turns them on once per repository, so this is said
		// once. Only a service that says so is heard: the hook does not list
		// the repository again after the check.
		workspace := addedWorkspace(ctx, prepared.client, prepared.request.RepoURL, prepared.choice)
		line := fmt.Sprintf("slopcop: the automatic check turned on pull request checks for %s in %s, as that workspace's default does at an owner's or manager's first check of a repository. Unless another workspace turned them on first, pull requests to it on GitHub now get a SlopCop check from that workspace, each counted as a check, except ones a bot opens while the workspace leaves those out. %s",
			repositoryName(prepared.request.RepoURL), workspaceName(workspace.Name, workspace.Name != ""), pullRequestChecksTurnOff)
		state.added = strings.TrimSpace(state.added + "\n" + line)
	}
	if line := report.LowBalanceLine(response.Credits, response.Changes); line != "" && !state.CreditsWarned {
		state.CreditsWarned = true
		state.lowCredits = line
	}
	state.completed(prepared.workspace, prepared.fingerprint, response)
	// The answer names the workspace the check ran in, which follows a
	// login bound elsewhere without this machine hearing of it.
	state.learnWorkspace(prepared.client.BaseURL, response.WorkspaceID)
	return "", true
}

// hookFailure is what to tell the user about a check that got no result. A
// refusal that sending again will not change, such as a login the service no
// longer accepts, turns the hook off for the rest of the session, so it is
// said once. A refusal is final when the service names it and does not call
// it retryable: a gateway's answer with no code, as in a brief outage, is
// not.
func hookFailure(err error, state *hookState) string {
	var pending *service.Pending
	if errors.As(err, &pending) {
		return "slopcop: the automatic check is still running; the next stop picks up its result."
	}
	var serviceError *service.Error
	if errors.As(err, &serviceError) {
		if serviceError.Body.Code != "" && !serviceError.Body.Retryable {
			state.Off = true
		}
		return boundedHookText("slopcop: the automatic check did not run.\n" + remedyText(serviceError))
	}
	return boundedHookText("slopcop: the automatic check did not run: " + err.Error())
}

// handedFindings are the findings the Stop hook hands an agent: those that
// fail the check at failOn, the threshold it was sent with, or block the push
// at pushLevel. One below both fails none of the repository's checks and
// blocks nothing, so an agent is not held to change code, such as a
// deliberate test input, only to quiet it. The levels are those in force
// now, so a cached result follows a push level the user changed since.
func handedFindings(findings []service.Finding, failOn, pushLevel string) []service.Finding {
	var handed []service.Finding
	for _, finding := range findings {
		if blocksPush(finding, failOn) || blocksPush(finding, pushLevel) {
			handed = append(handed, finding)
		}
	}
	return handed
}

// answer turns the last completed check into the hook's answer. Only new
// findings in files this session wrote hold the agent back, once for a given
// tree and at most maxHolds stops in a row; then the agent is let go and the
// user is told what remains. Claude Code's stop_hook_active says some hook
// held the agent at the stop before, not that this one did, so the hook
// counts its own holds; without its state it cannot, and holds only at a
// stop that follows none.
func (s *hookState) answer(written map[string]bool, fresh, stopHookActive, loaded bool, failOn, pushLevel string) hookOutput {
	if levels := failOn + "/" + pushLevel; levels != s.HandedLevels {
		s.Handed = false
		s.HandedLevels = levels
	}
	var mine []service.Finding
	others := 0
	for _, finding := range handedFindings(s.Findings, failOn, pushLevel) {
		if written[finding.Path] {
			mine = append(mine, finding)
		} else {
			others++
		}
	}
	if !stopHookActive {
		s.Holds = 0
	}
	canHold := !stopHookActive || (loaded && s.Holds < maxHolds)
	switch {
	case len(mine) > 0 && !s.Handed && canHold:
		s.Handed = true
		s.Holds++
		return hookOutput{
			Decision: "block",
			Reason: boundedHookText("SlopCop found new findings in files you wrote this session. " +
				"Static findings there are almost always this change's own: fix them before you stop, and SlopCop checks the change again when you do. " +
				"If one predates the change, such as an old problem on a line you only touched or one reported because the check could not compare with the base, " +
				"do not widen the change for it: tell the user it is a follow-up.\n" + report.Findings(mine)),
		}
	case len(mine) > 0 && stopHookActive:
		s.Handed = true
		return hookOutput{SystemMessage: boundedHookText(fmt.Sprintf(
			"slopcop: %d new finding(s) remain in files this session wrote.\n%s", len(mine), report.Findings(mine)))}
	case others > 0 && others != s.Others:
		s.Others = others
		return hookOutput{SystemMessage: fmt.Sprintf(
			"slopcop: this branch has %d new finding(s) in files this session did not write. Run 'slopcop check' to see them.", others)}
	case fresh && s.Status == service.StatusIncomplete:
		return hookOutput{SystemMessage: "slopcop: the automatic check did not complete. Run 'slopcop check' for details."}
	}
	return hookOutput{}
}

// kimiHookAnswer is a Stop hook's answer as Kimi Code reads it: a block is a
// hookSpecificOutput whose permissionDecision is deny, with the reason handed
// to the agent, and anything else to say is message.
type kimiHookAnswer struct {
	Message            string              `json:"message,omitempty"`
	HookSpecificOutput *kimiSpecificOutput `json:"hookSpecificOutput,omitempty"`
}

type kimiSpecificOutput struct {
	PermissionDecision       string `json:"permissionDecision"`
	PermissionDecisionReason string `json:"permissionDecisionReason"`
}

func kimiAnswer(output hookOutput) kimiHookAnswer {
	if output.Decision == "block" {
		return kimiHookAnswer{HookSpecificOutput: &kimiSpecificOutput{"deny", output.Reason}}
	}
	return kimiHookAnswer{Message: output.SystemMessage}
}

// cursorHookInput is the part of a Cursor hook payload the hook reads. Every
// Cursor hook gets conversation_id, the model and workspace_roots; stop adds
// status and loop_count, and afterFileEdit file_path.
type cursorHookInput struct {
	attribution.CursorEdit
	Event          string   `json:"hook_event_name"`
	WorkspaceRoots []string `json:"workspace_roots"`
	// Status is completed, aborted or error.
	Status string `json:"status"`
	// LoopCount is how many follow-ups stop hooks have sent this
	// conversation since its user last wrote.
	LoopCount int `json:"loop_count"`
}

// runCursorHook answers one Cursor hook: afterFileEdit records the edit and
// the model that made it, and stop checks the change as the Stop hook of
// another harness does. Cursor's stop payload has no cwd; the check runs in
// each repository among the workspace roots.
func runCursorHook(cmd *cobra.Command, serviceURL, version string) (output hookOutput) {
	defer func() {
		if recovered := recover(); recovered != nil {
			output = hookOutput{SystemMessage: fmt.Sprintf("slopcop: the automatic check failed: %v", recovered)}
		}
	}()
	// The grok TUI also runs .cursor/hooks.json, beside its own hooks in
	// ~/.grok, where SlopCop's grok hook handles the stop. It sets
	// GROK_HOOK_EVENT for every hook it runs.
	if underGrokHook() {
		return hookOutput{}
	}
	var input cursorHookInput
	if err := json.NewDecoder(io.LimitReader(cmd.InOrStdin(), maxHookInputBytes)).Decode(&input); err != nil {
		return hookOutput{SystemMessage: "slopcop: could not read the Cursor hook's payload, so no check ran."}
	}
	switch input.Event {
	case "afterFileEdit":
		_ = attribution.RecordCursorEdit(input.CursorEdit)
		return hookOutput{}
	case "stop":
		// The stop hook names the model as selected, with its effort,
		// which the edits' payloads leave out.
		_ = attribution.RecordCursorStop(input.ConversationID, input.Model)
	default:
		return hookOutput{}
	}
	// A turn the user aborted or that failed is not followed up.
	if input.Status != "" && input.Status != "completed" {
		return hookOutput{}
	}
	roots := input.WorkspaceRoots
	if len(roots) == 0 {
		roots = []string{os.Getenv("CURSOR_PROJECT_DIR")}
	}
	// A workspace can hold several repositories, and the conversation may
	// have edited any of them, so each is checked as a stop of its own. They
	// run at once: each may wait up to agenthooks.CheckTimeout, and Cursor
	// waits for the whole hook only as long as one.
	var repos []string
	seen := map[string]bool{}
	for _, dir := range roots {
		if repoRoot, err := gitx.Toplevel(dir); err == nil && !seen[repoRoot] {
			seen[repoRoot] = true
			repos = append(repos, repoRoot)
		}
	}
	outputs := make([]hookOutput, len(repos))
	var wait sync.WaitGroup
	for i, repoRoot := range repos {
		wait.Add(1)
		go func() {
			defer wait.Done()
			defer func() {
				if recovered := recover(); recovered != nil {
					outputs[i] = hookOutput{SystemMessage: fmt.Sprintf("slopcop: the automatic check failed: %v", recovered)}
				}
			}()
			outputs[i] = stopHook(cmd.Context(), hookInput{
				Harness:   attribution.CursorHarness,
				Event:     "Stop",
				CWD:       repoRoot,
				SessionID: strings.TrimSpace(input.ConversationID),
				// A stop hook's follow-up is Cursor's way to hold the
				// agent, and loop_count counts them.
				StopHookActive: input.LoopCount > 0,
			}, serviceURL, version)
		}()
	}
	wait.Wait()
	var combined hookOutput
	for _, output := range outputs {
		combined = combineHookOutputs(combined, output)
	}
	return combined
}

// combineHookOutputs joins the answers for two repositories: the agent is
// held when either holds it, with both reasons.
func combineHookOutputs(a, b hookOutput) hookOutput {
	join := func(x, y string) string {
		return boundedHookText(strings.TrimSpace(x + "\n\n" + y))
	}
	out := hookOutput{Reason: join(a.Reason, b.Reason), SystemMessage: join(a.SystemMessage, b.SystemMessage)}
	if a.Decision == "block" || b.Decision == "block" {
		out.Decision = "block"
	}
	return out
}

// cursorHookAnswer is a stop hook's answer as Cursor reads it: a block is a
// followup_message, which Cursor sends as the user's next message.
// systemMessage is not Cursor's, which shows nothing else a stop hook says,
// but tells `slopcop init` this slopcop can run the hook.
type cursorHookAnswer struct {
	FollowupMessage string `json:"followup_message,omitempty"`
	SystemMessage   string `json:"systemMessage,omitempty"`
}

func cursorAnswer(output hookOutput) cursorHookAnswer {
	if output.Decision == "block" {
		return cursorHookAnswer{FollowupMessage: output.Reason}
	}
	return cursorHookAnswer{SystemMessage: output.SystemMessage}
}

func boundedHookText(text string) string {
	text = strings.TrimSpace(text)
	if utf8.RuneCountInString(text) <= maxHookOutputRunes {
		return text
	}
	runes := []rune(text)
	return string(runes[:maxHookOutputRunes-1]) + "…"
}

// underGrokHook reports whether the grok TUI is running this process as a
// hook. It sets GROK_HOOK_EVENT for every hook it runs.
func underGrokHook() bool {
	return os.Getenv("GROK_HOOK_EVENT") != ""
}

// underCopilotHook reports whether Copilot CLI is running this process as a
// hook. Copilot sets COPILOT_HOOK_DEPTH for every hook it runs and not for
// its agent's commands (checked live with 1.0.114).
func underCopilotHook() bool {
	return os.Getenv("COPILOT_HOOK_DEPTH") != ""
}

// underCopilot reports whether Copilot CLI runs this process, as a hook or as
// one of its agent's commands, which carry COPILOT_CLI=1 (checked live with
// 1.0.114).
func underCopilot() bool {
	return underCopilotHook() || os.Getenv("COPILOT_CLI") != ""
}

// copilotHookInstalled reports whether Copilot CLI's user-level settings hold
// SlopCop's own push gate, with gate set, or its Stop hook.
func copilotHookInstalled(gate bool) bool {
	p := agenthooks.Find()["copilot"]
	if gate {
		return p.Gate
	}
	return p.Stop
}
