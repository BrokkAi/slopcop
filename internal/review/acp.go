package review

import (
	"context"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"time"

	acp "github.com/coder/acp-go-sdk"

	"github.com/BrokkAi/slopcop/internal/gitx"
	"github.com/BrokkAi/slopcop/internal/review/chatagent"
)

// reviewClient collects final agent text and permission failures across ACP callbacks.
type reviewClient struct {
	unsupportedClient
	mu              sync.Mutex
	text            strings.Builder
	permissionError error
	deniedEdit      string
	stderr          io.Writer
	// messageID names the message text belongs to, when the adapter names
	// messages.
	messageID string
	// toolSinceText records a tool update after the last message chunk, and
	// callSinceText a tool call started after it.
	toolSinceText, callSinceText bool
	// refuseAll refuses reads too, for an adapter that asks only about a read
	// outside the reviewer's workspace.
	refuseAll bool
	// violation is why a toolGuard stopped the reviewer.
	violation error
	// readRoot, when set, is the only directory ReadTextFile serves.
	readRoot string
	// onRead, when set, hears of each read served, before the reply goes out.
	onRead func(path string)
	// fence, when set, refuses a read or search that asks for permission on
	// a path outside the reviewed directories.
	fence *readFence
	// fenced counts the requests the fence refused.
	fenced int
	// tools, set with fence, names the tool each permission request is for.
	tools *toolNames
	// cost is the session's cost so far, from an adapter that reports it.
	cost *acp.Cost
	// costThisTurn is set once an update of the current turn brought cost.
	costThisTurn bool
	// spent is what SlopCop's own chat agent says its requests used so far.
	// It sends that as it goes because a prompt that fails returns no usage.
	spent *chatagent.UsageMeta
	// dshData is the data directory a dsh reviewer saves its sessions in,
	// and dshSpent what the saved session said it had used at dsh's last
	// usage update: a failed turn's only token report (dshusage.go).
	dshData  string
	dshSpent *acp.Usage
	// reads follows the tool calls, for the reviewer's coverage.
	reads readTracker
}

// ReadTextFile serves a read from readRoot for an adapter that reads through
// the client, so a path outside it is refused before anything is read.
func (c *reviewClient) ReadTextFile(ctx context.Context, p acp.ReadTextFileRequest) (acp.ReadTextFileResponse, error) {
	if c.readRoot == "" {
		return c.unsupportedClient.ReadTextFile(ctx, p)
	}
	r, err := readWorkspaceFile(c.readRoot, p)
	if err == nil && c.onRead != nil {
		c.onRead(p.Path)
	}
	if err == nil {
		c.mu.Lock()
		c.reads.served = append(c.reads.served, p.Path)
		c.mu.Unlock()
	}
	if errors.Is(err, errSnapshotUnreadable) {
		c.mu.Lock()
		if c.permissionError == nil {
			c.permissionError = err
		}
		c.mu.Unlock()
	}
	return r, err
}

// reply is the reviewer's final reply so far: none when it started a tool
// call after its last message, since text before a tool call is progress.
func (c *reviewClient) reply() string {
	if c.callSinceText {
		return ""
	}
	return strings.TrimSpace(c.text.String())
}

// SessionUpdate retains only the agent's last message after its last tool
// update, so the verdict is the reviewer's final reply and not progress notes
// sent before it. Messages are told apart by their ids.
//
// A tool update ends the message before it, unless that same named message
// goes on after the update: Codex streams updates for earlier calls, such as
// a background command's output or a subagent finishing, into the middle of
// its final reply, and resetting there kept only the reply's tail.
func (c *reviewClient) SessionUpdate(_ context.Context, n acp.SessionNotification) error {
	c.mu.Lock()
	defer c.mu.Unlock()
	u := n.Update
	if subagentCompletion(u) {
		// Codex reports a subagent finishing as a tool call of its own, and
		// may send it after the final reply. It is no call the reviewer made,
		// so it neither ends the message before it nor discards the reply.
		return nil
	}
	c.reads.observe(u)
	if u.ToolCall != nil || u.ToolCallUpdate != nil {
		c.toolSinceText = true
	}
	if u.ToolCall != nil {
		c.callSinceText = true
	}
	if u.UsageUpdate != nil {
		if u.UsageUpdate.Cost != nil {
			c.cost, c.costThisTurn = u.UsageUpdate.Cost, true
		}
		if m := chatagent.ReadUsageMeta(u.UsageUpdate.Meta); m != nil {
			c.spent = m
		}
		if c.dshData != "" {
			if spent := dshSessionUsage(c.dshData, n.SessionId); spent != nil {
				c.dshSpent = spent
			}
		}
	}
	if u.AgentMessageChunk != nil && u.AgentMessageChunk.Content.Text != nil {
		id := ""
		if u.AgentMessageChunk.MessageId != nil {
			id = *u.AgentMessageChunk.MessageId
		}
		// A new message replaces the one before it. Only the adapter can say
		// where a message starts; chunks without an id stay one message
		// until a tool update, so a reply is never cut short.
		resumed := id != "" && id == c.messageID
		if (id != "" && id != c.messageID) || (c.toolSinceText && !resumed) {
			c.text.Reset()
			c.messageID = id
		}
		c.toolSinceText, c.callSinceText = false, false
		c.text.WriteString(u.AgentMessageChunk.Content.Text.Text)
	}
	return nil
}

// codexSubagentCompleted prefixes the id of the tool call the Codex adapter
// sends when a subagent finishes.
const codexSubagentCompleted = "subagent-completed-"

// subagentCompletion reports whether an update is the Codex adapter's notice
// that a subagent finished, which the reviewer did not call.
func subagentCompletion(u acp.SessionUpdate) bool {
	switch {
	case u.ToolCall != nil:
		return strings.HasPrefix(string(u.ToolCall.ToolCallId), codexSubagentCompleted)
	case u.ToolCallUpdate != nil:
		return strings.HasPrefix(string(u.ToolCallUpdate.ToolCallId), codexSubagentCompleted)
	}
	return false
}

// declineOptionID is the Codex adapter's refusal that lets the turn go on
// ("No, continue without running it"). Its other refusal, "cancel", ends the
// turn, so a reviewer that asks to leave its sandbox would fail its review.
const declineOptionID = "decline"

// RequestPermission allows only file reading, searching, and thinking, and,
// behind a fence, only reads and searches inside the reviewed directories.
// Every other request is refused, preferring a refusal that keeps the turn
// going.
func (c *reviewClient) RequestPermission(_ context.Context, p acp.RequestPermissionRequest) (acp.RequestPermissionResponse, error) {
	readOutside := ""
	if c.fence != nil && p.ToolCall.Kind != nil && (*p.ToolCall.Kind == acp.ToolKindRead || *p.ToolCall.Kind == acp.ToolKindSearch) {
		readOutside = c.fence.outside(p.ToolCall, c.tools.of(p.ToolCall))
	}
	if !c.refuseAll && readOutside == "" && p.ToolCall.Kind != nil && (*p.ToolCall.Kind == acp.ToolKindRead || *p.ToolCall.Kind == acp.ToolKindSearch || *p.ToolCall.Kind == acp.ToolKindThink) {
		if id, ok := permissionOption(p.Options, "", acp.PermissionOptionKindAllowOnce, acp.PermissionOptionKindAllowAlways); ok {
			return selectedPermission(id), nil
		}
		err := fmt.Errorf("reviewer offered no allow permission option")
		c.mu.Lock()
		c.permissionError = err
		c.mu.Unlock()
		return acp.RequestPermissionResponse{}, err
	}
	c.mu.Lock()
	c.deniedEdit = deniedRequest(p.ToolCall)
	if readOutside != "" {
		c.fenced++
		c.deniedEdit += fmt.Sprintf(" (%q is outside the reviewed tree)", readOutside)
	}
	if c.stderr != nil {
		fmt.Fprintln(c.stderr, c.deniedEdit)
	}
	c.mu.Unlock()
	if id, ok := permissionOption(p.Options, declineOptionID, acp.PermissionOptionKindRejectOnce, acp.PermissionOptionKindRejectAlways); ok {
		return selectedPermission(id), nil
	}
	return acp.RequestPermissionResponse{Outcome: acp.RequestPermissionOutcome{Cancelled: &acp.RequestPermissionOutcomeCancelled{}}}, nil
}

// refusals is how many requests the fence has refused so far.
func (c *reviewClient) refusals() int {
	c.mu.Lock()
	defer c.mu.Unlock()
	return c.fenced
}

// permissionOption returns the option with the preferred id among the given
// kinds, else the first option of the earliest kind.
func permissionOption(options []acp.PermissionOption, preferred acp.PermissionOptionId, kinds ...acp.PermissionOptionKind) (acp.PermissionOptionId, bool) {
	if preferred != "" {
		for _, o := range options {
			if o.OptionId == preferred && slices.Contains(kinds, o.Kind) {
				return o.OptionId, true
			}
		}
	}
	for _, kind := range kinds {
		for _, o := range options {
			if o.Kind == kind {
				return o.OptionId, true
			}
		}
	}
	return "", false
}

func selectedPermission(id acp.PermissionOptionId) acp.RequestPermissionResponse {
	return acp.RequestPermissionResponse{Outcome: acp.RequestPermissionOutcome{Selected: &acp.RequestPermissionOutcomeSelected{OptionId: id}}}
}

// deniedRequest names a refused tool call, with its command when the adapter
// sent one, so the reviewer's error says what it tried to run.
func deniedRequest(call acp.ToolCallUpdate) string {
	kind := "missing"
	if call.Kind != nil {
		kind = string(*call.Kind)
	}
	title := ""
	if call.Title != nil {
		title = *call.Title
	}
	out := fmt.Sprintf("reviewer requested %s permission: %s", kind, title)
	if input, ok := call.RawInput.(map[string]any); ok {
		if command, ok := input["command"].(string); ok && command != "" && command != title {
			const limit = 200
			if len(command) > limit {
				command = command[:limit] + "..."
			}
			out += fmt.Sprintf(" (%q)", command)
		}
	}
	return out
}

// scrubEnvironment prevents nested session identity and service token leakage to reviewers.
func scrubEnvironment(env []string) []string {
	var out []string
	for _, v := range env {
		k, _, _ := strings.Cut(v, "=")
		switch k {
		case "CLAUDECODE", "CLAUDE_CODE_SESSION_ID", "CLAUDE_SESSION_ID", "CLAUDE_CODE_PROJECT_DIR_NAME", "CLAUDE_ENV_FILE", "CLAUDE_CODE_ENTRYPOINT", "CLAUDE_CODE_CHILD_SESSION", "CLAUDE_CODE_SESSION_ATTENDED", "CLAUDE_CODE_CHROME_MCP_ORG_DENIED", "CLAUDE_CODE_EVAL_INTERVIEW_SESSION", "CLAUDE_CODE_BRIDGE_SESSION_ID", "CLAUDE_PID", "CHECKPOINT_TRANSCRIPT", "CODEX_SESSION_ID", "CODEX_THREAD_ID", "CODEX_TOOL_CALL_ID", "SLOPCOP_TOKEN":
			continue
		}
		out = append(out, v)
	}
	return out
}

// reviewerEnvironment gives dsh an absolute data directory beside review logs.
func reviewerEnvironment(f Family, root, data string, env []string) []string {
	env = scrubEnvironment(env)
	// A chat provider's key goes only to its own agent: another adapter's
	// shell or repository-loaded code could otherwise read it.
	if !IsChatAdapter(string(f)) {
		env = slices.DeleteFunc(env, func(v string) bool {
			k, _, _ := strings.Cut(v, "=")
			return slices.Contains(chatagent.KeyEnvs(), k)
		})
	}
	if f != Flash {
		return env
	}
	for i, v := range env {
		k, x, _ := strings.Cut(v, "=")
		if k == "DSH_ACP_DATA_DIR" {
			if x == "" {
				x = data
			}
			if !filepath.IsAbs(x) {
				x = filepath.Join(root, x)
			}
			env[i] = k + "=" + x
			return env
		}
	}
	return append(env, "DSH_ACP_DATA_DIR="+data)
}

// withoutInstallScripts stops npx running install scripts of the adapter's
// package and its dependencies, which would run code from the registry before
// any reviewer restriction applies. npm reads its settings case-insensitively,
// so every spelling of the setting is replaced.
func withoutInstallScripts(env []string) []string {
	env = slices.DeleteFunc(slices.Clone(env), func(v string) bool {
		k, _, _ := strings.Cut(v, "=")
		return strings.EqualFold(k, "npm_config_ignore_scripts")
	})
	return append(env, "npm_config_ignore_scripts=true")
}

// runner owns an adapter process, its ACP session, and the per-reviewer timeout.
type runner struct {
	// parent is the check's context, which an interrupt cancels; ctx adds
	// the reviewer's own timeout and watchdog to it.
	parent          context.Context
	ctx             context.Context
	cancel          context.CancelFunc
	cmd             *exec.Cmd
	conn            *acp.ClientSideConnection
	client          *reviewClient
	stdin           io.WriteCloser
	updates, stderr *os.File
	exited          chan struct{}
	stopWatch       func() bool
	watchDone       chan struct{}
	result          Reviewer
	// canDelete records that the adapter advertised session/delete, and
	// canClose session/close, which Copilot offers instead.
	canDelete, canClose bool
	// tempDir, when set, is removed once the adapter has exited.
	tempDir string
	// workDir is the private directory the adapter process starts in.
	workDir string
	// copilot marks a Copilot CLI reviewer, whose errors can arrive as a
	// normal reply.
	copilot bool
	// verify, when set, says what the reviewer's reply did not cover.
	verify func() error
	// ollama, when set, bounds the turn of an Ollama reviewer.
	ollama *ollamaLimits
	// multiplier is Copilot's request multiplier of the reviewer's model.
	multiplier *float64
	// sessionMu guards session, which the timeout's kill reads.
	sessionMu sync.Mutex
	session   acp.SessionId
	cleanOnce sync.Once
	// cwd is the session's working directory.
	cwd string
	// changed are the files the reviewer is asked to review, for its coverage.
	// With changed nil the reviewer has none.
	changed []gitx.ChangedPath
	// stopWith cancels the reviewer with a cause, for its watchdog.
	stopWith context.CancelCauseFunc
	// meter tells the watchdog when the adapter last did review work.
	meter *progressMeter
	// sessionMeta, when set, is the _meta of the session/new request, for an
	// adapter that takes settings there.
	sessionMeta map[string]any
}

// cleanupTimeout bounds deleting a reviewer's session, so cleanup never
// holds up a review.
const cleanupTimeout = 2 * time.Second

// cleanup deletes the reviewer's session from the adapter's history, once.
// Each reviewer run, retry and probe is otherwise a saved thread in the
// user's agent app. Codex archives the thread (`codex unarchive <id>` brings
// it back) and Claude deletes it. Failure is ignored and noted in stderr.
// It waits at most cleanupTimeout: a request stuck behind a blocked write to
// the adapter must not hold up the kill that would unblock it.
func (s *runner) cleanup() {
	s.cleanOnce.Do(func() {
		done := make(chan struct{})
		go func() {
			defer close(done)
			s.deleteSession()
		}()
		select {
		case <-done:
		case <-time.After(cleanupTimeout):
		}
	})
}

// deleteSession sends session/delete when the adapter supports it, else
// session/close.
func (s *runner) deleteSession() {
	s.sessionMu.Lock()
	session := s.session
	s.sessionMu.Unlock()
	if session == "" || !s.canDelete && !s.canClose {
		return
	}
	select {
	case <-s.conn.Done():
		return
	default:
	}
	ctx, cancel := context.WithTimeout(context.Background(), cleanupTimeout)
	defer cancel()
	if !s.canDelete {
		if _, err := s.conn.CloseSession(ctx, acp.CloseSessionRequest{SessionId: session}); err != nil {
			fmt.Fprintf(s.stderr, "close session %s: %v\n", session, err)
		}
		return
	}
	if _, err := s.conn.UnstableDeleteSession(ctx, acp.UnstableDeleteSessionRequest{SessionId: session}); err != nil {
		fmt.Fprintf(s.stderr, "delete session %s: %v\n", session, err)
	}
}

// startError keeps a setup timeout recognizable as one: the ACP SDK reports
// a canceled request as its own error, which does not wrap the context's.
func startError(ctx context.Context, err error) error {
	if ctxErr := context.Cause(ctx); ctxErr != nil && !errors.Is(err, ctxErr) {
		return fmt.Errorf("%w: %v", ctxErr, err)
	}
	return err
}

// runnerOptions restrict a reviewer beyond the default permission policy.
type runnerOptions struct {
	// guard watches the adapter's messages and stops it on a forbidden tool.
	guard *toolGuard
	// refuseAll refuses every permission request, reads included.
	refuseAll bool
	// environment, when set, adjusts the adapter's environment.
	environment func([]string) []string
	// verify, when set, says what a reviewer's reply did not cover. It fails
	// an approval and marks a reply with findings.
	verify func() error
	// dir, when set, is the adapter's working directory.
	dir string
	// readRoot, when set, makes the client serve file reads from it. Writes
	// are advertised too, since Grok uses client files only with both, and
	// are always refused.
	readRoot string
	// onRead, when set, hears of each read the client served.
	onRead func(path string)
	// readDirs, when set, are the only directories a read or search that
	// asks for permission may touch; the first is the session's cwd.
	readDirs []string
	// installScripts lets npx run the adapter's install scripts, for a
	// package that needs one to unpack its binary.
	installScripts bool
}

// startRunnerWith launches an adapter under opts and initializes its ACP
// connection; root is the repository under review. Adapters start at the same
// time, except that two adapters of the same npx package wait for each other
// from launch to their initialize reply, so a first-run install never
// overlaps itself.
func startRunnerWith(ctx context.Context, root string, argv []string, f Family, name, dir string, timeout time.Duration, opts runnerOptions) (*runner, error) {
	// The wait for another install comes before the reviewer's timeout starts,
	// so an install that takes minutes does not use up this reviewer's time.
	installed, err := enterInstall(ctx, argv)
	if err != nil {
		return nil, err
	}
	defer installed()
	s := &runner{result: Reviewer{Name: name, Family: f, Log: filepath.Join(dir, name+".jsonl")}, exited: make(chan struct{}), verify: opts.verify}
	// The watchdog stops the reviewer with its reason as the cause, which a
	// setup step that fails on the cancellation reports.
	stopped, stop := context.WithCancelCause(ctx)
	timed, cancelTimed := context.WithTimeout(stopped, timeout)
	s.parent, s.ctx, s.stopWith = ctx, timed, stop
	s.cancel = func() { cancelTimed(); stop(nil) }
	started := wallNow()
	s.updates, err = os.OpenFile(s.result.Log, os.O_CREATE|os.O_EXCL|os.O_WRONLY, 0600)
	if err != nil {
		s.cancel()
		return nil, err
	}
	s.stderr, err = os.OpenFile(filepath.Join(dir, name+".stderr.log"), os.O_CREATE|os.O_EXCL|os.O_WRONLY, 0600)
	if err != nil {
		s.updates.Close()
		s.cancel()
		return nil, err
	}
	path, err := exec.LookPath(argv[0])
	if err != nil {
		s.closeFiles()
		s.cancel()
		return nil, err
	}
	s.workDir, err = adapterWorkDir(root)
	if err != nil {
		s.closeFiles()
		s.cancel()
		return nil, fmt.Errorf("prepare the reviewer's working directory: %w", err)
	}
	if err = protectCommand(path); err != nil {
		s.closeFiles()
		s.cancel()
		return nil, fmt.Errorf("protect the reviewer's command: %w", err)
	}
	s.cmd = exec.Command(path, argv[1:]...)
	// The adapter starts in its private directory; the session still gets the
	// repository as its cwd.
	s.cmd.Dir = s.workDir
	if opts.dir != "" {
		s.cmd.Dir = opts.dir
	}
	s.cmd.Env = reviewerEnvironment(f, root, filepath.Join(dir, name+"-data"), os.Environ())
	if opts.environment != nil {
		s.cmd.Env = opts.environment(s.cmd.Env)
	}
	if filepath.Base(argv[0]) == "npx" && !opts.installScripts {
		s.cmd.Env = withoutInstallScripts(s.cmd.Env)
	}
	configureProcess(s.cmd)
	s.cmd.Stderr = s.stderr
	s.stdin, err = s.cmd.StdinPipe()
	if err != nil {
		s.closeFiles()
		s.cancel()
		return nil, err
	}
	stdout, err := s.cmd.StdoutPipe()
	if err != nil {
		s.stdin.Close()
		s.closeFiles()
		s.cancel()
		return nil, err
	}
	if err = s.cmd.Start(); err != nil {
		s.stdin.Close()
		stdout.Close()
		s.closeFiles()
		s.cancel()
		return nil, err
	}
	go func() { _ = s.cmd.Wait(); close(s.exited) }()
	s.client = &reviewClient{stderr: s.stderr, refuseAll: opts.refuseAll, readRoot: opts.readRoot, onRead: opts.onRead}
	if f == Flash {
		s.client.dshData = dshDataDir(s.cmd.Env)
	}
	if len(opts.readDirs) > 0 {
		s.client.fence = newReadFence(opts.readDirs...)
		s.client.tools = &toolNames{}
	}
	// The guard sees each message before the connection handles it, so a
	// violation is recorded before the turn can be reported as finished.
	var incoming io.Reader = io.TeeReader(stdout, s.updates)
	// The watchdog reads the clock by the wall, so a reviewer stuck in its
	// adapter's reconnect loop, or one the computer slept through, is
	// stopped with a reason instead of holding the check for hours.
	meter := newProgressMeter(started)
	s.meter = meter
	incoming = io.TeeReader(incoming, meter)
	if s.client.tools != nil {
		incoming = io.TeeReader(incoming, s.client.tools)
	}
	if opts.guard != nil {
		opts.guard.trip = s.violate
		incoming = io.TeeReader(incoming, opts.guard)
	}
	// The SDK starts reading as soon as the connection exists and does not
	// synchronize its logger, so the first read waits until the logger is set.
	loggerSet := make(chan struct{})
	s.conn = acp.NewClientSideConnection(s.client, s.stdin, gatedReader{Reader: incoming, open: loggerSet})
	s.conn.SetLogger(slog.New(slog.NewTextHandler(s.stderr, nil)))
	close(loggerSet)
	// On a timeout or interrupt, delete the session while the adapter still
	// runs, then kill it.
	s.watchDone = make(chan struct{})
	s.stopWatch = context.AfterFunc(s.ctx, func() {
		defer close(s.watchDone)
		s.cleanup()
		killProcessTree(s.cmd)
	})
	go s.watchProgress(meter, started, timeout)
	capabilities := acp.ClientCapabilities{}
	if opts.readRoot != "" {
		capabilities.Fs = acp.FileSystemCapabilities{ReadTextFile: true, WriteTextFile: true}
	}
	initialized, err := s.conn.Initialize(s.ctx, acp.InitializeRequest{ProtocolVersion: acp.ProtocolVersionNumber, ClientCapabilities: capabilities})
	if err != nil {
		// The deferred release lets the next adapter of the package in only
		// once this one, which may still be installing, has stopped.
		s.stop()
		return nil, fmt.Errorf("initialize: %w", startError(s.ctx, err))
	}
	// An adapter that answers is installed; another of its package may start.
	installed()
	s.canDelete = initialized.AgentCapabilities.SessionCapabilities.Delete != nil
	s.canClose = initialized.AgentCapabilities.SessionCapabilities.Close != nil
	return s, nil
}

// gatedReader holds every read until open is closed.
type gatedReader struct {
	io.Reader
	open <-chan struct{}
}

func (g gatedReader) Read(p []byte) (int, error) {
	<-g.open
	return g.Reader.Read(p)
}

// adapterWorkDir creates the private directory an adapter process starts in.
// npm reads .npmrc and node_modules from its working directory and the
// directories above it, joins a parent package.json that lists it as a
// workspace, and puts each parent's node_modules/.bin on the adapter's PATH.
// So neither the repository under review nor a shared directory such as /tmp
// may be above it. Its own package.json stops npm's search for a project.
func adapterWorkDir(root string) (string, error) {
	cache, err := os.UserCacheDir()
	if err != nil {
		return "", err
	}
	// The parent checks below need the whole path up to the root.
	if !filepath.IsAbs(cache) {
		return "", fmt.Errorf("the user cache directory %s is a relative path; point XDG_CACHE_HOME (HOME on macOS, LocalAppData on Windows) at an absolute one", cache)
	}
	base := filepath.Join(cache, "slopcop", "adapters")
	// A new directory would be open to an inherited grant before it could be
	// checked, so the closest existing parent is checked first.
	existing, err := nearestExisting(base)
	if err != nil {
		return "", err
	}
	if err = refuseInheritingDirectory(existing); err != nil {
		return "", err
	}
	if err = os.MkdirAll(base, 0700); err != nil {
		return "", err
	}
	resolved, err := filepath.EvalSymlinks(base)
	if err != nil {
		return "", err
	}
	// The path as written is checked too: a symbolic link planted under a
	// shared directory could resolve to somewhere that looks private.
	paths := slices.Compact([]string{base, resolved})
	for _, p := range paths {
		if err = refuseInsideRepository(root, p); err != nil {
			return "", err
		}
	}
	for _, p := range paths {
		if err = protectParents(p); err != nil {
			return "", err
		}
	}
	if err = refuseInheritingDirectory(resolved); err != nil {
		return "", err
	}
	dir, err := os.MkdirTemp(resolved, "run-")
	if err != nil {
		return "", err
	}
	// A parent can hold a grant that applies only to what is created in it, so
	// the directory is checked before anything is written there.
	manifest := filepath.Join(dir, "package.json")
	err = refuseInheritedAccess(dir, resolved)
	if err == nil {
		err = createEmptyManifest(manifest)
	}
	if err == nil {
		err = refuseInheritedAccess(manifest, resolved)
	}
	if err != nil {
		_ = os.RemoveAll(dir)
		return "", err
	}
	return dir, nil
}

// nearestExisting returns path or its closest parent that exists.
func nearestExisting(path string) (string, error) {
	for {
		_, err := os.Stat(path)
		if err == nil {
			return path, nil
		}
		parent := filepath.Dir(path)
		if !errors.Is(err, os.ErrNotExist) || parent == path {
			return "", err
		}
		path = parent
	}
}

// refuseInheritingDirectory fails when what is created in dir would get write
// access for other users.
func refuseInheritingDirectory(dir string) error {
	inherits, err := passesWriteToNewEntries(dir)
	if err == nil && inherits {
		return fmt.Errorf("the reviewer's working directory inherits write access for other users from %s; remove it from that directory's access list", dir)
	}
	return err
}

// refuseSharedNodeModules fails when another account can change the
// node_modules or node_modules/.bin in dir, which npm puts on the adapter's
// PATH. A symbolic link is judged by what it points to.
func refuseSharedNodeModules(dir string) error {
	for _, rel := range []string{"node_modules", filepath.Join("node_modules", ".bin")} {
		entry := filepath.Join(dir, rel)
		if _, err := os.Lstat(entry); errors.Is(err, os.ErrNotExist) {
			return nil
		} else if err != nil {
			return err
		}
		target, err := filepath.EvalSymlinks(entry)
		if err != nil {
			return err
		}
		shared, err := writableByOthers(target)
		if err != nil {
			return err
		}
		if shared {
			return fmt.Errorf("%s can be changed by another account, which could change what the reviewer runs; remove it or restrict its access", entry)
		}
	}
	return nil
}

// refuseInheritedAccess fails when other users can write to path, a new entry
// below parent.
func refuseInheritedAccess(path, parent string) error {
	shared, err := writableByOthers(path)
	if err == nil && shared {
		return fmt.Errorf("the reviewer's working directory inherits write access for other users at %s; remove it from the access list of %s", path, parent)
	}
	return err
}

// createEmptyManifest writes an empty package.json, failing rather than
// following anything already at path.
func createEmptyManifest(path string) error {
	f, err := os.OpenFile(path, os.O_WRONLY|os.O_CREATE|os.O_EXCL, 0600)
	if err != nil {
		return err
	}
	_, err = f.WriteString("{}\n")
	if closeErr := f.Close(); err == nil {
		err = closeErr
	}
	return err
}

// refuseInsideRepository refuses a directory below the repository under
// review. It runs before protectParents, which can create a folder.
func refuseInsideRepository(root, dir string) error {
	repo, err := os.Stat(root)
	if err != nil {
		return err
	}
	for p := dir; ; p = filepath.Dir(p) {
		info, err := os.Stat(p)
		if err != nil {
			return err
		}
		// Paths can differ in case on a case-insensitive filesystem.
		if os.SameFile(info, repo) {
			return fmt.Errorf("the user cache directory %s is inside the repository under review; point XDG_CACHE_HOME (HOME on macOS, LocalAppData on Windows) outside it", dir)
		}
		if filepath.Dir(p) == p {
			return nil
		}
	}
}

// protectParents refuses a directory below one other users can write to, and
// makes sure they cannot add a node_modules folder to any directory above it.
func protectParents(dir string) error {
	for p := dir; ; p = filepath.Dir(p) {
		shared, err := protectParent(p)
		if err != nil {
			return err
		}
		if shared {
			return fmt.Errorf("the user cache directory %s is below %s, which other users can write to; point XDG_CACHE_HOME (HOME on macOS, LocalAppData on Windows) at a private directory", dir, p)
		}
		if err = refuseSharedNodeModules(p); err != nil {
			return err
		}
		if filepath.Dir(p) == p {
			return nil
		}
	}
}

// closeFiles closes the reviewer's logs and removes its working directory.
func (s *runner) closeFiles() {
	if s.updates != nil {
		s.updates.Close()
	}
	if s.stderr != nil {
		s.stderr.Close()
	}
	if s.workDir != "" {
		_ = os.RemoveAll(s.workDir)
	}
}
func (s *runner) stop() {
	if s.stopWatch() {
		s.cleanup()
	} else {
		// The timeout fired: let it delete the session before the kill.
		<-s.watchDone
	}
	s.cancel()
	killProcessTree(s.cmd)
	s.stdin.Close()
	<-s.exited
	<-s.conn.Done()
	s.closeFiles()
	if s.tempDir != "" {
		_ = os.RemoveAll(s.tempDir)
	}
}

// violate records why the reviewer must stop and ends it; the timeout's
// watcher then kills the adapter.
func (s *runner) violate(err error) {
	s.client.mu.Lock()
	if s.client.violation == nil {
		s.client.violation = err
	}
	s.client.mu.Unlock()
	s.cancel()
}

// setSession records the open session, which cleanup deletes or closes, and
// its working directory.
func (s *runner) setSession(id acp.SessionId, cwd string) {
	s.sessionMu.Lock()
	s.session, s.cwd = id, cwd
	s.sessionMu.Unlock()
}

// prepare opens the reviewer's session and selects its model, effort and
// mode. The model is pin when one is set in review.models, else the newest of
// the family the adapter lists.
func (s *runner) prepare(root, pin string, efforts ...string) error {
	session, err := s.conn.NewSession(s.ctx, acp.NewSessionRequest{Cwd: root, McpServers: []acp.McpServer{}, Meta: s.sessionMeta})
	if err != nil {
		return fmt.Errorf("session/new: %w", err)
	}
	s.setSession(session.SessionId, root)
	modelOpt := configOption(session.ConfigOptions, "model")
	want := effectiveEffort(slotEffort(efforts, 0))
	model, switchTo, err := pickModel(s.result.Family, pin, s.result.Adapter, modelOpt)
	if err != nil {
		return err
	}
	var response acp.SetSessionConfigOptionResponse
	if switchTo {
		response, err = s.conn.SetSessionConfigOption(s.ctx, acp.SetSessionConfigOptionRequest{ValueId: &acp.SetSessionConfigOptionValueId{SessionId: session.SessionId, ConfigId: modelOpt.Id, Value: acp.SessionConfigValueId(model)}})
		if err != nil {
			if pin != "" {
				return fmt.Errorf("select model %s (pinned in review.models.%s): %w", pin, s.result.Family, err)
			}
			return fmt.Errorf("select model: %w", err)
		}
	}
	s.result.Model = model
	s.result.ModelVersion = aliasVersion(model, choices(modelOpt))
	effortOptions := response.ConfigOptions
	if len(effortOptions) == 0 {
		effortOptions = session.ConfigOptions
	}
	// Codex offers no effort option for a pinned model it no longer lists:
	// the session started at the effort codexEnvironment set with the model.
	if pin != "" && s.result.Adapter == codexAdapter && configOption(effortOptions, "effort") == nil {
		s.result.Effort = want
	} else if s.result.Family != Kimi || want != "none" {
		effort := configOption(effortOptions, "effort")
		if effort == nil {
			return fmt.Errorf("%w: %s effort unavailable (no effort option)", errEffort, want)
		}
		found := false
		for _, v := range choices(effort) {
			if string(v.Value) == want {
				found = true
			}
		}
		if !found {
			return fmt.Errorf("%w: %s effort unavailable", errEffort, want)
		}
		response, err = s.conn.SetSessionConfigOption(s.ctx, acp.SetSessionConfigOptionRequest{ValueId: &acp.SetSessionConfigOptionValueId{SessionId: session.SessionId, ConfigId: effort.Id, Value: acp.SessionConfigValueId(want)}})
		if err != nil {
			return fmt.Errorf("%w: select %s effort: %v", errEffort, want, err)
		}
	}
	s.result.Effort = want
	modeOptions := response.ConfigOptions
	key, value := reviewerMode(s.result.Family)
	if key == "" {
		return nil
	}
	option := configOption(modeOptions, key)
	if option == nil {
		option = configOption(effortOptions, key)
	}
	if option == nil {
		option = configOption(session.ConfigOptions, key)
	}
	// The adapter's default mode may let the reviewer edit files or run
	// commands without asking, so a reviewer that cannot be put in its
	// restrictive mode does not run.
	if !hasChoice(option, value) {
		return fmt.Errorf("adapter offers no %s=%s option, so the reviewer cannot be restricted; update the adapter", key, value)
	}
	_, err = s.conn.SetSessionConfigOption(s.ctx, acp.SetSessionConfigOptionRequest{ValueId: &acp.SetSessionConfigOptionValueId{SessionId: session.SessionId, ConfigId: option.Id, Value: acp.SessionConfigValueId(value)}})
	if err != nil {
		return fmt.Errorf("select %s=%s: %w", key, value, err)
	}
	return nil
}

// reviewedFiles says where the reviewer finds the changed files: in the export
// in its workspace, or, for a chat adapter, at paths that start at the root.
func (s *runner) reviewedFiles() reviewedFiles {
	files := reviewedFiles{changed: s.changed, cwd: s.cwd, repo: s.cwd}
	if !IsChatAdapter(s.result.Adapter) {
		files.repo, files.patchesDir = filepath.Join(s.cwd, antigravityRepoDir), s.cwd
	}
	return files
}

// newTurn forgets the reply so far, before another prompt goes out in the
// same session, so that prompt's reply is read alone.
func (c *reviewClient) newTurn() {
	c.mu.Lock()
	defer c.mu.Unlock()
	c.text.Reset()
	c.messageID = ""
	c.toolSinceText, c.callSinceText = false, false
	c.costThisTurn = false
	c.reads.turn++
}

// turn sends one prompt in the reviewer's session. It returns the reply, what
// the turn used, and why the turn is not a reply, if it is not.
func (s *runner) turn(prompt string) (string, *Usage, error) {
	// Inactivity counts from the prompt: a prepared reviewer may have waited
	// for other reviewers' adapters to start, which is not its own.
	if s.meter != nil {
		s.meter.arm()
	}
	s.client.mu.Lock()
	dshBefore := s.client.dshSpent
	s.client.mu.Unlock()
	r, err := s.conn.Prompt(s.ctx, acp.PromptRequest{SessionId: s.session, Prompt: []acp.ContentBlock{acp.TextBlock(prompt)}})
	if err == nil && r.StopReason != acp.StopReasonEndTurn {
		err = fmt.Errorf("incomplete turn: %s", r.StopReason)
	}
	if s.ollama != nil {
		err = s.ollama.finish(err, r.Usage)
	}
	s.client.mu.Lock()
	defer s.client.mu.Unlock()
	reported, partial := r.Usage, false
	if m := s.client.spent; m != nil {
		if reported == nil {
			reported = m.Usage
		}
		partial = m.Partial
	}
	// dsh reports usage only with a finished turn. A failed one counts what
	// its saved session gained, which leaves out the call it failed in.
	if reported == nil {
		if u := usageSince(s.client.dshSpent, dshBefore); u != nil {
			reported, partial = u, true
		}
	}
	// The cost is the session's so far. One that no update of this turn
	// brought is an earlier turn's: it does not cover this one, so the turn
	// has none, and the sum of the two is marked partial.
	cost := s.client.cost
	if !s.client.costThisTurn {
		cost = nil
	}
	usage := turnUsage(reported, cost, s.multiplier)
	// OpenCode reports the turn's last model call, not the turn.
	usage.Partial = partial || s.ollama != nil && r.Usage != nil
	text := s.client.reply()
	// Some adapters end the turn normally with their own connection error
	// as the reply. That is a failed reviewer, not a finding.
	if err == nil && connectionReply(text) {
		err = fmt.Errorf("the adapter could not reach its provider and replied with its error instead of a review: %s", text)
	}
	if err == nil && s.copilot && copilotErrorReply(text) {
		err = fmt.Errorf("Copilot ended the turn with its own error instead of a review: %s", text)
	}
	return text, usage, err
}

// lookAgain sends the second pass after a first reply that is a verdict, and
// adds the findings it reports to that reply. A second pass that does not
// finish leaves the first reply as the reviewer's review, as it was before
// reviewers looked twice, and says so. It reports whether the pass was sent.
func (s *runner) lookAgain(second string) bool {
	s.client.mu.Lock()
	sound := s.client.permissionError == nil && s.client.violation == nil
	s.client.mu.Unlock()
	if !sound || s.ctx.Err() != nil || !hasVerdict(s.result.Text) {
		return false
	}
	s.client.newTurn()
	text, usage, err := s.ask(second)
	s.result.Usage = s.result.Usage.then(usage)
	if err == nil && text == "" {
		err = errors.New("the reviewer gave no reply")
	}
	if err != nil {
		// A stopped reviewer's turn ends with the cancellation; say why it
		// was stopped instead.
		if cause := context.Cause(s.ctx); cause != nil {
			err = cause
		}
		s.result.SecondPass = &SecondPass{Error: err.Error()}
		return true
	}
	// A second reply that explains itself and ends in the clean reply is no
	// verdict either: the pass did not finish, so the first reply stands and
	// the report says so, without turning the prose into a finding or
	// dropping it unseen. Its text stays in the record.
	if proseBeforeClean(text) {
		s.result.SecondPass = &SecondPass{Text: text, Error: errProseBeforeClean.Error()}
		return true
	}
	s.result.SecondPass = &SecondPass{Text: text}
	s.result.Text = joinPasses(s.result.Text, passAdds(text))
	return true
}

// prompt sends the review prompt and returns the reviewer's result. second,
// when set, is sent after the first reply, in the same session.
func (s *runner) prompt(prompt, second string) (Reviewer, error) {
	defer s.stop()
	var err error
	s.result.Text, s.result.Usage, err = s.ask(prompt)
	looked := err == nil && second != "" && s.lookAgain(second)
	s.client.mu.Lock()
	if s.changed != nil {
		s.result.Coverage = s.client.reads.coverage(s.reviewedFiles())
	}
	if err == nil && s.verify != nil {
		if unread := s.verify(); unread != nil {
			if s.result.Text == CleanReply {
				err = unread
			} else {
				s.result.UnreadChange = unread.Error()
				s.result.Warning = unread.Error()
			}
		}
	}
	if s.client.permissionError != nil {
		err = s.client.permissionError
	}
	denied := s.client.deniedEdit
	// Antigravity ends its turn with no reply when a request is refused.
	if err == nil && s.client.refuseAll && denied != "" && s.result.Text == "" {
		err = errors.New("the reviewer's turn ended when a tool request was refused")
	}
	violation := s.client.violation
	s.client.mu.Unlock()
	// A reviewer that its own timeout or watchdog stopped during the second
	// pass has given its review: the first reply. One stopped because the
	// check was canceled or interrupted has not, since the check is over,
	// and neither has one stopped for what it tried to do.
	excused := looked && s.parent != nil && s.parent.Err() == nil
	if excused && (errors.Is(violation, errNoProgress) || errors.Is(violation, context.DeadlineExceeded)) {
		violation = nil
	}
	if s.ctx.Err() != nil && !excused {
		err = s.ctx.Err()
	}
	if violation != nil {
		err = violation
	}
	if err != nil {
		s.result.Error = err.Error()
		if denied != "" {
			s.result.Error += "; " + denied
		}
	}
	s.result.Status = parseVerdict(s.result)
	return s.result, err
}
