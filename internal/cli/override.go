package cli

import (
	"errors"
	"fmt"
	"io"
	"path/filepath"
	"strings"

	"github.com/spf13/cobra"

	"github.com/BrokkAi/slopcop/internal/gitx"
	"github.com/BrokkAi/slopcop/internal/report"
	"github.com/BrokkAi/slopcop/internal/review"
	"github.com/BrokkAi/slopcop/internal/service"
)

type overrideOptions struct {
	root, reason, workspace, undo, format string
	list, propose, accept, pending        bool
}

// newOverrideCommand accepts local review findings: the whole latest review
// for the current working tree, or one finding for every later review.
func newOverrideCommand(serviceURL *string, version string) *cobra.Command {
	opts := &overrideOptions{}
	command := &cobra.Command{
		Use:   "override [rv-id] --reason \"why\"",
		Short: "Accept local review findings that are wrong, with a recorded reason",
		Long: `Accept local review findings that are wrong, with a reason. An override
takes effect locally. If the workspace turned on review tracking for the check
that reported the finding, the override and its reason are also sent to it.

  slopcop override <rv-id> --reason "why it does not hold"
      Override one review finding, by the rv- id in review.findings. Later
      reviews in this clone, on any branch or worktree, do not report it
      again: reviewers are shown it with your reason and told not to raise
      it, and a finding that repeats it, even reworded near the same lines,
      is listed under review.overridden and does not fail the check. Run
      'slopcop check' again afterwards: while the code and reviewers are
      unchanged, a review every reviewer finished is reused, even after a
      new user message, and leaves the finding out. Use this for a false
      positive that keeps coming back.

  slopcop override --reason "why the findings do not hold"
      Accept every finding of the latest complete review, for the current
      working tree only, when the static check passed. The next change is
      reviewed afresh and its findings can come back.

      It also accepts a static check whose analyzer run failed and checked
      nothing (runFailures in the report), when the review passed or its
      findings are accepted with it and no static finding blocks the push.
      Run the check again first: use this only for a run that keeps failing.

  slopcop override --propose --reason "why the findings do not hold"
      For an agent: check that the latest review could be overridden as
      above, and record a proposal with the reason, without approving
      anything. A person then accepts it with one short command. When no
      check has run in the checkout, the proposal is for the tree
      unchecked: accepting it approves the tree with no check, and the
      override log records that. A check run after it retires it.

  slopcop override --accept [--root <checkout>]
      For a person: accept the latest proposed override, as the command
      above would with its reason. It is refused when the working tree or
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
      on the override loses its push approval until it is checked again.

  slopcop override --list [--format json]
      List the clone's finding overrides, newest first.`,
		Args: cobra.MaximumNArgs(1),
		RunE: func(cmd *cobra.Command, args []string) error {
			return runOverride(cmd, opts, args, *serviceURL, version)
		},
	}
	flags := command.Flags()
	flags.StringVar(&opts.root, "root", ".", "repository path")
	flags.StringVar(&opts.reason, "reason", "", "why the findings do not hold; later reviewers are shown it")
	flags.StringVar(&opts.undo, "undo", "", "undo the override of the review finding with this rv- id")
	flags.BoolVar(&opts.list, "list", false, "list the clone's finding overrides")
	flags.BoolVar(&opts.propose, "propose", false, "record a proposed override with --reason for a person to accept, approving nothing")
	flags.BoolVar(&opts.accept, "accept", false, "accept the latest proposed override (for a person, not an agent)")
	flags.BoolVar(&opts.pending, "pending", false, "list the proposed overrides that wait for a person")
	addFormatFlag(command, &opts.format)
	// An override goes to the workspace of the check it is about, whatever
	// is named here, but an agent reuses check's flags across the check ->
	// override loop, so -w is accepted and ignored rather than refused.
	flags.StringVarP(&opts.workspace, "workspace", "w", "", "accepted for parity with check and ignored: a tracked override goes to the workspace of its check")
	return command
}

func runOverride(cmd *cobra.Command, opts *overrideOptions, args []string, serviceURL, version string) error {
	modes := 0
	for _, set := range []bool{len(args) > 0, opts.undo != "", opts.list, opts.propose, opts.accept, opts.pending} {
		if set {
			modes++
		}
	}
	if modes > 1 {
		return errors.New("give one of an rv- id, --undo <rv-id>, --list, --propose, --accept or --pending")
	}
	if opts.accept && opts.reason != "" {
		return errors.New("--accept takes the proposal's reason; give no --reason, or run `slopcop override --reason \"...\"` to override with your own")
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
		ref, reason, err := acceptProposal(cmd.OutOrStdout(), cmd.ErrOrStderr(), repo)
		if err == nil && ref != nil {
			sendDispositions(cmd.Context(), serviceURL, version, []review.CheckRef{*ref}, service.ReviewDisposition{
				Kind: service.DispositionReviewOverridden, Reason: review.DispositionReason(reason),
			})
		}
		return err
	case opts.undo != "":
		removed, err := undoFindingOverride(cmd.OutOrStdout(), repo, strings.TrimSpace(opts.undo))
		if err == nil && removed != "" {
			sendDispositions(cmd.Context(), serviceURL, version, review.TrackedChecksRelyingOn(repo, removed),
				service.ReviewDisposition{Kind: service.DispositionOverrideUndone, Key: removed})
		}
		return err
	}
	if strings.TrimSpace(opts.reason) == "" {
		return errors.New("--reason is required: say why the findings do not hold; later reviewers are shown it")
	}
	if opts.propose {
		return proposeOverride(cmd.OutOrStdout(), repo, opts.reason, acceptCommandFor(repo))
	}
	if len(args) > 0 {
		id := strings.TrimSpace(args[0])
		if err := overrideFinding(cmd.OutOrStdout(), repo, id, opts.reason); err != nil {
			return err
		}
		if ref, ok := review.TrackedCheckOf(repo, id); ok {
			sendDispositions(cmd.Context(), serviceURL, version, []review.CheckRef{ref}, service.ReviewDisposition{
				Kind: service.DispositionFindingOverridden, Key: id, Reason: review.DispositionReason(opts.reason),
			})
		}
		return nil
	}
	ref, err := overrideReview(cmd.OutOrStdout(), repo, opts.reason)
	if err != nil {
		return err
	}
	if ref != nil {
		sendDispositions(cmd.Context(), serviceURL, version, []review.CheckRef{*ref}, service.ReviewDisposition{
			Kind: service.DispositionReviewOverridden, Reason: review.DispositionReason(opts.reason),
		})
	}
	return nil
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
func overrideFinding(out io.Writer, repo, id, reason string) error {
	if err := checkReviewFindingID(id); err != nil {
		return err
	}
	override, added, err := review.OverrideFinding(repo, id, reason)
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

// undoFindingOverride removes one finding override and returns the id it was
// recorded under, or "" when nothing was overridden.
func undoFindingOverride(out io.Writer, repo, id string) (string, error) {
	if err := checkReviewFindingID(id); err != nil {
		return "", err
	}
	removed, found, err := review.UndoFindingOverride(repo, id)
	if err != nil {
		return "", err
	}
	if !found {
		fmt.Fprintf(out, "slopcop: review finding %s is not overridden; nothing changed\n", id)
		return "", nil
	}
	fmt.Fprintf(out, "slopcop: review finding %s is no longer overridden; later reviews may report it again, and the trees that passed because of it must be checked again before a push\n", removed.ID)
	return removed.ID, nil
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
		return writeJSON(out, struct {
			Overrides []review.FindingOverride `json:"overrides"`
		}{newest})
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
		fmt.Fprintf(out, "  %s (overridden %s)\n    Reason: %s\n", report.ReviewFindingLine(o.Finding), o.OverriddenAt.UTC().Format("2006-01-02 15:04 UTC"), report.Printable(o.Reason))
	}
	fmt.Fprintln(out, "slopcop: undo one with `slopcop override --undo <id>`")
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
func proposeOverride(out io.Writer, repo, reason, accept string) error {
	store, tree, err := openOverrideStore(repo)
	if err != nil {
		return err
	}
	defer store.Close()
	p, err := store.Propose(reason, tree)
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
		p.ID, what, report.Printable(p.Reason), accept, accept)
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
// tracked check its review ran beside, if any, and its reason. On success it
// ends with one line on errOut that says what is now approved; any refusal
// is a codedError naming the outcome.
func acceptProposal(out, errOut io.Writer, repo string) (*review.CheckRef, string, error) {
	store, tree, err := openOverrideStore(repo)
	if err != nil {
		return nil, "", err
	}
	defer store.Close()
	p, err := store.Accept(tree)
	if err != nil {
		return nil, "", acceptRefusal(repo, err)
	}
	fmt.Fprintf(out, "slopcop: accepted proposed override %s (proposed %s)\n  Reason: %s\n", p.ID, p.Time.UTC().Format("2006-01-02 15:04 UTC"), report.Printable(p.Reason))
	var ref *review.CheckRef
	if p.Unchecked {
		gitDir, err := gitx.Run(repo, "rev-parse", "--absolute-git-dir")
		if err != nil {
			return nil, "", err
		}
		fmt.Fprintf(out, "slopcop: approved tree %s with no slopcop check; this is recorded with the reason in %s\n", tree, filepath.Join(gitDir, "slopcop", "overrides.jsonl"))
	} else if ref, err = reportOverride(out, store, repo, tree); err != nil {
		return nil, "", err
	}
	fmt.Fprintln(errOut, acceptedLine(repo, p.ID, tree))
	return ref, p.Reason, nil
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
		fmt.Fprintf(out, "%s for tree %s (proposed %s, %s)\n  Reason: %s\n", p.ID, p.Tree, p.Time.UTC().Format("2006-01-02 15:04 UTC"), about, report.Printable(p.Reason))
	}
	fmt.Fprintf(out, "slopcop: accept the latest with `%s`\n", accept)
	return nil
}
