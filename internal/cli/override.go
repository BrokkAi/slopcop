package cli

import (
	"context"
	"errors"
	"fmt"
	"io"
	"path/filepath"
	"slices"
	"strings"

	"github.com/spf13/cobra"

	"github.com/BrokkAi/slopcop/internal/gitx"
	"github.com/BrokkAi/slopcop/internal/report"
	"github.com/BrokkAi/slopcop/internal/review"
	"github.com/BrokkAi/slopcop/internal/service"
)

type overrideOptions struct {
	root, reason, category, workspace, undo, format string
	list, propose, accept, pending                  bool
	// local keeps the override in the clone; share and all publish overrides
	// the clone already has.
	local, share, all bool
}

// newOverrideCommand accepts local review findings: the whole latest review
// for the current working tree, or one finding for every later review.
func newOverrideCommand(serviceURL *string, version string) *cobra.Command {
	opts := &overrideOptions{}
	command := &cobra.Command{
		Use:   "override [rv-id] --reason \"why\" [--category false-positive|defer|wont-fix]",
		Short: "Accept local review findings that are wrong, with a recorded reason",
		Long: `Accept local review findings that are wrong, with a reason. An override
takes effect locally. An override of one finding is also shared with your
workspace, unless the workspace turned that off or you pass --local. If the
workspace turned on review tracking for the check that reported the finding,
the override, its reason and its category are also recorded on that check.

--category says what kind of answer the override is, beside the reason,
which it never replaces:
  false-positive  the finding is wrong
  defer           the finding is true and put off, such as a real problem
                  outside the change's scope that the user deferred
  wont-fix        the finding is true and will not be fixed
It is optional: an override without one works the same. An agent should
always give one. It goes with an override of one finding, of the whole
review, and with --propose, whose category --accept sends.

  slopcop override <rv-id> --reason "why it does not hold" --category false-positive [--local]
  slopcop override <rv-id> --reason "real, out of scope; deferred to <issue>" --category defer
      Override one review finding, by the rv- id in review.findings. Later
      reviews in this clone, on any branch or worktree, do not report it
      again: reviewers are shown it with your reason and told not to raise
      it, and a finding that repeats it, even reworded near the same lines,
      is listed under review.overridden and does not fail the check. Run
      'slopcop check' again afterwards: while the code and reviewers are
      unchanged, a review every reviewer finished is reused, even after a
      new user message, and leaves the finding out. Use this for a false
      positive that keeps coming back, or a real finding the user deferred.
      Overriding the finding again replaces its reason and its category.

      The override is then shared with the workspace this checkout's checks
      run in: every member's later reviews of the repository leave the
      finding out too, and say who overrode it and why. What is sent is the
      finding's id, file and lines, priority, title, message and
      your reason, fingerprints of the cited lines, the CLI version, the
      check's id, and whether an agent harness ran the command. Code blocks
      and long inline code are stripped from the text first, though it can
      still quote your code. A finding that cites no file and lines is never shared.
      --local keeps this override in the clone and sends nothing, to a
      workspace that tracks reviews included. An owner
      or manager can turn sharing off for the workspace. Without a login or
      an origin remote the override stays in the clone.

  slopcop override --share <rv-id> | --share --all
      Share an override the clone already has: one made with --local, made
      before sharing existed, or one a member undid for the workspace. --all
      shares every override of the clone the workspace does not have,
      except those a member undid, which are shared again only by id.

  slopcop override --reason "why the findings do not hold" [--category ...]
      Accept every finding of the latest complete review, for the current
      working tree only, when the static check passed. The next change is
      reviewed afresh and its findings can come back.

      It also accepts a static check whose analyzer run failed and checked
      nothing (runFailures in the report), when the review passed or its
      findings are accepted with it and no static finding blocks the push.
      Run the check again first: use this only for a run that keeps failing.

  slopcop override --propose --reason "why the findings do not hold" --category false-positive
      For an agent: check that the latest review could be overridden as
      above, and record a proposal with the reason, without approving
      anything. A person then accepts it with one short command. When no
      check has run in the checkout, the proposal is for the tree
      unchecked: accepting it approves the tree with no check, and the
      override log records that. A check run after it retires it.

  slopcop override --accept [--root <checkout>]
      For a person: accept the latest proposed override, as the command
      above would with its reason and category. It is refused when the working tree or
      the review changed since the proposal. The push gate's hook refuses it
      from an agent, so an agent cannot accept its own proposal; in Claude
      Code, type '! slopcop override --accept --root <checkout>' to run it
      yourself, with the path the proposal named, not '! cd <checkout> && ...'
      (the shell reads '! cd' as a negated cd, so slopcop never runs).
      Each git worktree keeps its own proposals: --root names the worktree
      the agent proposed in, and when there is none here but one waits in
      another worktree, the refusal names it. It ends with one line on
      stderr, and exits 0 accepted, 5 nothing proposed in this checkout,
      6 the working tree changed since the proposal, 7 a later check
      replaced the proposal's review, 8 already accepted, 9 nothing
      proposed here but one waits in another worktree, 2 any other error.

  slopcop override --pending [--format json]
      List the proposed overrides that wait for a person, newest first.

  slopcop override --undo <rv-id>
      Undo a finding override. Takes the overridden id, or the id of a
      finding listed under review.overridden. Every tree whose review relied
      on the override loses its push approval until it is checked again. An
      override the workspace shares, whoever made it, is undone for the
      whole workspace: there is no undo of a shared override for one clone.

  slopcop override --list [--format json]
      List the clone's finding overrides, newest first: its own and the
      ones the workspace shares, each with who made it, when, whether a
      person or an agent did, and the reason.`,
		Args: cobra.MaximumNArgs(1),
		RunE: func(cmd *cobra.Command, args []string) error {
			return runOverride(cmd, opts, args, *serviceURL, version)
		},
	}
	flags := command.Flags()
	flags.StringVar(&opts.root, "root", ".", "repository path")
	flags.StringVar(&opts.reason, "reason", "", "why the findings do not hold; later reviewers are shown it")
	flags.StringVar(&opts.category, "category", "", "what kind of answer the override is: "+strings.Join(review.OverrideCategories, ", "))
	flags.StringVar(&opts.undo, "undo", "", "undo the override of the review finding with this rv- id")
	flags.BoolVar(&opts.list, "list", false, "list the clone's finding overrides")
	flags.BoolVar(&opts.propose, "propose", false, "record a proposed override with --reason for a person to accept, approving nothing")
	flags.BoolVar(&opts.accept, "accept", false, "accept the latest proposed override (for a person, not an agent)")
	flags.BoolVar(&opts.pending, "pending", false, "list the proposed overrides that wait for a person")
	addFormatFlag(command, &opts.format)
	flags.BoolVar(&opts.local, "local", false, "keep the override of a finding in this clone and send nothing: it is not shared with the workspace or recorded on a tracked check")
	flags.BoolVar(&opts.share, "share", false, "share a finding override the clone already has with the workspace, by rv- id or with --all")
	flags.BoolVar(&opts.all, "all", false, "with --share: every finding override of the clone the workspace does not have")
	// A shared override goes to the workspace a check of this checkout runs
	// in, chosen as check chooses it. A tracked override's record still goes
	// to the workspace of its check, whatever is named here.
	flags.StringVarP(&opts.workspace, "workspace", "w", "", "workspace a finding override is shared with, by name or id, instead of the one this checkout is mapped to or this login is bound to (also $SLOPCOP_WORKSPACE)")
	return command
}

func runOverride(cmd *cobra.Command, opts *overrideOptions, args []string, serviceURL, version string) error {
	modes := 0
	for _, set := range []bool{len(args) > 0, opts.undo != "", opts.list, opts.propose, opts.accept, opts.pending} {
		if set {
			modes++
		}
	}
	if opts.share {
		return runShareOverrides(cmd, opts, args, serviceURL, version)
	}
	if modes > 1 {
		return errors.New("give one of an rv- id, --undo <rv-id>, --list, --propose, --accept or --pending")
	}
	if opts.all {
		return errors.New("--all goes with --share")
	}
	if opts.local && (len(args) == 0 || modes > 1 || opts.propose) {
		return errors.New("--local goes with the override of one finding: slopcop override <rv-id> --reason \"...\" --local")
	}
	if opts.accept && (opts.reason != "" || opts.category != "") {
		return errors.New("--accept takes the proposal's reason and category; give no --reason or --category, or run `slopcop override --reason \"...\"` to override with your own")
	}
	if opts.category != "" && (opts.undo != "" || opts.list || opts.pending) {
		return errors.New("--category goes with an override: of an rv- id, of the whole review, or --propose")
	}
	if err := review.CheckOverrideCategory(opts.category); err != nil {
		return err
	}
	if err := checkFormat(opts.format); err != nil {
		return err
	}
	repo, err := gitx.Toplevel(opts.root)
	if err != nil {
		return err
	}
	switch {
	case opts.list:
		return listFindingOverrides(cmd.OutOrStdout(), repo, opts.format)
	case opts.pending:
		return listProposals(cmd.OutOrStdout(), repo, opts.format, acceptCommandFor(repo))
	case opts.accept:
		ref, p, err := acceptProposal(cmd.OutOrStdout(), cmd.ErrOrStderr(), repo)
		if err == nil && ref != nil {
			sendDispositions(cmd.Context(), serviceURL, version, []review.CheckRef{*ref}, service.ReviewDisposition{
				Kind: service.DispositionReviewOverridden, Reason: review.DispositionReason(p.Reason), Category: p.Category,
			})
		}
		return err
	case opts.undo != "":
		removed, err := undoFindingOverride(cmd.OutOrStdout(), repo, strings.TrimSpace(opts.undo))
		if err == nil && removed != nil {
			// One bound for both sends: neither may hold the command up.
			ctx, cancel := context.WithTimeout(cmd.Context(), reviewReportTimeout)
			defer cancel()
			sendDispositions(ctx, serviceURL, version, review.TrackedChecksRelyingOn(repo, removed.ID),
				service.ReviewDisposition{Kind: service.DispositionOverrideUndone, Key: removed.ID})
			undoShared(ctx, cmd.OutOrStdout(), opts, serviceURL, version, repo, *removed)
		}
		return err
	}
	if strings.TrimSpace(opts.reason) == "" {
		return errors.New("--reason is required: say why the findings do not hold; later reviewers are shown it")
	}
	if opts.propose {
		return proposeOverride(cmd.OutOrStdout(), repo, opts.reason, opts.category, acceptCommandFor(repo))
	}
	if len(args) > 0 {
		id := strings.TrimSpace(args[0])
		if opts.local && sharedAlready(repo, id) {
			return fmt.Errorf("%s is shared with the workspace, so its reason is the workspace's and the next check would put it back: run the command without --local to change the reason for everyone, or `slopcop override --undo %s` first", id, id)
		}
		if err := overrideFinding(cmd.OutOrStdout(), repo, id, opts.reason, opts.category); err != nil {
			return err
		}
		// --local sends nothing at all: not to the workspace's shared
		// overrides, and not to a check the workspace tracks.
		if opts.local {
			// A share of it that still waited would publish the reason
			// this command replaced, and the override it keeps local.
			// An undo that waits stays: the workspace is still owed it.
			_, _ = review.DropSharedSharesOf(repo, id)
			return nil
		}
		// One bound for both sends: neither may hold the command up.
		ctx, cancel := context.WithTimeout(cmd.Context(), reviewReportTimeout)
		defer cancel()
		if ref, ok := review.TrackedCheckOf(repo, id); ok {
			sendDispositions(ctx, serviceURL, version, []review.CheckRef{ref}, service.ReviewDisposition{
				Kind: service.DispositionFindingOverridden, Key: id, Reason: review.DispositionReason(opts.reason), Category: opts.category,
			})
		}
		shareAfterOverride(ctx, cmd.OutOrStdout(), opts, serviceURL, version, repo, id)
		return nil
	}
	ref, err := overrideReview(cmd.OutOrStdout(), repo, opts.reason)
	if err != nil {
		return err
	}
	if ref != nil {
		sendDispositions(cmd.Context(), serviceURL, version, []review.CheckRef{*ref}, service.ReviewDisposition{
			Kind: service.DispositionReviewOverridden, Reason: review.DispositionReason(opts.reason), Category: opts.category,
		})
	}
	return nil
}

// sharedAlready reports whether the clone holds the override as one the
// workspace shares, whether it was made here or arrived by a sync. One the
// workspace undid, which this clone kept, is the clone's own again.
func sharedAlready(repo, id string) bool {
	overrides, err := review.LoadFindingOverrides(repo)
	if err != nil {
		return false
	}
	return slices.ContainsFunc(overrides, func(o review.FindingOverride) bool { return o.ID == id && o.Shared != nil && !o.Shared.Undone })
}

// checkReviewFindingID refuses an id that is not a review finding's.
func checkReviewFindingID(id string) error {
	if review.IsFindingID(id) {
		return nil
	}
	if uuidPattern.MatchString(id) {
		return fmt.Errorf("%s is a static finding's id; run `slopcop ignore %s` for a static false positive", id, id)
	}
	return fmt.Errorf("%q is not a review finding id: use an rv- id from review.findings of the latest `slopcop check`", id)
}

// overrideFinding overrides one review finding for later reviews.
func overrideFinding(out io.Writer, repo, id, reason, category string) error {
	if err := checkReviewFindingID(id); err != nil {
		return err
	}
	override, added, err := review.OverrideFinding(repo, id, reason, category)
	if err != nil {
		return err
	}
	verb := "overrode"
	if !added {
		verb = "updated the reason of the override of"
	}
	fmt.Fprintf(out, "slopcop: %s review finding %s (%s); later reviews in this clone will not report it, even reworded. Run `slopcop check` again: while the code and reviewers are unchanged, a review every reviewer finished is reused and leaves it out.\n",
		verb, override.ID, report.Printable(override.Finding.Title))
	return nil
}

// undoFindingOverride removes one finding override and returns it as it was
// recorded, or nil when nothing was overridden.
func undoFindingOverride(out io.Writer, repo, id string) (*review.FindingOverride, error) {
	if err := checkReviewFindingID(id); err != nil {
		return nil, err
	}
	removed, found, err := review.UndoFindingOverride(repo, id)
	if err != nil {
		return nil, err
	}
	if !found {
		fmt.Fprintf(out, "slopcop: review finding %s is not overridden; nothing changed\n", id)
		return nil, nil
	}
	fmt.Fprintf(out, "slopcop: review finding %s is no longer overridden; later reviews may report it again, and the trees that passed because of it must be checked again before a push\n", removed.ID)
	return &removed, nil
}

// runShareOverrides is `slopcop override --share`.
func runShareOverrides(cmd *cobra.Command, opts *overrideOptions, args []string, serviceURL, version string) error {
	if opts.undo != "" || opts.list || opts.propose || opts.accept || opts.pending || opts.local || opts.reason != "" || opts.category != "" {
		return errors.New("--share takes an rv- id or --all, and nothing else: it shares an override as it stands")
	}
	if opts.all == (len(args) > 0) {
		return errors.New("give --share one rv- id, or --all for every finding override the workspace does not have")
	}
	id := ""
	if len(args) > 0 {
		id = strings.TrimSpace(args[0])
		if err := checkReviewFindingID(id); err != nil {
			return err
		}
	}
	repo, err := gitx.Toplevel(opts.root)
	if err != nil {
		return err
	}
	return publishOverrides(cmd.Context(), cmd.OutOrStdout(), opts, serviceURL, version, repo, id)
}

// listedOverride is one finding override as `--list --format json` prints
// it: the stored override, and whether only this clone has it.
type listedOverride struct {
	review.FindingOverride
	// Scope is "shared" for an override the workspace shares and "local"
	// for one only this clone has, one a member undid for the workspace
	// included.
	Scope string `json:"scope"`
}

const (
	scopeLocal  = "local"
	scopeShared = "shared"
)

// overrideScope says whether the workspace shares the override now.
func overrideScope(o review.FindingOverride) string {
	if o.Shared == nil || o.Shared.Undone {
		return scopeLocal
	}
	return scopeShared
}

// overrideProvenance says where an override came from, for the list: local
// or shared, who made it, as a person or an agent, when, and for which
// check; and who undid it for the workspace.
func overrideProvenance(o review.FindingOverride) string {
	when := o.OverriddenAt.UTC().Format("2006-01-02 15:04 UTC")
	shared := o.Shared
	if shared == nil {
		return "local, overridden " + when
	}
	by := "an unrecorded account"
	if name := shared.CreatedBy.Name(); name != "" {
		by = report.Printable(name)
	}
	if !shared.CreatedAt.IsZero() {
		when = shared.CreatedAt.UTC().Format("2006-01-02 15:04 UTC")
	}
	parts := "shared, overridden " + when + " by " + by
	if actor := shared.Actor.String(); actor != "" {
		parts += ", " + report.Printable(actor)
	}
	if shared.Origin == review.OriginLocal {
		parts += ", in this clone"
	}
	if shared.CheckID != "" {
		parts += ", check " + report.Printable(shared.CheckID)
	}
	if shared.Undone {
		undoer := "a member"
		if name := shared.UndoneBy.Name(); name != "" {
			undoer = report.Printable(name)
		}
		parts = "local, undone for the workspace by " + undoer + "; was " + parts
	}
	return parts
}

// listFindingOverrides prints the clone's finding overrides, newest first.
func listFindingOverrides(out io.Writer, repo, format string) error {
	overrides, err := review.LoadFindingOverrides(repo)
	if err != nil {
		return err
	}
	newest := make([]review.FindingOverride, 0, len(overrides))
	for i := len(overrides) - 1; i >= 0; i-- {
		newest = append(newest, overrides[i])
	}
	if format == report.FormatJSON {
		listed := make([]listedOverride, 0, len(newest))
		for _, o := range newest {
			listed = append(listed, listedOverride{FindingOverride: o, Scope: overrideScope(o)})
		}
		return writeJSON(out, struct {
			Overrides []listedOverride `json:"overrides"`
		}{listed})
	}
	if len(newest) == 0 {
		fmt.Fprintln(out, "slopcop: no review findings are overridden in this clone")
		return nil
	}
	noun := "findings are"
	if len(newest) == 1 {
		noun = "finding is"
	}
	fmt.Fprintf(out, "slopcop: %d review %s overridden in this clone\n", len(newest), noun)
	for _, o := range newest {
		fmt.Fprintf(out, "  %s (%s)\n    Reason: %s\n", report.ReviewFindingLine(o.Finding), overrideProvenance(o), reasonLine(o.Reason, o.Category))
	}
	undo := "slopcop: undo one with `slopcop override --undo <id>`"
	if slices.ContainsFunc(newest, func(o review.FindingOverride) bool { return overrideScope(o) == scopeShared }) {
		undo += "; undoing a shared one undoes it for the workspace"
	}
	fmt.Fprintln(out, undo)
	return nil
}

// overrideReview accepts every finding of the latest review for the current
// working tree, and a static half that blocks only on a failed analyzer run. It returns the tracked check the review ran beside, if any.
func overrideReview(out io.Writer, repo, reason string) (*review.CheckRef, error) {
	store, tree, err := openOverrideStore(repo)
	if err != nil {
		return nil, err
	}
	defer store.Close()
	if err = store.Override(reason, tree); err != nil {
		return nil, err
	}
	return reportOverride(out, store, repo, tree)
}

// openOverrideStore takes the review store's lock and captures the working
// tree an override is about.
func openOverrideStore(repo string) (*review.Store, string, error) {
	// Never waits: the running check is about to replace the review this
	// override means to accept, and its result has to be read first.
	store, err := review.OpenStore(repo)
	if errors.Is(err, review.ErrBusy) {
		return nil, "", fmt.Errorf("%w, so nothing was accepted; when it finishes, read its result and run the override again if it still applies", err)
	}
	if err != nil {
		return nil, "", err
	}
	// Files the last check sent though they look like secrets, as its
	// --include asked, stay in the tree the override names.
	var keep gitx.SecretKeeper
	if last, err := store.Last(); err == nil && last != nil {
		keep = gitx.KeepIn(repo, last.Capture.Tree)
	}
	snapshot, err := gitx.CaptureWorkingTree(repo, nil, keep)
	if err != nil {
		store.Close()
		return nil, "", err
	}
	return store, snapshot.Tree, nil
}

// reportOverride says what an override of tree accepted, and returns the
// tracked check the review ran beside, if any.
func reportOverride(out io.Writer, store *review.Store, repo, tree string) (*review.CheckRef, error) {
	var tracked *review.CheckRef
	what := "the review's findings"
	if last, err := store.Last(); err == nil && last != nil {
		if last.StaticRunFailedOnly() {
			static := "the static check whose analyzer run failed"
			if last.StaticNotRun == review.StaticRateLimited {
				static = "the static check the service rate-limited"
			}
			what = static
			if last.Verdict.Status == review.StatusFindings {
				what = "the review's findings and " + static
			}
		}
		if last.Check != nil && last.Check.Tracked {
			if ref := review.CurrentCheck(repo, *last.Check); ref.Tracked {
				tracked = &ref
			}
		}
	}
	gitDir, err := gitx.Run(repo, "rev-parse", "--absolute-git-dir")
	if err != nil {
		return nil, err
	}
	fmt.Fprintf(out, "slopcop: accepted %s for tree %s; the reason is recorded in %s and shown to the reviewers of later rounds\n", what, tree, filepath.Join(gitDir, "slopcop", "overrides.jsonl"))
	return tracked, nil
}

// acceptCommand is what a person runs to accept a proposed override.
const acceptCommand = "slopcop override --accept"

// proposeOverride records a proposed override of the latest review for the
// working tree, for a person to accept.
func proposeOverride(out io.Writer, repo, reason, category, accept string) error {
	store, tree, err := openOverrideStore(repo)
	if err != nil {
		return err
	}
	defer store.Close()
	p, err := store.Propose(reason, category, tree)
	if err != nil {
		return err
	}
	what := "of the review for tree " + p.Tree
	if p.Unchecked {
		what = "for tree " + p.Tree + ", which no slopcop check has reviewed (accepting it approves the tree unchecked, and the override log records that)"
	}
	fmt.Fprintf(out, "slopcop: proposed override %s %s; nothing is approved until a person accepts it.\n"+
		"  Reason: %s\n"+
		"slopcop: ask the user to accept it by running `%s` (in Claude Code: `! %s`, as written, never after `cd ... &&`); you cannot run it yourself.\n",
		p.ID, what, reasonLine(p.Reason, p.Category), accept, accept)
	return nil
}

// acceptCommandFor is the accept command for repo. It always names the
// checkout with --root: the person may run it from another directory, or
// from another worktree of the same repository, where a proposal made here
// is not found, and it needs no `cd` first. In Claude Code, `! cd dir &&
// slopcop ...` never runs slopcop: the shell reads `! cd dir` as cd with its
// status negated, so && stops there.
func acceptCommandFor(repo string) string {
	return acceptCommand + " --root " + quoteShellArg(repo)
}

// sameRepo says dir is in the checkout whose top level is repo.
func sameRepo(dir, repo string) bool {
	top, err := gitx.Toplevel(dir)
	return err == nil && top == repo
}

// quoteShellArg quotes s for a POSIX shell when it needs it.
func quoteShellArg(s string) string {
	if s != "" && strings.Trim(s, "abcdefghijklmnopqrstuvwxyzABCDEFGHIJKLMNOPQRSTUVWXYZ0123456789-_./:@+") == "" {
		return s
	}
	return "'" + strings.ReplaceAll(s, "'", `'\''`) + "'"
}

// The exit codes of `slopcop override --accept`, one per outcome, so a
// person or script can tell them apart. 0 is accepted, and 2 any other
// failure, as for every command.
const (
	// exitAcceptNothingPending: no open proposal in this checkout.
	exitAcceptNothingPending = 5
	// exitAcceptTreeChanged: the working tree changed since the proposal.
	exitAcceptTreeChanged = 6
	// exitAcceptReviewChanged: a later check replaced the proposal's review.
	exitAcceptReviewChanged = 7
	// exitAcceptAlreadyAccepted: an override already accepted the review.
	exitAcceptAlreadyAccepted = 8
	// exitAcceptElsewhere: no open proposal in this checkout, but one waits
	// in another worktree of the repository.
	exitAcceptElsewhere = 9
)

// codedError is a failure with its own exit code. Execute prints it on
// stderr as one line, as it does any error, and exits with code.
type codedError struct {
	code int
	err  error
}

func (e codedError) Error() string { return e.err.Error() }
func (e codedError) Unwrap() error { return e.err }

// acceptProposal accepts the latest proposed override, and returns the
// tracked check its review ran beside, if any, and the proposal. On success it
// ends with one line on errOut that says what is now approved; any refusal
// is a codedError naming the outcome.
func acceptProposal(out, errOut io.Writer, repo string) (*review.CheckRef, review.Proposal, error) {
	store, tree, err := openOverrideStore(repo)
	if err != nil {
		return nil, review.Proposal{}, err
	}
	defer store.Close()
	p, err := store.Accept(tree)
	if err != nil {
		return nil, review.Proposal{}, acceptRefusal(repo, err)
	}
	fmt.Fprintf(out, "slopcop: accepted proposed override %s (proposed %s)\n  Reason: %s\n", p.ID, p.Time.UTC().Format("2006-01-02 15:04 UTC"), reasonLine(p.Reason, p.Category))
	var ref *review.CheckRef
	if p.Unchecked {
		gitDir, err := gitx.Run(repo, "rev-parse", "--absolute-git-dir")
		if err != nil {
			return nil, review.Proposal{}, err
		}
		fmt.Fprintf(out, "slopcop: approved tree %s with no slopcop check; this is recorded with the reason in %s\n", tree, filepath.Join(gitDir, "slopcop", "overrides.jsonl"))
	} else if ref, err = reportOverride(out, store, repo, tree); err != nil {
		return nil, review.Proposal{}, err
	}
	fmt.Fprintln(errOut, acceptedLine(repo, p.ID, tree))
	return ref, p, nil
}

// acceptedLine is the closing line of a successful accept: what is approved,
// where, and whether a push may go now.
func acceptedLine(repo, id, tree string) string {
	// The gate may still refuse an approval the review alone gave, committed
	// or not.
	if err := treeReviewStands(repo, tree, "tree "+tree); err != nil {
		return fmt.Sprintf("slopcop: override %s accepted for tree %s in %s, but the push gate still refuses it: %s", id, tree, repo, strings.TrimPrefix(err.Error(), "slopcop: push blocked: "))
	}
	next := "commit the working tree unchanged, then push"
	if head, err := gitx.Run(repo, "rev-parse", "--verify", "HEAD^{tree}"); err == nil && head == tree {
		next = "HEAD has this tree, so a push from there is allowed now"
	}
	return fmt.Sprintf("slopcop: override %s accepted: tree %s in %s is approved for push; %s", id, tree, repo, next)
}

// acceptRefusal gives a refused accept its exit code, and names the other
// worktrees of the repository where a proposal waits, since each worktree
// keeps its own.
func acceptRefusal(repo string, err error) error {
	var code int
	var stale *review.StaleProposalError
	switch {
	case errors.Is(err, review.ErrNoProposal):
		code = exitAcceptNothingPending
		err = fmt.Errorf("no override is proposed in this checkout (%s), so nothing was accepted; an agent proposes one there with `slopcop override --propose --reason \"...\"`", repo)
	case errors.As(err, &stale) && stale.TreeChanged:
		code = exitAcceptTreeChanged
	case errors.Is(err, review.ErrProposalStale):
		code = exitAcceptReviewChanged
	case errors.Is(err, review.ErrAlreadyAccepted):
		code = exitAcceptAlreadyAccepted
	default:
		return err
	}
	if elsewhere := proposalsElsewhere(repo); elsewhere != "" {
		err = fmt.Errorf("%w. %s", err, elsewhere)
		if code == exitAcceptNothingPending {
			code = exitAcceptElsewhere
		}
	}
	return codedError{code, err}
}

// proposalsElsewhere names the other worktrees of repo's repository where a
// proposed override waits, with the command that accepts each, or "" when
// none does. Proposals and reviews live in each worktree's own git
// directory, so a proposal made in one is not found from another.
func proposalsElsewhere(repo string) string {
	// -z keeps a path with a quote, backslash or newline unquoted.
	list, err := gitx.RunBytes(repo, nil, "worktree", "list", "--porcelain", "-z")
	if err != nil {
		return ""
	}
	var waiting []string
	for _, line := range strings.Split(string(list), "\x00") {
		path, ok := strings.CutPrefix(line, "worktree ")
		if !ok || sameRepo(path, repo) {
			continue
		}
		pending, err := review.PendingProposals(path)
		if err != nil || len(pending) == 0 {
			continue
		}
		waiting = append(waiting, fmt.Sprintf("proposal %s waits in worktree %s: accept it with `%s`", pending[0].ID, path, acceptCommandFor(path)))
	}
	if len(waiting) == 0 {
		return ""
	}
	return "But " + strings.Join(waiting, "; ")
}

// listProposals prints the proposed overrides that wait for a person.
func listProposals(out io.Writer, repo, format, accept string) error {
	pending, err := review.PendingProposals(repo)
	if err != nil {
		return err
	}
	if format == report.FormatJSON {
		if pending == nil {
			pending = []review.Proposal{}
		}
		return writeJSON(out, struct {
			Pending []review.Proposal `json:"pending"`
		}{pending})
	}
	if len(pending) == 0 {
		fmt.Fprintln(out, "slopcop: no proposed override waits for a person in this checkout")
		if elsewhere := proposalsElsewhere(repo); elsewhere != "" {
			fmt.Fprintf(out, "slopcop: %s\n", strings.ToLower(elsewhere[:1])+elsewhere[1:])
		}
		return nil
	}
	for _, p := range pending {
		about := fmt.Sprintf("%d findings", len(p.Findings))
		if p.Unchecked {
			about = "no check ran"
		}
		fmt.Fprintf(out, "%s for tree %s (proposed %s, %s)\n  Reason: %s\n", p.ID, p.Tree, p.Time.UTC().Format("2006-01-02 15:04 UTC"), about, reasonLine(p.Reason, p.Category))
	}
	fmt.Fprintf(out, "slopcop: accept the latest with `%s`\n", accept)
	return nil
}

// reasonLine is an override's reason as listed, with its category, if any.
func reasonLine(reason, category string) string {
	if category == "" {
		return report.Printable(reason)
	}
	return report.Printable(reason) + " [" + category + "]"
}
