package cli

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"strings"
	"sync"
	"time"

	"github.com/BrokkAi/slopcop/internal/config"
	"github.com/BrokkAi/slopcop/internal/report"
	"github.com/BrokkAi/slopcop/internal/service"
	"github.com/spf13/cobra"
)

// An audit sends several billed checks, so by default it stops after this
// many and names the slices left; it runs a few at a time so one audit does
// not crowd the workspace's other checks.
const (
	auditDefaultChecks   = 8
	auditDefaultParallel = 2
	auditMaxParallel     = 4
)

// An audit sends at most auditRequestLimit requests, checks and asks for
// their results together, in any auditRequestWindow. A free workspace's login
// may send 60 in 5 minutes; the rest is left for the login's other checks.
const (
	auditRequestLimit  = 50
	auditRequestWindow = 5 * time.Minute
)

const auditLong = `Audit code that is already in the repository, not only a change.

A check reports findings on the lines a change writes. An audit names files
instead: each is checked as it stands, and every line counts as written, so
its findings are listed as new. Use it once, when an existing codebase starts
using SlopCop; after that, checks cover each change as it is made.

The files are split into slices that each fit one hosted check, along the
module map in .slopcop/audit-modules.json when there is one and along
directories otherwise. Every slice is one check, from the workspace's free
checks first. --plan prints the slices and, for the login's own workspace,
what they would cost, and sends nothing. Paths the repository's .bifrostignore files and
[check] exclude leave out are not audited, and neither are binary, generated
or very large files.

With no path, the whole repository is audited. Paths are relative to the
repository root. An audit never approves a tree for push and runs no local
review.`

type auditOptions struct {
	check     checkOptions
	planOnly  bool
	slices    []string
	rest      bool
	maxBytes  int64
	maxFiles  int
	maxChecks int
	parallel  int
	modules   string
	exclude   []string
}

func newAuditCommand(serviceURL *string, version string) *cobra.Command {
	opts := &auditOptions{}
	command := &cobra.Command{
		Use:   "audit [path...]",
		Short: "Check existing code, split into check-sized slices",
		Long:  auditLong,
		RunE: func(cmd *cobra.Command, args []string) error {
			return runAudit(cmd, opts, args, *serviceURL, version)
		},
	}
	flags := command.Flags()
	flags.StringVar(&opts.check.root, "root", ".", "repository path to audit")
	flags.BoolVar(&opts.planOnly, "plan", false, "print the slices the audit would send, and send nothing")
	flags.StringArrayVar(&opts.slices, "slice", nil, "run only this slice of the plan, by name (repeatable)")
	flags.BoolVar(&opts.rest, "rest", false, "send the slices no earlier run sent, in plan order, up to --max-checks")
	flags.IntVar(&opts.maxChecks, "max-checks", auditDefaultChecks, "send at most this many checks, then name the slices left")
	flags.IntVar(&opts.parallel, "parallel", auditDefaultParallel, "how many checks to run at once (at most 4)")
	flags.Int64Var(&opts.maxBytes, "max-bytes", auditDefaultMaxBytes, "most source bytes in one slice (the service's limit is 4 MiB)")
	flags.IntVar(&opts.maxFiles, "max-files", auditDefaultMaxFiles, "most files in one slice (the service's limit is 2,000)")
	flags.StringVar(&opts.modules, "modules", "", "module map to slice along (default: "+auditModulesPath+" when the repository has one)")
	flags.StringArrayVar(&opts.exclude, "exclude", nil, "gitignore-style pattern to leave out of this audit only (repeatable); [check] exclude in .slopcop/config.toml leaves paths out of every check")
	flags.StringVar(&opts.check.base, "base", "", "branch or revision the working tree started from (default: as for a check)")
	flags.StringVar(&opts.check.baseExact, "base-exact", "", "exact base commit or revision, used without taking a merge base")
	flags.StringVar(&opts.check.format, "format", "human", "report format: human or json")
	flags.StringVar(&opts.check.failOn, "fail-on", "never", "exit 1 when a finding is at or above this level: never, finding, note, warning, or error")
	flags.StringVar(&opts.check.certainty, "certainty", certaintyDefinite, "which findings to report: definite (proven at their location) or all (also possible and heuristic ones)")
	flags.StringArrayVar(&opts.check.policyIDs, "policy-id", nil, "built-in policy ID (repeatable)")
	flags.StringArrayVar(&opts.check.policyPacks, "policy-pack", nil, "policy pack (repeatable)")
	flags.StringArrayVar(&opts.check.policyCategories, "policy-category", nil, "policy category (repeatable)")
	flags.StringArrayVar(&opts.check.policies, "policy", nil, "repository-relative .rqlp policy file to evaluate (repeatable)")
	flags.BoolVar(&opts.check.noDiscovery, "no-policy-discovery", false, "do not include .slopcop/policies rules automatically")
	flags.BoolVar(&opts.check.verbose, "verbose", false, "list every file of each slice, and print each request to stderr")
	flags.DurationVar(&opts.check.timeout, "timeout", 20*time.Minute, "how long to wait for each check; one still running then counts as pending")
	addWorkspaceFlag(command, false, &opts.check.workspace)
	return command
}

// auditSliceResult is one slice of a finished audit.
type auditSliceResult struct {
	Name    string           `json:"name"`
	Modules []auditModuleRef `json:"modules,omitempty"`
	Files   int              `json:"files"`
	Bytes   int64            `json:"bytes"`
	Exit    int              `json:"exit"`
	Status  string           `json:"status"`
	// Report is the slice's check report, as `slopcop check --format json`
	// prints one.
	Report json.RawMessage `json:"report"`
}

// auditSummary counts an audit's slices by how they ended.
type auditSummary struct {
	// Checks is how many checks this run sent; Planned how many the whole
	// audit takes.
	Checks      int `json:"checks"`
	Planned     int `json:"planned"`
	NewFindings int `json:"newFindings"`
	// Incomplete, Failed and Pending count the slices that did not answer in
	// full. Never call the audit clean while any is above zero.
	Incomplete int `json:"incomplete"`
	Failed     int `json:"failed"`
	Pending    int `json:"pending"`
	// NotStarted counts the pending slices the service rate-limited until
	// the wait ran out: they never started, so send them again with --slice.
	NotStarted int `json:"notStarted"`
}

// auditScope says what the audit covers and what it leaves out, so a clean
// result is never read as covering files that were not sent.
type auditScope struct {
	// Files and Bytes are what the whole plan audits.
	Files int   `json:"files"`
	Bytes int64 `json:"bytes"`
	// ExcludedFiles counts what .bifrostignore, [check] exclude and
	// --exclude leave out.
	ExcludedFiles int `json:"excludedFiles"`
	// SkippedFiles counts the binary, generated, large and config files left
	// out; Skipped names the largest.
	SkippedFiles int            `json:"skippedFiles"`
	Skipped      []auditSkipped `json:"skipped,omitempty"`
}

func auditScopeOf(plan *auditPlan) auditScope {
	return auditScope{Files: plan.Files, Bytes: plan.Bytes, ExcludedFiles: plan.ExcludedFiles,
		SkippedFiles: plan.SkippedFiles, Skipped: plan.Skipped}
}

// auditReport is `slopcop audit --format json`.
type auditReport struct {
	Status string `json:"status"`
	Base   string `json:"base"`
	// Workspace is the workspace the checks were billed to.
	Workspace *auditWorkspace    `json:"workspace,omitempty"`
	Scope     auditScope         `json:"scope"`
	Summary   auditSummary       `json:"summary"`
	Slices    []auditSliceResult `json:"slices"`
	// Remaining names the slices of the plan no run has sent yet, for
	// --slice. SentEarlier names those this run did not send because an
	// earlier run of the same plan did.
	Remaining   []string `json:"remaining"`
	SentEarlier []string `json:"sentEarlier"`
}

// auditStatusNothingSent is the status of a --rest run that found every
// slice sent by earlier runs. It says nothing of their results.
const auditStatusNothingSent = "nothing_sent"

// auditWhoamiTimeout bounds the one request that learns the workspace's
// name. The audit goes on without the name when it runs out.
const auditWhoamiTimeout = 10 * time.Second

// resolveAuditWorkspace names the workspace an audit bills. It asks the
// service only when ask is set and there is a login to ask with; otherwise
// it says what the checkout's mapping, --workspace or the environment says.
func resolveAuditWorkspace(ctx context.Context, client *service.Client, choice workspaceChoice, ask bool) *auditWorkspace {
	workspace := &auditWorkspace{Name: choice.Name, Source: choice.Source}
	switch {
	case client != nil && client.Workspace != "":
		workspace.ID = client.Workspace
	case choice.Source == sourceMapping || uuidPattern.MatchString(choice.Value):
		workspace.ID = choice.Value
	case choice.Value != "":
		// A name given by --workspace or $SLOPCOP_WORKSPACE.
		workspace.Name = choice.Value
	}
	if !ask || client == nil || client.Token == "" {
		return workspace
	}
	whoami, err := client.BestEffort(auditWhoamiTimeout).Whoami(ctx)
	if err != nil {
		return workspace
	}
	if found, err := chosenWorkspace(whoami, choice); err == nil {
		workspace.ID, workspace.Name = found.ID, found.Name
		// The service reports credits for the login's own workspace only.
		if found.ID == whoami.Workspace.ID {
			workspace.Credits, workspace.Changes = whoami.Credits, whoami.Changes
		}
	}
	return workspace
}

// auditCostText says what checks of an audit cost the workspace, after a
// space: free checks come first and an audit usually fits in them, so it
// costs nothing. Empty when the service did not say.
//
// Where the service prices by reviewed change it says that instead: largest
// is the most bytes one of the checks sends, which bounds what the audit's
// change is sized by.
func auditCostText(checks int, largest int64, workspace *auditWorkspace) string {
	if checks <= 0 || workspace == nil {
		return ""
	}
	if workspace.Changes != nil {
		return auditChangesText(checks, largest, workspace.Changes)
	}
	if workspace.Credits == nil {
		return ""
	}
	credits := workspace.Credits
	free := max(credits.FreeChecksLeft, 0)
	resets := credits.ResetsAt
	if len(resets) >= 10 {
		resets = resets[:10]
	}
	if int64(checks) <= free {
		return fmt.Sprintf(" The workspace has %d of its %d free checks left this %s, until %s, so %s cost nothing.",
			free, credits.FreeChecksPerPeriod, credits.Period, resets, plural(checks, "check"))
	}
	paid := int64(checks) - free
	return fmt.Sprintf(" The workspace has %s left this %s, until %s; the other %s cost %g credits each, %g in all, from %g credits available.",
		plural(int(free), "free check"), credits.Period, resets, plural(int(paid), "check"),
		credits.CheckPriceCredits, credits.CheckPriceCredits*float64(paid), credits.AvailableCredits)
}

// The rules of the published per-change price list that an audit's estimate
// reads. The service keeps the price list and may publish a new version, so
// the estimate is said to be one; what a change was charged is on the
// workspace's Credits page.
const (
	// smallChangeBytes: a change with less analysed text counts half.
	smallChangeBytes = 2 * 1024
	// changeBandBytes: otherwise a change counts once per started band.
	changeBandBytes = 250 * 1024
	// checksPerChange: a change includes this many checks, and each further
	// block of them counts once more.
	checksPerChange = 8
)

// auditChangeEstimate is about what an audit of checks checks, the largest
// sending largest bytes, adds to a change no earlier check counted (earlier
// checks of the branch can bring the next block of 8 sooner, one more): its
// largest check sets the size, since every slice is checked against the
// same base commit, and the checks past each block count once more. The
// service measures the text it analyses, which leaves out binary, generated
// and lockfile content, so it is at most this.
func auditChangeEstimate(checks int, largest int64) float64 {
	size := 0.5
	if largest >= smallChangeBytes {
		size = float64((largest + changeBandBytes - 1) / changeBandBytes)
	}
	return size + float64((checks-1)/checksPerChange)
}

// auditChangesText is auditCostText for a workspace priced by reviewed
// change: an audit is one change of the branch it runs on (on the default
// branch, of the day's pushes), so what it costs follows its largest slice
// and its number of checks, not one price a check.
func auditChangesText(checks int, largest int64, changes *service.Changes) string {
	if changes.Paused() {
		return " The workspace's plan is paused, so the service would refuse these checks until a workspace owner picks a plan."
	}
	text := fmt.Sprintf(" On the workspace's plan an audit counts as one change of the branch it runs on, however many slices it sends: its largest slice (%s) sets the size and every %d checks after the first %d count once more, so on a branch not checked before %s %s to at most about %s.",
		auditSize(largest), checksPerChange, checksPerChange, plural(checks, "check"), map[bool]string{true: "comes", false: "come"}[checks == 1],
		service.CountNoun(auditChangeEstimate(checks, largest), "change"))
	end := changes.PeriodEnd()
	switch {
	case changes.RunOut:
		text += " The workspace has no changes left this period, so the service would refuse the checks that add to the change"
		if end != "" {
			text += " until " + end
		}
		if changes.Plan == "free" {
			text += ", or until a workspace owner moves to a paid plan."
		} else {
			text += ", or until a workspace owner changes the plan, or adds change credits or raises the spend cap, whichever the Credits page shows is short."
		}
	case changes.Unlimited():
		text += " The plan has no fixed allowance."
	default:
		text += fmt.Sprintf(" The workspace has %s of its %s left this period", service.Count(*changes.ChangesLeft), service.CountNoun(*changes.ChangesIncluded, "change"))
		if end != "" {
			text += ", until " + end
		}
		if changes.CreditsSpendable > 0 {
			text += fmt.Sprintf(", and %s it may spend", service.CountNoun(changes.CreditsSpendable, "change credit"))
		}
		text += "."
	}
	return text
}

// largestSlice is the most bytes one check of slices sends: a slice's files
// and the working-tree change every slice carries.
func largestSlice(slices []auditSlice, changeBytes int) int64 {
	var largest int64
	for _, slice := range slices {
		largest = max(largest, slice.Bytes)
	}
	return largest + int64(changeBytes)
}

// auditWorkspaceText names a workspace for a person.
func auditWorkspaceText(workspace *auditWorkspace) string {
	switch {
	case workspace == nil:
		return "your workspace"
	case workspace.Name != "" && workspace.ID != "":
		return fmt.Sprintf("%q (%s)", workspace.Name, workspace.ID)
	case workspace.Name != "":
		return fmt.Sprintf("%q", workspace.Name)
	case workspace.ID != "":
		return workspace.ID
	}
	return "this login's workspace"
}

func runAudit(cmd *cobra.Command, opts *auditOptions, paths []string, serviceFlag, version string) error {
	format := strings.ToLower(strings.TrimSpace(opts.check.format))
	switch format {
	case "", report.FormatHuman:
		format = report.FormatHuman
	case report.FormatJSON:
	default:
		return fmt.Errorf("unknown format %q (expected human or json)", opts.check.format)
	}
	failOn := strings.ToLower(strings.TrimSpace(opts.check.failOn))
	switch failOn {
	case "never", failOnFinding, "note", "warning", "error":
	default:
		return fmt.Errorf("unknown fail-on level %q (expected never, finding, note, warning, or error)", opts.check.failOn)
	}
	switch certainty := strings.ToLower(strings.TrimSpace(opts.check.certainty)); certainty {
	case "", certaintyDefinite:
		opts.check.certainty = ""
	case certaintyAll:
		opts.check.certainty = certaintyAll
	default:
		return fmt.Errorf("unknown certainty %q (expected definite or all)", opts.check.certainty)
	}
	if opts.rest && len(opts.slices) > 0 {
		return fmt.Errorf("--rest sends the slices no run has sent; it cannot be combined with --slice")
	}
	if opts.maxChecks < 1 {
		return fmt.Errorf("--max-checks must be at least 1")
	}
	if opts.parallel < 1 || opts.parallel > auditMaxParallel {
		return fmt.Errorf("--parallel must be between 1 and %d", auditMaxParallel)
	}
	if opts.maxBytes < 1 || opts.maxFiles < 1 {
		return fmt.Errorf("--max-bytes and --max-files must be at least 1")
	}
	for i, name := range paths {
		// `server/` and `./server` are the directory a person means.
		paths[i] = strings.TrimSuffix(strings.TrimPrefix(name, "./"), "/")
		if !safeRelativePath(paths[i]) {
			return fmt.Errorf("%q is not a path inside the repository; give paths relative to its root", name)
		}
	}
	cfg, err := config.Load()
	if err != nil {
		return err
	}
	// An audit is the hosted half alone: it has no change for a reviewer to
	// read, and it never touches the push approval of the tree.
	checkOpts := opts.check
	checkOpts.mode = modeStatic
	prepared, err := prepareCheck(&checkOpts, cfg, serviceFlag, version, failOn)
	if err != nil {
		return err
	}
	if notice := withheldSecretsNotice(prepared.snapshot.Withheld); notice != "" {
		fmt.Fprintln(cmd.ErrOrStderr(), notice)
	}
	budget := auditBudget{
		bytes: min(opts.maxBytes, auditServiceMaxBytes-int64(prepared.bytes)),
		files: min(opts.maxFiles, auditServiceMaxFiles-prepared.files),
	}
	plan, err := planAudit(cmd.Context(), auditPlanInput{
		root: prepared.repoRoot, base: prepared.request.BaseCommit, tree: prepared.checkedTree,
		pathspecs: paths, exclude: opts.exclude, modules: opts.modules, budget: budget, verbose: opts.check.verbose,
	})
	if err != nil {
		return err
	}
	plan.ChangeFiles, plan.ChangeBytes = prepared.files, prepared.bytes
	if opts.planOnly {
		// A plan sends no check. With a login it asks the service the
		// workspace's name, which bills nothing.
		plan.Workspace = resolveAuditWorkspace(cmd.Context(), prepared.client, prepared.choice, true)
		if plan.Workspace != nil && plan.Workspace.Changes != nil && len(plan.Slices) > 0 {
			estimate := auditChangeEstimate(len(plan.Slices), largestSlice(plan.Slices, plan.ChangeBytes))
			plan.ChangesEstimate = &estimate
		}
		// Without a client (no origin, or a bad service URL) the plan still
		// prints; it only cannot say which slices were sent.
		ledger := &auditLedger{}
		if prepared.client != nil {
			ledger = loadAuditLedger(prepared.client.BaseURL, plan.Workspace.ID, prepared.request.RepoURL, auditSelection(opts.check, prepared.repoRoot, prepared.checkedTree))
		}
		now := time.Now()
		for i := range plan.Slices {
			plan.Slices[i].Sent = ledger.sent(plan.Slices[i], now)
		}
		return writeAuditPlan(cmd.OutOrStdout(), plan, format)
	}
	warnEmbeddedExcluded(cmd.ErrOrStderr(), plan.EmbeddedExcluded)
	selected, _, err := selectAuditSlices(plan.Slices, opts.slices, opts.maxChecks)
	if err != nil {
		return err
	}
	if len(plan.Slices) == 0 {
		fmt.Fprintln(cmd.ErrOrStderr(), "slopcop: no file is in scope, so nothing was audited.")
		return writeAuditReport(cmd.OutOrStdout(), auditReport{Status: "clean", Base: plan.Base, Scope: auditScopeOf(plan), Slices: []auditSliceResult{}, Remaining: []string{}, SentEarlier: []string{}}, nil, format)
	}
	if prepared.staticErr != nil {
		return prepared.staticErr
	}
	reportOptions := report.Options{Verbose: opts.check.verbose, Certainty: opts.check.certainty, Source: treeSource(prepared.repoRoot, prepared.checkedTree)}
	// Slices run at once and the update notice can arrive on any response,
	// so everything written to stderr from here on takes one lock.
	var stderrLock sync.Mutex
	stderr := cmd.ErrOrStderr()
	cmd.SetErr(&lockedStderr{lock: &stderrLock, out: stderr})
	static, gate := gateCheck(cmd, &checkOpts, &prepared, version)
	if gate != gateSend {
		// gateCheck already said why on stderr.
		if err := report.WriteFailure(cmd.OutOrStdout(), auditGateFailure(static), format, reportOptions); err != nil {
			return err
		}
		return silentExit{static.exit}
	}
	if prepared.request.AddRepository {
		// A check adds a repository on its own, but an audit sends several
		// billed checks: the person adds it first.
		return checkFailure(cmd, &service.Error{Body: service.ErrorBody{
			Code:    repositoryNotEnabledCode,
			Message: "The workspace has not added this repository, and an audit sends several checks.",
			Remedy:  "Run `slopcop enable` at a terminal to add it, then run the audit again.",
		}}, format, "", reportOptions)
	}
	// Every slice's requests share one pacer, so the audit stays under the
	// login's rate limit and, when the service limits it anyway, every slice
	// waits the limit out instead of each asking into it.
	prepared.client.Pacer = newAuditPacer(auditRequestLimit, auditRequestWindow)
	workspace := resolveAuditWorkspace(cmd.Context(), prepared.client, prepared.choice, true)
	if prepared.client.Workspace == "" && workspace.ID != "" {
		// Every slice goes to the workspace the report and the ledger name,
		// even if the login's workspace changes while the audit runs.
		prepared.client.Workspace = workspace.ID
	}
	reportOptions.Workspace = prepared.client.Workspace
	reportOptions.Service = reportedService(prepared.client.BaseURL)
	// A staged audit sends its slices over several runs. The ledger says
	// which ones earlier runs sent, so what is left is named right, and
	// --rest sends only those.
	ledger := loadAuditLedger(prepared.client.BaseURL, workspace.ID, prepared.request.RepoURL, auditSelection(checkOpts, prepared.repoRoot, prepared.checkedTree))
	now := time.Now()
	if opts.rest && workspace.ID == "" {
		// Without the workspace's id there is no ledger to read, and --rest
		// would send again what earlier runs sent.
		return fmt.Errorf("--rest needs to know which slices earlier runs sent, and the service did not say which workspace this login uses; run it again, or name the workspace with --workspace")
	}
	if opts.rest {
		selected = nil
		for _, slice := range plan.Slices {
			if ledger.sent(slice, now) == nil && len(selected) < opts.maxChecks {
				selected = append(selected, slice)
			}
		}
	}
	chosen := map[string]bool{}
	for _, slice := range selected {
		chosen[slice.Name] = true
	}
	remaining, sentEarlier := []string{}, []string{}
	for _, slice := range plan.Slices {
		switch {
		case chosen[slice.Name]:
		case ledger.sent(slice, now) != nil:
			sentEarlier = append(sentEarlier, slice.Name)
		default:
			remaining = append(remaining, slice.Name)
		}
	}
	if len(selected) == 0 {
		fmt.Fprintf(cmd.ErrOrStderr(), "slopcop: earlier runs sent all %s of the plan, so nothing was sent. `slopcop audit --plan` says when each went.\n", plural(len(plan.Slices), "slice"))
		// Not clean: the earlier runs' results are theirs, and may hold
		// findings or be incomplete.
		return writeAuditReport(cmd.OutOrStdout(), auditReport{Status: auditStatusNothingSent, Base: plan.Base, Workspace: workspace, Scope: auditScopeOf(plan), Slices: []auditSliceResult{},
			Remaining: remaining, SentEarlier: sentEarlier, Summary: auditSummary{Planned: plan.Checks}}, nil, format)
	}
	fmt.Fprintf(cmd.ErrOrStderr(), "slopcop: auditing %s in workspace %s on %s, %d at a time. Each is one check.%s\n",
		plural(len(selected), "slice"), auditWorkspaceText(workspace), reportedService(prepared.client.BaseURL), min(opts.parallel, len(selected)),
		auditCostText(len(selected), largestSlice(selected, plan.ChangeBytes), workspace))

	outcomes := make([]staticOutcome, len(selected))
	work := make(chan int)
	var workers sync.WaitGroup
	for range min(opts.parallel, len(selected)) {
		workers.Add(1)
		go func() {
			defer workers.Done()
			for i := range work {
				slice := selected[i]
				one := prepared
				one.request.AuditPaths = slice.paths
				// Each slice reports through its own command, so lines from
				// slices running at once neither interleave nor lose which
				// slice said them.
				sub := &cobra.Command{}
				sub.SetContext(cmd.Context())
				sub.SetErr(&lockedStderr{lock: &stderrLock, out: stderr, prefix: "[" + slice.Name + "] "})
				outcomes[i] = runStaticCheck(sub, &checkOpts, &one, failOn, false)
			}
		}()
	}
	for i := range selected {
		work <- i
	}
	close(work)
	workers.Wait()
	// Record what the service answered before anything else, an interrupt
	// included: those checks were billed, and a later run must know.
	if workspace.ID == "" {
		// The name lookup failed, but each answer says where it ran.
		for _, outcome := range outcomes {
			if outcome.response != nil && outcome.response.WorkspaceID != "" {
				workspace.ID = outcome.response.WorkspaceID
				ledger = loadAuditLedger(prepared.client.BaseURL, workspace.ID, prepared.request.RepoURL, auditSelection(checkOpts, prepared.repoRoot, prepared.checkedTree))
				break
			}
		}
	}
	for i, slice := range selected {
		switch outcome := outcomes[i]; {
		case outcome.response != nil && outcome.response.Summary.AuditedFiles == len(slice.paths):
			ledger.record(slice, outcome.status, time.Now())
		case outcome.pending != nil && !outcome.pending.NotStarted:
			// Started and billed, still running: --rest must not send it
			// again. `--slice` picks its result up.
			ledger.record(slice, "pending", time.Now())
		}
	}
	if err := ledger.save(); err != nil {
		fmt.Fprintf(cmd.ErrOrStderr(), "slopcop: could not record which slices this run sent (%v), so a later `--rest` would send %s again: %s.\n",
			err, map[bool]string{true: "it", false: "them"}[len(ledger.recordedNames()) == 1], strings.Join(ledger.recordedNames(), ", "))
	}
	if cmd.Context().Err() != nil {
		fmt.Fprintln(cmd.ErrOrStderr(), interruptedText)
		return silentExit{interruptCode(cmd.Context())}
	}

	result := auditReport{Base: plan.Base, Workspace: workspace, Scope: auditScopeOf(plan), Slices: []auditSliceResult{}, Remaining: remaining,
		SentEarlier: sentEarlier, Summary: auditSummary{Checks: len(selected), Planned: plan.Checks}}
	human := make([]string, len(selected))
	exit := service.ExitClean
	for i, slice := range selected {
		outcome := outcomes[i]
		// The service says how many of the named files it took. An answer
		// that does not account for all of them checked something else, so
		// the slice is not complete whatever its status says.
		unaudited := outcome.response != nil && outcome.response.Summary.AuditedFiles != len(slice.paths)
		if unaudited {
			fmt.Fprintf(cmd.ErrOrStderr(), "slopcop: [%s] the service answered for %d of the slice's %s, so the slice is not audited. Update slopcop, or check that the service supports audits.\n",
				slice.Name, outcome.response.Summary.AuditedFiles, plural(len(slice.paths), "file"))
			outcome.exit = auditExit(outcome.exit, service.ExitIncomplete)
			if outcome.status == "clean" {
				outcome.status = "incomplete"
			}
		}
		options := reportOptions
		options.Status = outcome.status
		options.SizeBreakdown = outcome.sizeBreakdown
		var machine, text bytes.Buffer
		for _, target := range []struct {
			out    *bytes.Buffer
			format string
		}{{&machine, report.FormatJSON}, {&text, report.FormatHuman}} {
			if err := writeAuditSlice(target.out, outcome, target.format, options); err != nil {
				return err
			}
		}
		human[i] = text.String()
		switch {
		case outcome.response != nil:
			result.Summary.NewFindings += outcome.response.Summary.NewFindings
			// Findings outrank incompleteness in the exit code, so a slice
			// with both is counted here by what the service left unanswered.
			if unaudited || outcome.exit == service.ExitIncomplete || outcome.response.Summary.IncompletePolicies > 0 || len(outcome.response.Incomplete) > 0 {
				result.Summary.Incomplete++
			}
		case outcome.pending != nil:
			result.Summary.Pending++
			if outcome.pending.NotStarted {
				result.Summary.NotStarted++
			}
		default:
			result.Summary.Failed++
		}
		exit = auditExit(exit, outcome.exit)
		if (outcome.response == nil && (outcome.pending == nil || outcome.pending.NotStarted)) || unaudited {
			// It failed, never started or checked other files, so it is
			// still to send.
			result.Remaining = append(result.Remaining, slice.Name)
		}
		result.Slices = append(result.Slices, auditSliceResult{Name: slice.Name, Modules: slice.Modules,
			Files: slice.Files, Bytes: slice.Bytes, Exit: outcome.exit, Status: outcome.status, Report: bytes.TrimSpace(machine.Bytes())})
	}
	result.Status = auditStatus(result.Summary)
	remaining = result.Remaining
	if err := writeAuditReport(cmd.OutOrStdout(), result, human, format); err != nil {
		return err
	}
	var notStarted []string
	for i, slice := range selected {
		if outcomes[i].pending != nil && outcomes[i].pending.NotStarted {
			notStarted = append(notStarted, slice.Name)
		}
	}
	if len(notStarted) > 0 {
		fmt.Fprintf(cmd.ErrOrStderr(), "slopcop: the service rate-limited %s until --timeout ran out, so %s not start: %s. Run `slopcop audit --slice <name>` for each once the limit clears.\n",
			plural(len(notStarted), "slice"), map[bool]string{true: "it did", false: "they did"}[len(notStarted) == 1], strings.Join(notStarted, ", "))
	}
	if len(sentEarlier) > 0 {
		fmt.Fprintf(cmd.ErrOrStderr(), "slopcop: %s of the audit %s sent by an earlier run: %s.\n",
			plural(len(sentEarlier), "slice"), map[bool]string{true: "was", false: "were"}[len(sentEarlier) == 1], strings.Join(sentEarlier, ", "))
	}
	if len(remaining) > 0 {
		fmt.Fprintf(cmd.ErrOrStderr(), "slopcop: %s of the audit not sent yet: %s. Run `slopcop audit --rest` to send them, up to --max-checks (%d now) at a time.\n",
			plural(len(remaining), "slice"), strings.Join(remaining, ", "), opts.maxChecks)
	} else if len(sentEarlier) > 0 {
		fmt.Fprintln(cmd.ErrOrStderr(), "slopcop: with this run, every slice of the plan has been sent.")
	}
	if format == report.FormatHuman {
		for i := len(outcomes) - 1; i >= 0; i-- {
			if outcomes[i].response != nil {
				warnLowCredits(cmd, outcomes[i].response)
				break
			}
		}
	}
	return silentExit{exit}
}

// auditGateFailure is the refusal gateCheck already printed, for the report.
func auditGateFailure(static staticOutcome) *service.Error {
	if static.failure != nil {
		return static.failure
	}
	return &service.Error{Body: service.ErrorBody{Message: "the audit could not start"}}
}

// selectAuditSlices picks the slices to send: those named, or the first
// limit of the plan. It also returns the names of the rest.
func selectAuditSlices(slices []auditSlice, named []string, limit int) (selected []auditSlice, remaining []string, err error) {
	remaining = []string{}
	if len(named) > 0 {
		byName := map[string]auditSlice{}
		for _, slice := range slices {
			byName[slice.Name] = slice
		}
		wanted := map[string]bool{}
		for _, name := range dedupe(named) {
			slice, ok := byName[name]
			if !ok {
				return nil, nil, fmt.Errorf("the plan has no slice %q; `slopcop audit --plan` lists them", name)
			}
			wanted[name] = true
			selected = append(selected, slice)
		}
		if len(selected) > limit {
			return nil, nil, fmt.Errorf("%d slices were named, over --max-checks %d", len(selected), limit)
		}
		for _, slice := range slices {
			if !wanted[slice.Name] {
				remaining = append(remaining, slice.Name)
			}
		}
		return selected, remaining, nil
	}
	for i, slice := range slices {
		if i < limit {
			selected = append(selected, slice)
			continue
		}
		remaining = append(remaining, slice.Name)
	}
	return selected, remaining, nil
}

// writeAuditSlice renders one slice's outcome as a check would.
func writeAuditSlice(w io.Writer, outcome staticOutcome, format string, options report.Options) error {
	switch {
	case outcome.response != nil:
		return report.Write(w, *outcome.response, format, options)
	case outcome.pending != nil:
		return report.WritePending(w, *outcome.pending, format, options)
	case outcome.failure != nil:
		return report.WriteFailure(w, outcome.failure, format, options)
	default:
		return report.WriteFailure(w, &service.Error{Body: service.ErrorBody{Message: "static check failed"}}, format, options)
	}
}

// auditExit merges two exits in the order a check ranks them: an interrupt,
// findings, a refusal only a person can clear, a failure or an incomplete
// check, a pending one, then clean.
func auditExit(a, b int) int {
	rank := func(code int) int {
		switch code {
		case service.ExitInterrupted:
			return 5
		case service.ExitFindings:
			return 4
		case service.ExitNeedsPerson:
			return 3
		case service.ExitIncomplete:
			return 2
		case service.ExitPending:
			return 1
		case service.ExitClean:
			return 0
		}
		// An exit this version does not know is at least a failure.
		return 2
	}
	if rank(b) > rank(a) {
		return b
	}
	return a
}

// auditStatus names what the audit found first, then what kept it from
// answering in full.
func auditStatus(summary auditSummary) string {
	switch {
	case summary.NewFindings > 0:
		return service.StatusFindings
	case summary.Failed > 0:
		return "failed"
	case summary.Incomplete > 0:
		return "incomplete"
	case summary.Pending > 0:
		return "pending"
	}
	return "clean"
}

func writeAuditReport(w io.Writer, result auditReport, human []string, format string) error {
	if format == report.FormatJSON {
		encoder := json.NewEncoder(w)
		encoder.SetIndent("", "  ")
		return encoder.Encode(result)
	}
	for i, slice := range result.Slices {
		fmt.Fprintf(w, "== %s: %s, %s ==\n", slice.Name, plural(slice.Files, "file"), auditSize(slice.Bytes))
		text := strings.TrimRight(human[i], "\n")
		if text == "" {
			text = "Status: " + slice.Status
		}
		fmt.Fprintf(w, "%s\n\n", text)
	}
	summary := result.Summary
	fmt.Fprintf(w, "Audit: sent %d of %s, %s", summary.Checks, plural(summary.Planned, "check"), plural(summary.NewFindings, "finding"))
	for _, part := range []struct {
		count int
		label string
	}{{summary.Incomplete, "incomplete"}, {summary.Failed, "failed"}, {summary.Pending - summary.NotStarted, "still running"},
		{summary.NotStarted, "not started (rate-limited)"}} {
		if part.count > 0 {
			fmt.Fprintf(w, ", %d %s", part.count, part.label)
		}
	}
	fmt.Fprintln(w, ".")
	if result.Workspace != nil {
		fmt.Fprintf(w, "Billed to workspace %s.\n", auditWorkspaceText(result.Workspace))
	}
	if len(result.SentEarlier) > 0 {
		fmt.Fprintf(w, "Sent by an earlier run: %s.\n", strings.Join(result.SentEarlier, ", "))
	}
	if len(result.Remaining) > 0 {
		fmt.Fprintf(w, "Not sent yet: %s.\n", strings.Join(result.Remaining, ", "))
	}
	scope := result.Scope
	if scope.ExcludedFiles > 0 || scope.SkippedFiles > 0 {
		fmt.Fprintf(w, "Not audited: %s excluded, %s skipped as binary, generated, large or config. `slopcop audit --plan` lists them.\n",
			plural(scope.ExcludedFiles, "file"), plural(scope.SkippedFiles, "file"))
	}
	return nil
}

func writeAuditPlan(w io.Writer, plan *auditPlan, format string) error {
	if format == report.FormatJSON {
		encoder := json.NewEncoder(w)
		encoder.SetIndent("", "  ")
		return encoder.Encode(plan)
	}
	fmt.Fprintf(w, "Audit plan at %s: %s, %s, in %s. No check was sent.\n",
		shortSHA(plan.Base), plural(plan.Files, "file"), auditSize(plan.Bytes), plural(plan.Checks, "check"))
	if plan.Workspace != nil {
		fmt.Fprintf(w, "Workspace: %s, chosen by %s. Each slice is one check.%s\n", auditWorkspaceText(plan.Workspace), sourceText(plan.Workspace.Source),
			auditCostText(len(plan.Slices), largestSlice(plan.Slices, plan.ChangeBytes), plan.Workspace))
	}
	sent := 0
	for _, slice := range plan.Slices {
		if slice.Sent != nil {
			sent++
		}
	}
	if sent > 0 {
		fmt.Fprintf(w, "Earlier runs sent %d of the %s; %d not sent yet.\n", sent, plural(len(plan.Slices), "slice"), len(plan.Slices)-sent)
	}
	fmt.Fprintf(w, "Each slice holds at most %s and %s.\n", plural(plan.MaxFiles, "file"), auditSize(plan.MaxBytes))
	if plan.ChangeFiles > 0 {
		fmt.Fprintf(w, "The working-tree change (%s, %s) rides with every slice.\n", plural(plan.ChangeFiles, "file"), auditSize(int64(plan.ChangeBytes)))
	}
	if plan.ExcludedFiles > 0 {
		fmt.Fprintf(w, "Excluded by .bifrostignore, [check] exclude or --exclude: %s, %s.\n", plural(plan.ExcludedFiles, "file"), auditSize(plan.ExcludedBytes))
	}
	if plan.SkippedFiles > 0 {
		fmt.Fprintf(w, "Skipped as binary, generated, large or config: %s.\n", plural(plan.SkippedFiles, "file"))
	}
	if plan.ConfigError != "" {
		fmt.Fprintf(w, "Warning: %s, so its [check] exclusions were not read.\n", plan.ConfigError)
	}
	warnEmbeddedExcluded(w, plan.EmbeddedExcluded)
	if plan.ModuleMap != "" {
		fmt.Fprintf(w, "Module map: %s (%s matched no module", plan.ModuleMap, plural(*plan.UnmappedFiles, "file"))
		if listed := plan.Unmapped; len(listed) > 0 {
			if len(listed) > auditSkippedListed {
				listed = listed[:auditSkippedListed]
			}
			fmt.Fprintf(w, ": %s", strings.Join(listed, ", "))
			if more := len(plan.Unmapped) - len(listed); more > 0 {
				fmt.Fprintf(w, " and %d more, which --format json lists", more)
			}
		}
		fmt.Fprintln(w, ").")
	}
	auditTable(w, "By extension", plan.ByExtension, false)
	auditTable(w, "By top-level directory", plan.ByDirectory, true)
	fmt.Fprintln(w, "\nSlices:")
	for _, slice := range plan.Slices {
		fmt.Fprintf(w, "  %-44s %12s %10s", slice.Name, plural(slice.Files, "file"), auditSize(slice.Bytes))
		if len(slice.Modules) > 0 {
			names := make([]string, len(slice.Modules))
			for i, module := range slice.Modules {
				names[i] = module.Name
			}
			fmt.Fprintf(w, "  modules: %s", strings.Join(names, ", "))
		}
		if slice.Sent != nil {
			fmt.Fprintf(w, "  sent %s (%s)", slice.Sent.At.Local().Format("2006-01-02 15:04"), slice.Sent.Status)
		}
		fmt.Fprintln(w)
		for _, name := range slice.Paths {
			fmt.Fprintf(w, "      %s\n", name)
		}
	}
	return nil
}

// warnEmbeddedExcluded says which excluded files audited code embeds.
func warnEmbeddedExcluded(w io.Writer, embedded []auditEmbedded) {
	if len(embedded) == 0 {
		return
	}
	fmt.Fprintf(w, "Warning: code that ships embeds %s the audit excludes, so no check reads that product code. Narrow the exclude pattern that matches:\n",
		plural(len(embedded), "file"))
	for _, file := range embedded {
		fmt.Fprintf(w, "  %s (%s)\n", file.Path, file.By)
	}
}

func auditTable(w io.Writer, title string, rows []auditCount, patterns bool) {
	if len(rows) == 0 {
		return
	}
	fmt.Fprintf(w, "\n%s:\n", title)
	for _, row := range rows {
		fmt.Fprintf(w, "  %-28s %12s %10s", row.Path, plural(row.Files, "file"), auditSize(row.Bytes))
		if patterns && row.Pattern != "" {
			fmt.Fprintf(w, "  exclude with %q", row.Pattern)
		}
		fmt.Fprintln(w)
	}
}

// auditSize prints a byte count in the unit a person reads.
func auditSize(bytes int64) string {
	switch {
	case bytes >= 1<<20:
		return fmt.Sprintf("%.1f MiB", float64(bytes)/(1<<20))
	case bytes >= 1<<10:
		return fmt.Sprintf("%.1f KiB", float64(bytes)/(1<<10))
	}
	return fmt.Sprintf("%d B", bytes)
}

func plural(count int, noun string) string {
	if count == 1 {
		return "1 " + noun
	}
	return fmt.Sprintf("%d %ss", count, noun)
}

// lockedStderr lets goroutines that hold the same lock write to stderr one
// write at a time. An audit gives each slice its own, with the slice's name
// as the prefix of every line the slice writes.
type lockedStderr struct {
	lock   *sync.Mutex
	out    io.Writer
	prefix string
}

func (a *lockedStderr) Write(p []byte) (int, error) {
	a.lock.Lock()
	defer a.lock.Unlock()
	lines := strings.SplitAfter(string(p), "\n")
	for _, line := range lines {
		if line == "" {
			continue
		}
		if _, err := io.WriteString(a.out, a.prefix+line); err != nil {
			return 0, err
		}
	}
	return len(p), nil
}

// auditPacer lets at most limit requests go in any window, and holds every
// request while the service has asked to wait. It is shared by the slices
// of one audit.
type auditPacer struct {
	lock   sync.Mutex
	limit  int
	window time.Duration
	// sent holds when each request in the current window went, oldest first.
	sent []time.Time
	// holdUntil is when the service's last rate_limited wait is over.
	holdUntil time.Time
	now       func() time.Time
	sleep     func(context.Context, time.Duration) error
}

func newAuditPacer(limit int, window time.Duration) *auditPacer {
	return &auditPacer{limit: limit, window: window, now: time.Now, sleep: sleepContext}
}

func (p *auditPacer) Wait(ctx context.Context) error {
	for {
		p.lock.Lock()
		now := p.now()
		kept := 0
		for kept < len(p.sent) && !p.sent[kept].After(now.Add(-p.window)) {
			kept++
		}
		p.sent = p.sent[kept:]
		until := time.Time{}
		if now.Before(p.holdUntil) {
			until = p.holdUntil
		}
		if len(p.sent) >= p.limit {
			if free := p.sent[0].Add(p.window); free.After(until) {
				until = free
			}
		}
		if until.IsZero() {
			p.sent = append(p.sent, now)
			p.lock.Unlock()
			return nil
		}
		p.lock.Unlock()
		if deadline, ok := ctx.Deadline(); ok && deadline.Before(until) {
			return context.DeadlineExceeded
		}
		if err := p.sleep(ctx, until.Sub(now)); err != nil {
			return err
		}
	}
}

func (p *auditPacer) Limited(wait time.Duration) {
	p.lock.Lock()
	defer p.lock.Unlock()
	if until := p.now().Add(wait); until.After(p.holdUntil) {
		p.holdUntil = until
	}
}

// sleepContext waits delay or until ctx ends.
func sleepContext(ctx context.Context, delay time.Duration) error {
	timer := time.NewTimer(delay)
	defer timer.Stop()
	select {
	case <-ctx.Done():
		return ctx.Err()
	case <-timer.C:
		return nil
	}
}
