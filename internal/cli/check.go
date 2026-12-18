package cli

import (
	"bytes"
	"cmp"
	"context"
	"encoding/base64"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"maps"
	"net/url"
	"os"
	"path/filepath"
	"slices"
	"sort"
	"strconv"
	"strings"
	"sync"
	"time"
	"unicode"

	"github.com/spf13/cobra"

	"github.com/BrokkAi/slopcop/internal/attribution"
	"github.com/BrokkAi/slopcop/internal/config"
	"github.com/BrokkAi/slopcop/internal/gitx"
	agenthooks "github.com/BrokkAi/slopcop/internal/hooks"
	"github.com/BrokkAi/slopcop/internal/largefiles"
	"github.com/BrokkAi/slopcop/internal/report"
	"github.com/BrokkAi/slopcop/internal/reposize"
	"github.com/BrokkAi/slopcop/internal/review"
	"github.com/BrokkAi/slopcop/internal/service"
)

const (
	policyDirectory = ".slopcop/policies"
	failOnFinding   = "finding"
	// certaintyDefinite and certaintyAll are the --certainty values. The
	// service answers definite findings only unless asked for all.
	certaintyDefinite  = "definite"
	certaintyAll       = "all"
	invalidChange      = "invalid_change"
	invalidRequest     = "invalid_request"
	baseNotFound       = "base_not_found"
	repositoryTooLarge = "repository_too_large"
	// repositoryNotEnabledCode is --if-enabled's skip of a repository the
	// workspace does not have active, whatever its state.
	repositoryNotEnabledCode = "repository_not_enabled"
	// repositoryDisabledCode is the refusal of a check of a repository the
	// workspace has disabled, which only a person may turn back on.
	repositoryDisabledCode = "repository_disabled"
	// activeLimitCode is the refusal of a check of a repository past the
	// workspace's active-repository limit.
	activeLimitCode = "active_repository_limit_reached"
	// insufficientCreditsCode is the service's refusal (HTTP 402) of a check
	// the workspace has no checks or credits left to pay for.
	insufficientCreditsCode = "insufficient_credits"
	// supportContact is where a customer writes for help.
	supportContact = "support@slopcop.com"
	// reviewBusyCode is a check that gave up waiting for another review or
	// override in the same checkout.
	reviewBusyCode = "review_busy"
	// rateLimitedCode is the service's refusal of a request over its rate
	// limit, which says nothing about the change.
	rateLimitedCode = "rate_limited"
	// interruptedText is printed when Ctrl-C or SIGTERM stops a check that
	// was sent: a service that received it keeps it, so asking again picks up
	// its result.
	interruptedText = "slopcop: interrupted before the check answered. If the service received it, it keeps running it; run the same check again to pick up its result."
	// interruptedBeforeSendText is printed when the interrupt came during the
	// local work, before anything was sent.
	interruptedBeforeSendText = "slopcop: interrupted before the check was sent; nothing reached the service."
	// showExistingNotice is printed on stderr when --show-existing is passed.
	// emptyChangeNotice is printed on stderr with a report for an empty
	// patch, so a clean result is not read as a pass for work never sent.
	emptyChangeNotice = "slopcop: the working tree matches the base %s, so the patch is empty and no change was checked. " +
		"To check committed work, pass --base with the branch it targets, for example --base origin/main."
	// noReviewersNotice is printed when a check with no mode set runs only
	// the static half because no reviewers are configured.
	noReviewersNotice = "slopcop: no reviewers are configured, so only the static check ran. " +
		"Run `slopcop init` to add the local review, or `slopcop config set mode static` to stop this notice."
	reviewInterruptedText = "slopcop: local reviewers were stopped before the review finished; run the same check again to retry it."
	// bareCleanReport is the whole human report of a clean check with
	// nothing more to say.
	bareCleanReport    = "No new findings | Analysis complete\n"
	showExistingNotice = "slopcop: --show-existing is deprecated: the service lists only the findings a change introduced or touched, and every report counts the rest."
)

// staticOutcome holds one terminal result of the hosted half.
type staticOutcome struct {
	// response is the completed service response.
	response *service.Response
	// failure is a refused or locally failed static check.
	failure *service.Error
	// pending means the service is still running.
	pending *service.Pending
	// skipped is a static half that did not run and is not a failure: an
	// inactive repository bypassed by --if-enabled, a change with nothing
	// in scope, or a workspace out of checks.
	skipped *report.Skipped
	// exit is the static half's exit code.
	exit int
	// status is the static half's own status.
	status string
	// addedTo is the workspace the check added the repository to.
	addedTo *report.AddedWorkspace
	// pullRequestsTurnedOn is set when the check turned the repository's
	// pull request checks on.
	pullRequestsTurnedOn *report.PullRequestChecksTurnedOn
	// sizeBreakdown is the base tree's largest paths, for a repository the
	// service said is near or over its checkout size limit.
	sizeBreakdown *reposize.Breakdown
}

func runCheck(cmd *cobra.Command, opts *checkOptions, serviceFlag, version string) error {
	format, failOn, err := resolveEnums(opts)
	if err != nil {
		return err
	}
	if err := validateInclude(opts.include); err != nil {
		return err
	}
	// Definite is the service's own default, so it is not sent: a service
	// from before certainty refuses a field it does not know, and a check by
	// hand keeps the fingerprint of the Stop hook's.
	switch certainty := strings.ToLower(strings.TrimSpace(opts.certainty)); certainty {
	case "", certaintyDefinite:
		opts.certainty = ""
	case certaintyAll:
		opts.certainty = certaintyAll
	default:
		return fmt.Errorf("unknown certainty %q (expected definite or all)", opts.certainty)
	}
	if opts.showExisting {
		fmt.Fprintln(cmd.ErrOrStderr(), showExistingNotice)
	}
	if repo := legacyRepoRoot(opts.root); repo != "" {
		_ = cleanupInstalledLegacyRepository(repo)
	}
	reportOptions := report.Options{ShowExisting: opts.showExisting, Verbose: opts.verbose, Certainty: opts.certainty, SkillUpdated: syncSkillAndReport(cmd.ErrOrStderr(), cmd.ErrOrStderr(), skillRepoRoot(opts.root), version)}
	cfg, err := config.Load()
	if err != nil {
		return err
	}
	blockLevel, err := pushBlockLevel(cfg)
	if err != nil {
		return err
	}
	mode, fallback, err := resolveMode(opts.mode, opts.static, opts.ai, cfg, os.Getenv)
	if err != nil {
		return err
	}
	var settings review.Settings
	if mode != modeStatic {
		if opts.reviewTimeout < 0 {
			return fmt.Errorf("--review-timeout must be nonnegative")
		}
		settings, err = reviewSettings(cfg, opts.reviewTimeout)
		if err != nil {
			return err
		}
	}
	effectiveOpts := *opts
	effectiveOpts.mode = mode
	prepared, err := prepareCheck(&effectiveOpts, cfg, serviceFlag, version, failOn)
	// A change whose every file the repository's own exclusions keep out of
	// checks leaves nothing to send or review, so it neither waits for the
	// review store nor spends a hosted check. The first check 'enable' runs
	// is still sent, since that is how the repository gets added.
	nothingToCheck := func() (bool, error) {
		if err != nil || opts.enable != nil {
			return false, nil
		}
		return prepared.nothingInScope(mode)
	}
	if skip, skipErr := nothingToCheck(); skipErr != nil {
		return skipErr
	} else if skip {
		return excludedOnlyCheck(cmd, opts, prepared, mode, fallback, format, reportOptions)
	}
	// A CI job keeps its static-only output as before. Elsewhere, say once
	// per check why the review did not run and how to turn it on or quiet
	// this line: after the skip above, which runs no static check either.
	if fallback == staticForNoReviewers {
		fmt.Fprintln(cmd.ErrOrStderr(), noReviewersNotice)
	}
	// The review store is taken before anything is sent, so a check that
	// cannot review spends no hosted check. After a wait the checkout may have
	// moved on, and the check covers what is there now.
	var store *review.Store
	var storeErr error
	if err == nil && mode != modeStatic {
		var waited bool
		store, waited, storeErr = review.WaitStore(cmd.Context(), prepared.repoRoot, settings.Timeout, func() {
			fmt.Fprintf(cmd.ErrOrStderr(), "slopcop: %v; waiting up to %s for it to finish.\n", review.ErrBusy, settings.Timeout)
		})
		defer store.Close()
		if waited && storeErr == nil {
			prepared, err = prepareCheck(&effectiveOpts, cfg, serviceFlag, version, failOn)
			// The checkout may have moved on to a change with nothing left
			// in scope while this check waited.
			if skip, skipErr := nothingToCheck(); skipErr != nil {
				return skipErr
			} else if skip {
				return excludedOnlyCheck(cmd, opts, prepared, mode, fallback, format, reportOptions)
			}
		}
	}
	if cmd.Context().Err() != nil {
		fmt.Fprintln(cmd.ErrOrStderr(), interruptedBeforeSendText)
		return silentExit{interruptCode(cmd.Context())}
	}
	if err != nil {
		// A key this slopcop does not read may be a newer release's, so the
		// failure looks for one and says what to do.
		var unknown *reposize.UnknownKeyError
		if errors.As(err, &unknown) {
			failure := unknownConfigKey(cmd.Context(), cmd.ErrOrStderr(), unknown, version, checkReleases())
			if cmd.Context().Err() != nil {
				fmt.Fprintln(cmd.ErrOrStderr(), interruptedBeforeSendText)
				return silentExit{interruptCode(cmd.Context())}
			}
			return checkFailure(cmd, failure, format, opts.sarifFile, reportOptions)
		}
		return err
	}
	// Read before this check's review replaces the record: a hosted check
	// of this tree an earlier run left running may still report findings.
	earlierPending := pendingBefore(store, prepared.snapshot.Tree)
	if errors.Is(storeErr, review.ErrBusy) {
		return checkFailure(cmd, reviewBusy(settings.Timeout), format, opts.sarifFile, reportOptions)
	}
	failOn = prepared.failOn
	blockLevel = prepared.pushLevel
	reportOptions.OmittedFiles = prepared.omittedFor(mode)
	reportOptions.BinaryFiles = prepared.binaryFiles
	reportOptions.Source = treeSource(prepared.repoRoot, prepared.checkedTree)
	if notice := omittedFilesNotice(reportOptions.OmittedFiles); notice != "" {
		fmt.Fprintln(cmd.ErrOrStderr(), notice)
	}
	if notice := dependencyLockfilesNotice(prepared.dependencies, prepared.unsentDependencies); notice != "" && mode != modeAI {
		fmt.Fprintln(cmd.ErrOrStderr(), notice)
	}
	if notice := withheldSecretsNotice(prepared.snapshot.Withheld); notice != "" {
		fmt.Fprintln(cmd.ErrOrStderr(), notice)
	}
	unreviewedIncludeNotice(cmd.ErrOrStderr(), prepared, mode)
	if unverified := report.UnverifiedBinaryFiles(prepared.binaryFiles); len(unverified) > 0 {
		fmt.Fprintf(cmd.ErrOrStderr(), "slopcop: %d changed binary file(s) could not be verified as a known format, so their content has not been fully reviewed. The report lists them.\n", len(unverified))
	}
	// How the base was chosen applies to both halves, so it is said before
	// either starts.
	if prepared.base.warning != "" {
		fmt.Fprintln(cmd.ErrOrStderr(), prepared.base.warning)
	}
	if opts.verbose {
		for _, note := range prepared.base.notes {
			fmt.Fprintln(cmd.ErrOrStderr(), note)
		}
	}
	attr := attribution.Detect(prepared.repoRoot)
	prepared.request.Attribution = attr
	prepared.request.LocalReview = localReviewPlan(mode, fallback, configuredReviewers(cfg), version)
	prepared.request.Workflow = workflowOfCheck(prepared.request.RepoURL)
	// Whether the workspace lets the check run at all is settled before the
	// reviewers start, so a refused check neither spends reviewer time nor
	// reports a review beside its refusal.
	var static staticOutcome
	gate := gateSend
	if !prepared.onlyOmitted() && mode != modeAI {
		static, gate = gateCheck(cmd, opts, &prepared, version)
	}
	if gate == gateInactive {
		// The last review on record may be of this same tree. Its static
		// half is now refused, so withdraw the tree's approval first, then
		// record the refusal, or `slopcop override` would still trust the
		// earlier static pass.
		if err := review.Unmark(prepared.repoRoot, prepared.snapshot.Tree); err != nil {
			return err
		}
		// A store another check holds is not a reason to lose the refusal's
		// own report, so failing to record it is only said.
		if err := recordStaticRefusal(prepared.repoRoot, prepared.snapshot.Tree, static, store); err != nil {
			fmt.Fprintf(cmd.ErrOrStderr(), "slopcop: could not record the refusal in the local review state, so check again before `slopcop override`: %v\n", err)
		}
		mode = modeStatic
		reportOptions.OmittedFiles = prepared.omittedFor(mode)
	}
	// Whether the tree was approved before this check started tells, at its
	// end, whether a standing approval is one this check may withdraw, or
	// one another check gave while this one ran. A static-only check that
	// approves a tree notes when, so one that renews an approval the tree
	// already had counts as given while this one ran.
	approvedBefore, checkStarted := true, time.Now()
	if mode != modeStatic {
		approvedBefore, _ = review.Reviewed(prepared.repoRoot, prepared.snapshot.Tree)
	}
	var verdict review.Verdict
	var reviewDone chan review.Verdict
	if mode != modeStatic {
		reviewDone = make(chan review.Verdict, 1)
		// The review says that its reviewers are starting from its own
		// goroutine, while the static half reports on this one, so stderr
		// takes one lock until the check ends.
		stderr := cmd.ErrOrStderr()
		cmd.SetErr(&lockedStderr{lock: &sync.Mutex{}, out: stderr})
		defer cmd.SetErr(stderr)
		go func() {
			v := review.Verdict{Status: review.StatusFailed}
			if storeErr != nil {
				v.Error = storeErr.Error()
				reviewDone <- v
				return
			}
			capture, err := review.NewCaptureWithBaseTree(prepared.repoRoot, prepared.snapshot.Branch, prepared.request.BaseCommit, prepared.reviewBaseTree, prepared.snapshot.Tree, prepared.reviewTree, prepared.reviewMergedIn, prepared.reviewUnattributed)
			if err != nil {
				v.Error = err.Error()
				reviewDone <- v
				return
			}
			capture.NonCode = prepared.reviewNonCode
			if err := capture.SetLeftOut(prepared.repoRoot, reviewLeftOutFiles(prepared.reviewLeftOut)); err != nil {
				v.Error = err.Error()
				reviewDone <- v
				return
			}
			// The workspace's shared finding overrides are read first, so
			// the review leaves out what another member overrode. It runs
			// beside the static half and is bounded: see syncSharedOverrides.
			workspace := opts.workspace
			if prepared.client != nil && prepared.client.Workspace != "" {
				// The static half already resolved it to an id.
				workspace = prepared.client.Workspace
			}
			syncSharedOverrides(cmd.Context(), cmd.ErrOrStderr(), opts.verbose, cfg, serviceFlag, version, workspace, prepared.repoRoot)
			v = review.Run(cmd.Context(), store, capture, review.Options{
				Mode:       mode,
				Root:       prepared.repoRoot,
				BaseCommit: prepared.request.BaseCommit,
				Intent:     opts.intent,
				Settings:   settings,
				Starting:   func() { reviewersStartingNotice(cmd.ErrOrStderr(), settings) },
				Scope:      prepared.reviewScope,
			})
			reviewDone <- v
		}()
	}
	// The repository's code health is read beside the static half, so it
	// adds no time to the check unless the lookup outlasts it.
	health := noHealth
	if gate == gateSend && format != report.FormatSARIF {
		health = startHealthLookup(cmd.Context(), prepared.client, prepared.repositoryID, prepared.repoRoot, prepared.request.BaseCommit, prepared.snapshot.Tree)
	}
	switch {
	case gate != gateSend:
	case prepared.onlyOmitted():
		static = omittedOnlyOutcome(prepared)
		fmt.Fprintln(cmd.ErrOrStderr(), "slopcop: "+static.skipped.Message)
	case mode != modeAI:
		static = runStaticCheck(cmd, opts, &prepared, failOn, true)
		reportOptions.OmittedFiles = prepared.omittedFor(mode)
		reportOptions.Source = treeSource(prepared.repoRoot, prepared.checkedTree)
	default:
		static = staticOutcome{exit: 0, status: "clean"}
	}
	if earlierPending && staticRateLimited(static, mode) {
		static = stillPending(cmd, static)
	}
	reviewRunning := false
	if reviewDone != nil {
		select {
		case verdict = <-reviewDone:
		default:
			reviewRunning = true
			verdict = <-reviewDone
		}
		// Only a review that finished read the excluded files --include or
		// [review] brought into it.
		// A reviewer that could not read some changed file says so in a
		// message, not by path, so then none of them counts as read.
		unread := slices.ContainsFunc(verdict.Reviewers, func(r review.Reviewer) bool { return r.UnreadChange != "" })
		if unread || verdict.Incomplete || (verdict.Status != review.StatusClean && verdict.Status != review.StatusFindings) {
			reportOptions.OmittedFiles = prepared.omittedFor(modeStatic)
		}
	}
	if outOfChecks(static) {
		// Said once the review has ended, so the line claims a review only
		// when one finished.
		static.skipped.Message = noChecksLeftMessage(mode, verdict.Status, prepared.reviewBaseTree != "", static.skipped.Changes)
		fmt.Fprintln(cmd.ErrOrStderr(), "slopcop: "+static.skipped.Message+" "+static.skipped.Remedy)
	}
	// A review-only check approves nothing where the static half could have
	// run, or `--mode ai` would be a way past the static half at the push
	// gate. It approves on the review alone only where the static half
	// cannot run: no origin, no login, or an origin with no branch yet.
	staticRequired, originEmpty := false, false
	if mode == modeAI {
		staticRequired, originEmpty = staticAvailability(cmd.Context(), cfg, serviceFlag, prepared.repoRoot)
	}
	var checkRef *review.CheckRef
	if store != nil {
		if staticRequired {
			// Recorded so that `slopcop override` will not approve the tree
			// on this review either.
			if err := store.SetStaticRequired(verdict); err != nil {
				verdict.Status = review.StatusFailed
				verdict.Error = err.Error()
			}
		}
		if mode == modeBoth {
			// An override may accept a failed analyzer run only beside a
			// review that passed, or whose findings it accepts with it.
			notRun := review.StaticRan
			if reviewPasses(mode, verdict, prepared) || verdict.Overridable() {
				notRun = staticNotRun(static, mode, blockLevel)
			}
			if err := store.SetStatic(static.exit, static.status, !staticAccepts(static, prepared.reviewBaseTree != "", mode, blockLevel), notRun); err != nil {
				verdict.Status = review.StatusFailed
				verdict.Error = err.Error()
			}
		}
		// Only for later overrides to find the check, so a failure here is
		// not the check's.
		if checkRef = reviewCheckRef(mode, static, prepared.client); checkRef != nil {
			_ = store.SetCheck(*checkRef, verdict)
		}
		if err := store.Close(); err != nil {
			verdict.Status = review.StatusFailed
			verdict.Error = err.Error()
		}
	}
	if cmd.Context().Err() != nil {
		if static.exit == service.ExitInterrupted {
			fmt.Fprintln(cmd.ErrOrStderr(), interruptedText)
			if reviewRunning {
				fmt.Fprintln(cmd.ErrOrStderr(), "slopcop: the local review was stopped.")
			}
		} else {
			fmt.Fprintln(cmd.ErrOrStderr(), reviewInterruptedText)
		}
		return silentExit{interruptCode(cmd.Context())}
	}

	// A finding override the review relied on may have been undone while
	// the static half ran: then the review is not what the overrides now say.
	if mode != modeStatic && (verdict.Status == review.StatusClean || verdict.Status == review.StatusFindings) {
		if hold, err := review.OverridesHold(prepared.repoRoot, verdict); err != nil || !hold {
			verdict.Status = review.StatusFailed
			verdict.Error = "a finding override this review relied on was undone while the check ran; run slopcop check again"
			if err != nil {
				verdict.Error = "read review finding overrides: " + err.Error()
			}
		}
	}
	// Only a --fail-on never the caller passed keeps review findings from
	// failing the check. The repository's [check] fail_on rates static
	// severities, which review findings do not have, and a change could set
	// it to never to silence its own review.
	reviewFails := verdict.Status == review.StatusFindings && strings.ToLower(strings.TrimSpace(opts.failOn)) != "never"
	exit := static.exit
	if mode != modeStatic {
		if reviewFails {
			exit = service.ExitFindings
		} else if static.exit != service.ExitFindings && static.exit != service.ExitNeedsPerson && static.exit != service.ExitPending && (verdict.Status == review.StatusFailed || verdict.Incomplete) {
			// A pending static result keeps its exit: it tells the caller to
			// run the same check again, which also runs the review again, and
			// the failed review stays visible in the report. Incomplete would
			// hide that the service has a result coming.
			exit = service.ExitIncomplete
		}
	}
	status := static.status
	switch exit {
	case service.ExitFindings:
		status = "findings"
	case service.ExitNeedsPerson:
		status = "failed"
	case service.ExitIncomplete:
		if static.status == "failed" {
			status = "failed"
		} else {
			status = "incomplete"
		}
	case service.ExitPending:
		status = "pending"
	}
	// Status says what the check found and --fail-on only what exits
	// nonzero, so findings below the threshold, or with --fail-on never,
	// still read as findings.
	if static.status == service.StatusFindings || verdict.Status == review.StatusFindings {
		status = service.StatusFindings
	}
	reportOptions.Status = status
	reviewFailed := mode != modeStatic && reviewFails
	reportOptions.ExitReason = exitReason(exit, static.exit, reviewFailed)
	if mode != modeAI && status != static.status {
		reportOptions.StaticStatus = static.status
	}
	switch {
	case gate == gateInactive:
		reportOptions.ReviewSkipped = report.ReviewSkippedRepositoryInactive
	case mode != modeStatic:
		reportOptions.Review = &verdict
	default:
		reportOptions.ReviewSkipped = reviewSkippedReason(fallback)
	}
	reportOptions.EmptyChange = prepared.bytes == 0
	reportOptions.SizeBreakdown = static.sizeBreakdown
	reportOptions.LargeFiles = findLargeFiles(cmd, opts.verbose, prepared)
	if prepared.client != nil {
		reportOptions.Workspace = prepared.client.Workspace
		reportOptions.Service = reportedService(prepared.client.BaseURL)
	}
	// The first check 'enable' runs is how the repository gets added, and
	// right after enabling there is usually nothing to check yet. Its line
	// that the repository was added says all there is, so an empty, clean
	// first check whose report would say only that prints no report, no
	// empty-patch notice and no push line.
	if opts.enable != nil && format == report.FormatHuman && prepared.bytes == 0 && len(prepared.omittedFiles) == 0 &&
		static.addedTo != nil && static.response != nil && exit == service.ExitClean {
		withAdded := reportOptions
		withAdded.AddedTo = static.addedTo
		var rendered bytes.Buffer
		if err := report.Write(&rendered, *static.response, format, withAdded); err == nil && rendered.String() == bareCleanReport {
			warnLowCredits(cmd, static.response)
			return silentExit{exit}
		}
	}
	if prepared.bytes == 0 && len(prepared.omittedFiles) == 0 {
		fmt.Fprintf(cmd.ErrOrStderr(), emptyChangeNotice+"\n", shortSHA(prepared.request.BaseCommit))
		// A base the CLI moved explains an empty patch the user did not
		// expect from the base they named, so say so even without --verbose.
		if !opts.verbose {
			for _, note := range prepared.base.notes {
				fmt.Fprintln(cmd.ErrOrStderr(), note)
			}
		}
	}
	// A change the repository's own exclusions emptied leaves the reviewers
	// nothing to read, so an empty review passes it, as the service's
	// "Nothing checked" does. A clean upstream merge whose synthetic review
	// baseline absorbed all merged-in changes likewise leaves nothing new to
	// review locally while the static half still checks the real-base patch.
	// The size filter emptying a change is not the same: those files are in
	// scope but went unread, so it stays unapproved.
	excludedOnly := prepared.onlyExcluded()
	reviewPassed := reviewPasses(mode, verdict, prepared)
	staticPassed := staticApproves(static, verdict, prepared.reviewBaseTree != "", mode, blockLevel)
	nonempty := (prepared.bytes > 0 || excludedOnly) && (static.response != nil || (reviewPassed && mode != modeStatic))
	if prepared.bytes > 0 && (static.response != nil || static.pending != nil || mode != modeStatic) {
		// A static-only check keeps no review record; this note tells an
		// override that a check of some kind ran here, a pending one too.
		if err := review.NoteChecked(prepared.repoRoot, prepared.snapshot.Tree); err != nil {
			return err
		}
	}
	reviewOnlyRefused := staticRequired && reviewPassed && nonempty
	keptApproval := false
	reportOptions.Approved = reviewPassed && staticPassed && nonempty && !staticRequired
	if reportOptions.Approved {
		mark := review.MarkReviewed
		if mode == modeAI {
			// The push gate refuses this approval once the static half
			// can run, as after logging in again or the first push.
			mark = review.MarkReviewedWithoutStatic
		}
		if mode == modeStatic {
			if err := review.NoteStaticApproval(prepared.repoRoot, prepared.snapshot.Tree); err != nil {
				return err
			}
		}
		if err := mark(prepared.repoRoot, prepared.snapshot.Tree); err != nil {
			return err
		}
		// A finding override the review relied on may have been undone after
		// the review recorded the tree on it and before this approval, too
		// late for the undo to withdraw it. Then the approval does not stand.
		if mode != modeStatic {
			hold, err := review.OverridesHold(prepared.repoRoot, verdict)
			if err != nil {
				if unmarkErr := review.Unmark(prepared.repoRoot, prepared.snapshot.Tree); unmarkErr != nil {
					return unmarkErr
				}
				return err
			}
			if !hold {
				if err := review.Unmark(prepared.repoRoot, prepared.snapshot.Tree); err != nil {
					return err
				}
				// The result fails as the earlier guard makes it fail: the
				// review is no longer what the overrides say.
				reportOptions.Approved = false
				verdict.Status = review.StatusFailed
				verdict.Error = "a finding override this review relied on was undone while the check ran; run slopcop check again"
				if exit == service.ExitClean {
					exit = service.ExitIncomplete
					reportOptions.Status = "incomplete"
				}
			}
		}
	} else if mode == modeStatic && outOfChecks(static) {
		// Nothing judged the tree this time, so an approval an earlier
		// check gave this same tree stands, and none is given.
	} else if prepared.bytes > 0 || len(prepared.omittedFiles) > 0 {
		// A later failed decision also withdraws an override for this tree,
		// unless this check found nothing against the tree and the approval
		// came from another check while this one ran: a static-only check
		// run because the reviewers hung, which this check's late end must
		// not undo.
		keptApproval, err = keepsLaterApproval(prepared, approvedBefore, checkStarted, mode, verdict, static, blockLevel)
		if err != nil {
			return err
		}
		if !keptApproval {
			// A static-only check that does not approve the tree also
			// withdraws a static approval noted for it, so no hung check
			// restores that one later.
			if mode == modeStatic {
				if err := review.ForgetStaticApproval(prepared.repoRoot, prepared.snapshot.Tree); err != nil {
					return err
				}
			}
			if err := review.Unmark(prepared.repoRoot, prepared.snapshot.Tree); err != nil {
				return err
			}
			// A static-only check may have noted and marked its approval
			// between the decision above and the withdrawal. It notes
			// before it marks, so a note seen now restores the approval,
			// and one not seen yet comes with a mark written after this.
			if keptApproval, err = keepsLaterApproval(prepared, true, checkStarted, mode, verdict, static, blockLevel); err != nil {
				return err
			}
		}
	}
	advisory := 0
	if mode != modeAI && static.response != nil && static.response.KnownStatus() {
		advisory = advisoryFindings(*static.response, blockLevel, pullRequestLevel(prepared.repositoryFailOn))
	}
	reportOptions.AdvisoryFindings = advisory
	if static.response != nil {
		reportOptions.AddedTo = static.addedTo
		reportOptions.PullRequestChecksTurnedOn = static.pullRequestsTurnedOn
		reportOptions.Health = health()
	}
	render := func(w io.Writer, format string) error {
		switch {
		case mode == modeAI:
			return report.WriteAI(w, format, reportOptions)
		case static.response != nil:
			return report.Write(w, *static.response, format, reportOptions)
		case static.failure != nil:
			return report.WriteFailure(w, static.failure, format, reportOptions)
		case static.pending != nil:
			return report.WritePending(w, *static.pending, format, reportOptions)
		case static.skipped != nil:
			return report.WriteSkipped(w, *static.skipped, format, reportOptions)
		default:
			return report.WriteFailure(w, &service.Error{Body: service.ErrorBody{Message: "static check failed"}}, format, reportOptions)
		}
	}
	if err := render(cmd.OutOrStdout(), format); err != nil {
		return err
	}
	if err := writeSARIFFile(opts.sarifFile, render); err != nil {
		return err
	}
	overridable := verdict.Overridable() && (staticAccepts(static, prepared.reviewBaseTree != "", mode, blockLevel) || staticNotRun(static, mode, blockLevel) != review.StaticRan)
	if notice := reviewFailureNotice(reportOptions.ExitReason, failingReviewFindings(verdict), failOn, format, overridable); notice != "" {
		fmt.Fprintln(cmd.ErrOrStderr(), notice)
	}
	if notice := runFailureNotice(static, verdict, prepared, mode, blockLevel); notice != "" {
		fmt.Fprintln(cmd.ErrOrStderr(), notice)
	}
	if notice := incompletePoliciesNotice(static.response, format); notice != "" {
		fmt.Fprintln(cmd.ErrOrStderr(), notice)
	}
	// In every format, since an agent reads json and pushes on approved.
	if reviewOnlyRefused {
		fmt.Fprintf(cmd.ErrOrStderr(), reviewOnlyRefusedNotice+"\n", shortSHA(prepared.snapshot.Tree))
	}
	if reportOptions.Approved && originEmpty {
		fmt.Fprintf(cmd.ErrOrStderr(), firstPushApprovalNotice+"\n", shortSHA(prepared.snapshot.Tree), shortSHA(prepared.request.BaseCommit))
	}
	if format == report.FormatHuman {
		warnLowCredits(cmd, static.response)
		printHealthNotice(cmd.ErrOrStderr(), reportOptions.Health, prepared.request.RepoURL, time.Now())
	}
	// In every format: an agent reads json, where the same notes are under
	// "setup", and a person reads this.
	printSetupNotes(cmd.ErrOrStderr(), static.response)
	// Say whether the tree may be pushed only where the push gate is
	// installed, and only when the check produced a result to judge: after a
	// refusal or a pending check, the static half's own message already says
	// what happened. It goes to stderr in every format: an agent reads json,
	// and without this line one took the incomplete notice for a block.
	judged := static.response != nil || mode != modeStatic
	if judged && agenthooks.GateInstalled(prepared.repoRoot) {
		tree := shortSHA(prepared.snapshot.Tree)
		if reportOptions.Approved && outOfChecks(static) {
			fmt.Fprintf(cmd.ErrOrStderr(), "slopcop: tree %s may be pushed: it passed the local review. The static check was skipped, as the workspace has no checks left.\n", tree)
		} else if reportOptions.Approved {
			fmt.Fprintf(cmd.ErrOrStderr(), "slopcop: tree %s may be pushed: it passed the check.\n", tree)
		} else if keptApproval {
			fmt.Fprintf(cmd.ErrOrStderr(), keptApprovalNotice+"\n", tree)
		} else {
			reason := approvalReason(prepared.bytes == 0 && !excludedOnly, reviewPassed, verdict, static, mode, blockLevel)
			if reviewOnlyRefused {
				reason = reviewOnlyReason
			}
			fmt.Fprintf(cmd.ErrOrStderr(), "slopcop: tree %s may not be pushed yet: %s.\n", tree, reason)
		}
		if reportOptions.Approved || keptApproval {
			if notice := untrackedApprovedNotice(prepared.repoRoot, prepared.snapshot.Untracked); notice != "" {
				fmt.Fprintln(cmd.ErrOrStderr(), notice)
			}
		}
	}
	// In every format, since an agent reads json and pushes on approved.
	if reportOptions.Approved && advisory > 0 && agenthooks.GateInstalled(prepared.repoRoot) {
		fmt.Fprintln(cmd.ErrOrStderr(), advisoryNotice(advisory, blockLevel, prepared.repositoryFailOn))
	}
	reportReview(cmd, checkRef, prepared.client, prepared.repoRoot, prepared.request.RepoURL, prepared.snapshot.Branch, verdict, settings, version, opts.verbose)
	reportReviewSummary(cmd, prepared.request.LocalReview, static, prepared.client, verdict, opts.verbose)
	return silentExit{exit}
}

// keptApprovalNotice says a check left in place an approval another check
// gave the tree while it ran.
const keptApprovalNotice = "slopcop: tree %s may be pushed: another check approved it while this one ran, and this check found nothing against it, as its review did not finish. Its approval stands"

// keepsLaterApproval says whether a check that did not approve its tree
// leaves the tree's approval standing: the review did not finish (it failed,
// timed out or was stopped, with no findings), the static half reported
// nothing at or above the push level, and the approval was given after this
// check started, as by a `slopcop check --mode static` run while this
// check's reviewers hung, including one that renewed an earlier approval. A check that found something, or one that started
// after the approval, withdraws it as before.
func keepsLaterApproval(prepared preparedCheck, approvedBefore bool, started time.Time, mode string, verdict review.Verdict, static staticOutcome, level string) (bool, error) {
	if mode == modeStatic || verdict.Status != review.StatusFailed {
		return false, nil
	}
	// A review can fail after a reviewer found something, as when its state
	// cannot be saved; those findings count against the tree all the same.
	if slices.ContainsFunc(verdict.Reviewers, func(r review.Reviewer) bool { return r.Status == review.StatusFindings }) {
		return false, nil
	}
	if !staticPasses(static, mode, level) && staticNotRun(static, mode, level) == review.StaticRan {
		return false, nil
	}
	// A static-only check notes its approval before it marks the tree, so
	// one that approved it since this check started stands even if its mark
	// is not written yet, or lands just as this check would withdraw it: the
	// mark is written here too, and the two writes agree.
	if review.StaticApprovedSince(prepared.repoRoot, prepared.snapshot.Tree, started) {
		return true, review.MarkReviewed(prepared.repoRoot, prepared.snapshot.Tree)
	}
	if approvedBefore {
		return false, nil
	}
	return review.Reviewed(prepared.repoRoot, prepared.snapshot.Tree)
}

// staticFailure prints a refused or locally failed static check's code,
// message, and remedy on stderr and returns it as the static half's outcome.
func staticFailure(cmd *cobra.Command, err error) staticOutcome {
	var serviceError *service.Error
	if !errors.As(err, &serviceError) {
		serviceError = &service.Error{Body: service.ErrorBody{Message: err.Error()}}
	}
	text := remedyText(serviceError)
	var withHint hinted
	if errors.As(err, &withHint) {
		if hint := withHint.hint(); hint != "" {
			text += "\n" + hint
		}
	}
	if code := serviceError.Body.Code; code != "" {
		text = "slopcop: " + code + ": " + text
	}
	fmt.Fprintln(cmd.ErrOrStderr(), text)
	code := service.ExitIncomplete
	if serviceError.NeedsPerson() {
		code = service.ExitNeedsPerson
	}
	return staticOutcome{failure: serviceError, exit: code, status: "failed"}
}

// pendingBefore says the last check in store was of tree and left its
// hosted check running.
func pendingBefore(store *review.Store, tree string) bool {
	if store == nil {
		return false
	}
	last, err := store.Last()
	return err == nil && last != nil && last.Capture.Tree == tree && last.StaticStatus == "pending"
}

// stillPending is the outcome of a check of a tree whose hosted check an
// earlier run left running, when the service rate-limited this one: the
// earlier check may still report findings, so the static half is pending,
// not a refusal an override could accept.
func stillPending(cmd *cobra.Command, limited staticOutcome) staticOutcome {
	pending := &service.Pending{
		RetryAfter: limited.failure.RetryAfterSeconds(),
		Message:    "The check an earlier run sent for this tree is still running, and the service rate-limited asking for it.",
		Remedy:     "Run the same check again to wait for its result.",
	}
	if pending.RetryAfter <= 0 {
		pending.RetryAfter = 5
	}
	fmt.Fprintln(cmd.ErrOrStderr(), "slopcop: "+pending.Message+" "+pending.Remedy)
	return staticOutcome{pending: pending, exit: service.ExitPending, status: "pending"}
}

// gateResult is what gateCheck decided about the hosted half.
type gateResult int

const (
	// gateSend lets the check be sent.
	gateSend gateResult = iota
	// gateStatic stops only the hosted half: on a failure of its own, such
	// as no login or an unreachable service, or on --if-enabled's skip of an
	// inactive repository. The local review still runs: it needs neither the
	// service nor an active repository.
	gateStatic
	// gateInactive refuses the whole check: the workspace has not added the
	// repository, has disabled it, or has it past the active limit, so
	// nothing is reviewed either.
	gateInactive
)

// gateCheck decides, before anything is reviewed or sent, whether the check
// may run: it picks the workspace and looks up the repository. A repository
// the workspace has never added is added by the check itself, so an agent
// does not have to stop and ask. It runs before the local reviewers start, so
// a refused check of a repository the workspace has disabled spends no
// reviewer time and reports no review beside its refusal. Unless it returns
// gateSend, the outcome is the static half's.
func gateCheck(cmd *cobra.Command, opts *checkOptions, prepared *preparedCheck, version string) (staticOutcome, gateResult) {
	if prepared.staticErr != nil {
		return staticFailure(cmd, prepared.staticErr), gateStatic
	}
	client := prepared.client
	noticeService(cmd.ErrOrStderr(), client.BaseURL)
	noticeUpdates(cmd, client, version)
	if err := useWorkspace(cmd.Context(), client, prepared.choice); err != nil {
		return staticFailure(cmd, err), gateStatic
	}
	// Before the lookup that may lead to adding the repository, so the
	// person reads which workspace that would be.
	unmappedNotice(cmd, client, prepared.choice)
	repository, err := checkRepository(cmd.Context(), client, prepared.repoRoot)
	if err != nil {
		return staticFailure(cmd, err), gateStatic
	}
	// The listing names the workspace the check runs in, which the change
	// key is a hash of, whether or not that workspace tracks reviews.
	prepared.workspaceID = firstWorkspaceID(client.Workspace, repository.listedIn)
	prepared.repositoryID = repository.ID
	setChangeLink(&prepared.request, prepared.workspaceID, prepared.repoRoot, prepared.snapshot.Branch)
	prepared.pullRequestsWarned = warnPullRequestChecksElsewhere(cmd, client, repository)
	// Adding is not turning back on: a disabled repository stays the
	// workspace's choice.
	if repository.State == statusNotAdded {
		prepared.request.AddRepository = true
		return staticOutcome{}, gateSend
	}
	if repository.Active {
		return staticOutcome{}, gateSend
	}
	if opts.ifEnabled {
		name := repositoryDisplayName(repository)
		message := fmt.Sprintf("%s %s, so nothing was checked.", name, inactiveReason(repository.State))
		fmt.Fprintln(cmd.ErrOrStderr(), "slopcop: "+message)
		return staticOutcome{skipped: &report.Skipped{Code: repositoryNotEnabledCode, State: repository.State, Repository: name, Message: message}, status: "skipped"}, gateStatic
	}
	switch repository.State {
	case statusDisabled:
		return staticFailure(cmd, repositoryDisabled(repository)), gateInactive
	case statusOverLimit:
		return staticFailure(cmd, repositoryOverLimit(repository)), gateInactive
	}
	// On an unsupported host: the service's refusal says what to do, so the
	// check is sent for it.
	return staticOutcome{}, gateSend
}

// refusalLockWait bounds how long recording a refusal waits for another
// slopcop process to release the review store.
const refusalLockWait = 5 * time.Second

// recordStaticRefusal marks the last local review's static half as refused
// and blocking when that review is of tree, so no override builds on a static
// pass the workspace has since refused. A review of another tree keeps its
// own static result. held is the store when this check already has it, and
// stays open.
func recordStaticRefusal(root, tree string, static staticOutcome, held *review.Store) error {
	store := held
	if store == nil {
		// An override holds the store only briefly, so wait it out rather than
		// leave it a passing static result to approve the tree with afterwards.
		var err error
		if store, _, err = review.WaitStore(context.Background(), root, refusalLockWait, nil); err != nil {
			return err
		}
		defer store.Close()
	}
	last, err := store.Last()
	if err == nil && last != nil && last.Capture.Tree == tree {
		err = store.SetStatic(static.exit, static.status, true, review.StaticRan)
	}
	return err
}

// reviewBusy is the failure of a check that gave up waiting for another
// review or override in this checkout. Nothing was sent or reviewed.
func reviewBusy(limit time.Duration) *service.Error {
	return &service.Error{Body: service.ErrorBody{
		Code:      reviewBusyCode,
		Message:   fmt.Sprintf("Another slopcop review or override in this checkout was still running after %s, so this check did not run and spent no static check.", limit),
		Remedy:    "Run the same check again when it finishes, or give it longer with --review-timeout.",
		Retryable: true,
	}}
}

// repositoryOverLimit is the local refusal of a check of a repository the
// workspace has enabled but cannot keep active past its limit. It carries the
// service's own code for that state.
func repositoryOverLimit(repository statusRepository) *service.Error {
	return &service.Error{Body: service.ErrorBody{
		Code:      activeLimitCode,
		Message:   fmt.Sprintf("%s is over your SlopCop workspace's active-repository limit, so the check did not run.", repositoryDisplayName(repository)),
		Remedy:    "The workspace's owner chooses which repositories stay active on the Repositories page, or unlocks the workspace.",
		Retryable: false,
	}}
}

// runStaticCheck sends the hosted half, which gateCheck already let through,
// and returns its outcome. skipOutOfChecks makes the refusal of a workspace
// out of checks a skip, for a check a local review can still decide; an
// audit, which is static only, keeps it a failure.
func runStaticCheck(cmd *cobra.Command, opts *checkOptions, prepared *preparedCheck, failOn string, skipOutOfChecks bool) staticOutcome {
	client, request := prepared.client, prepared.request
	if opts.verbose {
		fmt.Fprintf(
			cmd.ErrOrStderr(),
			"slopcop: POST %s/v1/check base %s (%d file(s), %d bytes, fail-on %s)\n",
			client.BaseURL, shortSHA(request.BaseCommit), prepared.files, prepared.bytes, failOn,
		)
		if attributed := request.Attribution; attributed != nil {
			fmt.Fprintf(cmd.ErrOrStderr(), "slopcop: attribution %s session %s\n", attributed.Harness, attributed.SessionID)
			for _, model := range attributed.Models {
				fmt.Fprintf(cmd.ErrOrStderr(), "slopcop:   %s effort %s wrote %s\n", model.Model, valueOr(model.Effort, "unknown"), strings.Join(model.Files, ", "))
			}
		}
	}
	ctx, cancel := context.WithTimeout(cmd.Context(), client.Timeout())
	defer cancel()
	var verbose io.Writer
	if opts.verbose {
		verbose = cmd.ErrOrStderr()
	}
	response, err := sendCheck(ctx, client, &request, verbose)
	if errors.As(err, new(errIncludeRefused)) && prepared.dropInclude() {
		// Sent again as a service from before include takes it: without
		// the patterns, and without the files they brought back. The
		// caller's report then omits them again.
		request.Include, request.Change = nil, prepared.request.Change
		response, err = sendCheck(ctx, client, &request, verbose)
		if err == nil {
			fmt.Fprintln(cmd.ErrOrStderr(), includeRefusedNotice)
		}
	}
	var rejected *service.Error
	if errors.As(err, &rejected) && rejected.Body.Code == baseNotFound {
		err = &localRefusal{refusal: rejected, text: baseNotFoundHint(cmd.Context(), prepared.repoRoot, request.BaseCommit)}
	}
	if errors.As(err, &rejected) && rejected.Body.Code == repositoryTooLarge {
		breakdown := measureRepository(cmd, opts.verbose, prepared.repoRoot, request.BaseCommit, nil)
		outcome := staticFailure(cmd, &localRefusal{refusal: rejected, text: strings.TrimRight(report.SizeAdvice(nil, breakdown), "\n")})
		outcome.sizeBreakdown = breakdown
		return outcome
	}
	if err != nil {
		var pending *service.Pending
		if errors.As(err, &pending) {
			fmt.Fprintln(cmd.ErrOrStderr(), pending.RemedyText())
			return staticOutcome{pending: pending, exit: service.ExitPending, status: "pending"}
		}
		if errors.Is(err, context.Canceled) {
			return staticOutcome{exit: service.ExitInterrupted, status: "failed"}
		}
		if skipOutOfChecks && errors.As(err, &rejected) && rejected.Body.Code == insufficientCreditsCode {
			return noChecksLeftOutcome(request.RepoURL, rejected, refusedPlan(cmd.Context(), client))
		}
		return staticFailure(cmd, err)
	}
	var addedTo *report.AddedWorkspace
	switch {
	case response.RepositoryAdded && opts.enable != nil:
		// 'enable' passes the workspace it settled on as --workspace would,
		// so the choice is the one it made, not the flag's.
		addedTo = addedWorkspace(cmd.Context(), client, request.RepoURL, prepared.choice)
		addedTo.Source = opts.enable.source
		for _, line := range enableAddedLines(request.RepoURL, addedTo, opts.enable.workspaces) {
			fmt.Fprintln(cmd.ErrOrStderr(), line)
		}
	case response.RepositoryAdded:
		addedTo = noticeAdded(cmd, client, request.RepoURL, prepared.choice)
	}
	if response.ReusedFrom != nil {
		fmt.Fprintln(cmd.ErrOrStderr(), reusedLine(*response.ReusedFrom, time.Now()))
	}
	// Before the add, this workspace's listing said nothing of the
	// repository, and no other workspace of the account may have it. Now it
	// does, so ask again which workspace checks its pull requests, and say
	// when this check turned them on.
	turnedOn := noticePullRequestsAfterCheck(cmd, client, prepared, response, addedTo)
	if !response.KnownStatus() {
		fmt.Fprintf(cmd.ErrOrStderr(), "slopcop: the service answered status %q, which this version of slopcop does not know, so the check fails. Update slopcop.\n", response.Status)
	} else {
		rememberCheck(*prepared, response)
	}
	exit := response.ExitCode()
	var breakdown *reposize.Breakdown
	if size := response.RepositorySize; size != nil && size.NearLimit {
		breakdown = measureRepository(cmd, opts.verbose, prepared.repoRoot, request.BaseCommit, &reposize.Usage{
			Files: size.Files, MaxFiles: size.MaxFiles, Bytes: size.Bytes, MaxBytes: size.MaxBytes,
		})
	}
	// The service's status follows failOn, so with --fail-on never, or new
	// findings below the threshold, it answers clean or incomplete. The
	// report's status names the result instead; the exit keeps the threshold.
	if response.KnownStatus() && hasNewFindings(response) {
		response.Status = service.StatusFindings
	}
	return staticOutcome{response: &response, exit: exit, status: response.Status, sizeBreakdown: breakdown, addedTo: addedTo, pullRequestsTurnedOn: turnedOn}
}

// noChecksLeftOutcome is the static half of a check the service refused
// because the workspace has no checks or credits left. The half is skipped,
// not failed: the local review costs the service nothing, so it still decides
// the check, and a person adds checks when they choose to. Every other
// refusal, a billing one included, stays a failure.
func noChecksLeftOutcome(repoURL string, refusal *service.Error, changes *service.Changes) staticOutcome {
	topUp := strings.TrimSpace(refusal.Body.TopUpURL)
	if topUp == "" && changes != nil {
		topUp = strings.TrimSpace(changes.PlanURL)
	}
	remedy := "A workspace owner can add checks or upgrade the plan in SlopCop; for help, write to " + supportContact + "."
	if topUp != "" {
		remedy = "Add checks or upgrade at " + topUp
	}
	if changes != nil {
		remedy = changesRemedy(changes, topUp)
	}
	return staticOutcome{status: "skipped", skipped: &report.Skipped{
		Code: report.NoChecksLeftCode, State: "out-of-checks", Repository: repoURL,
		Message: noChecksLeftMessage(modeStatic, "", false, changes), Remedy: remedy, TopUpURL: topUp,
		Changes: changes,
	}}
}

// refusedPlanTimeout bounds the lookup of the plan behind a refusal, which
// only words the skip.
const refusedPlanTimeout = 10 * time.Second

// refusedPlan is the plan of the workspace whose check was refused for
// having nothing left, when the service prices by change and the workspace
// is the login's own: whoami reports no other's. Nil otherwise, or when the
// lookup fails, and the skip then reads as it always did.
func refusedPlan(ctx context.Context, client *service.Client) *service.Changes {
	if client == nil || client.Token == "" {
		return nil
	}
	whoami, err := client.BestEffort(refusedPlanTimeout).Whoami(ctx)
	if err != nil || whoami.Changes == nil {
		return nil
	}
	if client.Workspace != "" && !strings.EqualFold(client.Workspace, whoami.Workspace.ID) {
		return nil
	}
	return whoami.Changes
}

// changesRemedy says what a person can do about a plan with nothing left:
// pick a plan when it is paused, otherwise wait for the next period, add
// change credits or change the plan.
func changesRemedy(changes *service.Changes, url string) string {
	where := "in SlopCop"
	if url != "" {
		where = "at " + url
	}
	if changes.Paused() {
		return "A workspace owner picks a plan " + where + "; for help, write to " + supportContact + "."
	}
	text := "A workspace owner can change the plan, or add change credits or raise the spend cap, whichever the Credits page shows is short, " + where
	if changes.Plan == "free" {
		// Free has no change credits: a paid plan, or the next period.
		text = "A workspace owner can move to a paid plan " + where
	}
	if end := changes.PeriodEnd(); end != "" {
		text += ", or the next period's changes arrive on " + end
	}
	return text + "."
}

// noChecksLeftMessage says the static half was skipped for a workspace out
// of checks, and what of the local review, whose verdict is reviewed, checked
// the change all the same. changes, when the service prices by change, words
// why: the plan has no changes left this period, or is paused.
func noChecksLeftMessage(mode string, reviewed review.Status, partial bool, changes *service.Changes) string {
	message := "Your SlopCop workspace has no checks left, so the static check was skipped."
	switch {
	case changes.Paused():
		message = "Your SlopCop workspace's plan is paused, so the static check was skipped."
	case changes != nil:
		message = "Your SlopCop workspace has no changes left on its plan this period, so the static check of this change was skipped."
	}
	switch {
	case mode == modeStatic:
		return message + " No local review runs in static mode, so nothing checked this change."
	case !partial && (reviewed == review.StatusClean || reviewed == review.StatusFindings):
		return message + " The local review still ran, and its result is this check's result."
	case reviewed == review.StatusEmpty:
		return message + " The local review had nothing of its own to read, so nothing checked this change and it is not approved."
	case reviewed == review.StatusClean || reviewed == review.StatusFindings:
		return message + " The local review read only part of the change (not the changes merged in from upstream), so it is not approved."
	}
	return message + " The local review did not complete, so this check does not pass."
}

// outOfChecks says the static half was skipped because the workspace has no
// checks left.
func outOfChecks(static staticOutcome) bool {
	return static.skipped != nil && static.skipped.Code == report.NoChecksLeftCode
}

// measureTimeout bounds the local measure of a large repository, which only
// adds advice to a result the service already gave.
const measureTimeout = 30 * time.Second

// measureRepository finds the largest paths of base's tree for a repository
// the service said is near or over its checkout size limit. The service
// names no paths, so this is the only place they come from. It is advice, so
// a failure leaves it out, saying why only under --verbose.
func measureRepository(cmd *cobra.Command, verbose bool, root, base string, usage *reposize.Usage) *reposize.Breakdown {
	ctx, cancel := context.WithTimeout(cmd.Context(), measureTimeout)
	defer cancel()
	breakdown, err := reposize.Compute(ctx, root, base, usage)
	if err != nil {
		if verbose {
			fmt.Fprintf(cmd.ErrOrStderr(), "slopcop: could not measure the repository's largest paths: %v\n", err)
		}
		return nil
	}
	return breakdown
}

// findLargeFiles names the checked tree's source files near or over the 1 MiB
// per-file limit. It is nil when there are none or they could not be found.
func findLargeFiles(cmd *cobra.Command, verbose bool, prepared preparedCheck) *largefiles.Report {
	tree := prepared.checkedTree
	if tree == "" {
		tree = prepared.snapshot.Tree
	}
	if tree == "" || prepared.repoRoot == "" {
		return nil
	}
	ctx, cancel := context.WithTimeout(cmd.Context(), measureTimeout)
	defer cancel()
	found, err := largefiles.Find(ctx, prepared.repoRoot, prepared.request.BaseCommit, tree)
	if err != nil {
		if verbose {
			fmt.Fprintf(cmd.ErrOrStderr(), "slopcop: could not look for files near the 1 MiB limit: %v\n", err)
		}
		return nil
	}
	return found
}

// hasNewFindings says the change introduced or touched a finding, listed or
// omitted past the service's bound.
func hasNewFindings(response service.Response) bool {
	if response.Summary.NewFindings > 0 || response.Summary.OmittedFindings > 0 {
		return true
	}
	for _, finding := range response.Findings {
		if finding.New {
			return true
		}
	}
	return false
}

// checkFailure prints a service failure's code, message, and remedy on
// stderr, writes the failure report for machine formats on stdout, and exits
// 4 when only a person can clear it, otherwise 2, the exit of a check that
// did not complete. Any other error is returned as is.
func checkFailure(cmd *cobra.Command, err error, format, sarifFile string, options report.Options) error {
	var serviceError *service.Error
	if errors.As(err, &serviceError) {
		text := remedyText(serviceError)
		var withHint hinted
		if errors.As(err, &withHint) {
			if hint := withHint.hint(); hint != "" {
				text += "\n" + hint
			}
		}
		if code := serviceError.Body.Code; code != "" {
			text = "slopcop: " + code + ": " + text
		}
		fmt.Fprintln(cmd.ErrOrStderr(), text)
		render := func(w io.Writer, format string) error {
			return report.WriteFailure(w, serviceError, format, options)
		}
		if err := render(cmd.OutOrStdout(), format); err != nil {
			return err
		}
		if err := writeSARIFFile(sarifFile, render); err != nil {
			return err
		}
		if serviceError.NeedsPerson() {
			return silentExit{service.ExitNeedsPerson}
		}
		return silentExit{service.ExitIncomplete}
	}
	return err
}

// writeSARIFFile writes the report again, as SARIF, to path, for --sarif-file:
// a CI job reads one format on stdout and uploads SARIF to code scanning from
// the same check, without sending it twice. An empty path writes nothing.
func writeSARIFFile(path string, render func(io.Writer, string) error) error {
	if path == "" {
		return nil
	}
	var out bytes.Buffer
	if err := render(&out, report.FormatSARIF); err != nil {
		return err
	}
	if err := os.WriteFile(path, out.Bytes(), 0o644); err != nil {
		return fmt.Errorf("write --sarif-file: %w", err)
	}
	return nil
}

// checkRepository is lookupRepositoryStatus, a variable so tests can stand in
// for the service when a check only needs to be told the repository is active.
var checkRepository = lookupRepositoryStatus

// repositoryDisplayName is the repository's owner/name, or its URL when the
// service did not name it.
func repositoryDisplayName(repository statusRepository) string {
	if repository.FullName != "" {
		return repository.FullName
	}
	return repository.URL
}

// inactiveReason says why a repository in state is not checked.
func inactiveReason(state string) string {
	switch state {
	case statusNotAdded:
		return "has not been added to your SlopCop workspace"
	case statusDisabled:
		return "was disabled in your SlopCop workspace"
	case statusOverLimit:
		return "is over your SlopCop workspace's active-repository limit"
	case statusUnsupported:
		return "is on a host SlopCop does not check"
	}
	return "is not active in your SlopCop workspace"
}

// repositoryDisabled is the local refusal of a check of a repository the
// workspace has disabled, by a person or past its active limit. Turning it
// back on is the workspace's decision, so the remedy names no command an
// agent could run.
func repositoryDisabled(repository statusRepository) *service.Error {
	return &service.Error{Body: service.ErrorBody{
		Code:      repositoryDisabledCode,
		Message:   fmt.Sprintf("%s was disabled in your SlopCop workspace, so the check did not run.", repositoryDisplayName(repository)),
		Remedy:    service.RepositoryDisabledRemedy,
		Retryable: false,
	}}
}

// hinted is a service refusal the CLI adds a line of its own to, after the
// service's remedy.
type hinted interface {
	hint() string
}

// localRefusal is a service refusal with what the local clone says about it:
// for base_not_found, why the service lacks the base; for
// repository_too_large, the base tree's largest paths and how to leave them
// out of checks.
type localRefusal struct {
	refusal *service.Error
	text    string
}

func (r *localRefusal) Error() string { return r.refusal.Error() }

func (r *localRefusal) Unwrap() error { return r.refusal }

func (r *localRefusal) hint() string { return r.text }

// baseNotFoundHint explains a base the service does not have when the clone
// can tell why: origin's default branch moved, as after a rename from main to
// master, and the clone still points origin/HEAD, and so the default base, at
// the old one; the base is not on origin's default branch at all; or origin
// has no branch yet, before the first push of a new repository. It asks
// origin, so it runs only after the service refused, and says nothing when
// origin cannot be asked in time.
func baseNotFoundHint(ctx context.Context, root, base string) string {
	ctx, cancel := context.WithTimeout(ctx, 10*time.Second)
	defer cancel()
	// Asked first: an origin with no branch may still name an unborn
	// default branch.
	if originHasNoBranches(ctx, root) {
		return firstPushHint(root, base)
	}
	branch, ok := gitx.RemoteDefaultBranch(ctx, root)
	if !ok {
		return ""
	}
	return describeBase(root, base, branch)
}

// firstPushHint is baseNotFoundHint for an origin with no branch, as before
// the first push of a new repository. Pushing the base, the service's own
// remedy, is what the push gate blocks until a check approves the tree, and
// no static check can run until origin has a commit. So it gives the way
// that works with the gate: while origin has no branch, a passing review
// approves the tree on its own.
func firstPushHint(root, base string) string {
	exact := "<the commit the change starts from>"
	if head, err := gitx.HeadCommit(root); err == nil && head != base {
		exact = shortSHA(base)
	} else if _, err := gitx.ResolveCommit(root, "HEAD~1"); err != nil {
		// No check can diff a repository's only commit against anything,
		// so none can approve it. The gate guards agents, not a person at
		// a terminal.
		return "origin has no branches yet, so the service cannot read any commit of this repository, and this repository's only commit has nothing before it to check against, so no check can approve it for the push gate. " +
			"Ask the user to push this first commit themselves from a terminal; check later changes against it with `slopcop check --base-exact <that commit>`."
	}
	return fmt.Sprintf(
		"origin has no branches yet, so the service cannot read any commit of this repository, and the push gate blocks pushing the base until a check approves the tree. "+
			"Until the first push, a passing review approves the tree on its own: run `slopcop check --mode ai --base-exact %s`, push once it approves, "+
			"then run `slopcop check --mode static --base-exact %s` to run the static check on the same change.",
		exact, exact,
	)
}

// describeBase is baseNotFoundHint once origin has named its default branch.
func describeBase(root, base, branch string) string {
	want := "origin/" + branch
	if local := gitx.OriginHead(root); local != want {
		return fmt.Sprintf(
			"origin's default branch is %s, but this clone's origin/HEAD is %s. Run `git fetch --prune origin` and `git remote set-head origin --auto`, then rebase onto %s or pass `--base %s`.",
			branch, valueOr(local, "unset"), want, want,
		)
	}
	if !gitx.IsAncestor(root, base, want) {
		return fmt.Sprintf(
			"The base %s is not on %s, origin's default branch, as of the last fetch. Run `git fetch origin`, then rebase onto %s or pass `--base %s` if the change targets it.",
			shortSHA(base), want, want, want,
		)
	}
	return ""
}

// repositoryName is owner/name of a canonical repository URL, for a
// question about it.
func repositoryName(repoURL string) string {
	parsed, err := url.Parse(repoURL)
	if err != nil || parsed.Path == "" {
		return repoURL
	}
	return strings.TrimSuffix(strings.Trim(parsed.Path, "/"), ".git")
}

// sendCheck sends a check and waits for its result. A service from before
// attribution rejects the unknown field as invalid_change; the check itself
// must still run, so it is sent again without it, the request keeps it
// dropped for anything sent after, and verbose, when set, hears why.
func sendCheck(ctx context.Context, client *service.Client, request *service.Request, verbose io.Writer) (service.Response, error) {
	response, err := client.Check(ctx, *request)
	var rejected *service.Error
	if request.HasChangeLink() && errors.As(err, &rejected) && refusedField(rejected) {
		// A service from before the change link refuses the unknown fields,
		// so the check is sent again without them. They go first, as the
		// newest fields; the older fields' fallbacks below see the next
		// answer.
		if verbose != nil {
			fmt.Fprintln(verbose, "slopcop: the service refused the request; sending the check again without the change it belongs to")
		}
		request.DropChangeLink()
		response, err = client.Check(ctx, *request)
		rejected = nil
	}
	if request.Workflow != nil && errors.As(err, &rejected) && refusedField(rejected) {
		// A service from before workflow refuses the unknown field, so the
		// check is sent again without it. It goes before the older fields;
		// their fallbacks below see the next answer.
		if verbose != nil {
			fmt.Fprintln(verbose, "slopcop: the service refused the request; sending the check again without the workflow's pull request")
		}
		request.Workflow = nil
		response, err = client.Check(ctx, *request)
		rejected = nil
	}
	if request.LocalReview != nil && errors.As(err, &rejected) && refusedField(rejected) {
		// A service from before localReview refuses the unknown field, so
		// the check is sent again without it. It goes before the older
		// fields: a service that knows include or attribution keeps them. A
		// request refused for another reason is refused again, and the
		// older fields' fallbacks below then see that answer.
		if verbose != nil {
			fmt.Fprintln(verbose, "slopcop: the service refused the request; sending the check again without the local review summary")
		}
		request.LocalReview = nil
		response, err = client.Check(ctx, *request)
		rejected = nil
	}
	if request.Include != nil && errors.As(err, &rejected) && refusedField(rejected) {
		// A service from before include refuses the unknown field. The
		// caller sends the check again without it.
		return response, errIncludeRefused{err}
	}
	if request.Attribution != nil && errors.As(err, &rejected) && rejected.Body.Code == invalidChange {
		if verbose != nil {
			fmt.Fprintln(verbose, "slopcop: the service refused the attribution; sending the check without it")
		}
		request.Attribution = nil
		response, err = client.Check(ctx, *request)
	}
	return response, err
}

// errIncludeRefused is a check request carrying include that the service
// refused as it refuses a field it does not know.
type errIncludeRefused struct{ refusal error }

func (e errIncludeRefused) Error() string { return e.refusal.Error() }

func (e errIncludeRefused) Unwrap() error { return e.refusal }

// refusedField says the service refused the request as one it cannot read:
// a service that does not know a field refuses it as invalid_change, and
// one that reads the field but refuses its value as invalid_request.
func refusedField(err *service.Error) bool {
	return err.Body.Code == invalidChange || err.Body.Code == invalidRequest
}

// includeRefusedNotice says that the service cannot check the excluded files
// --include brings back, so the hosted check ran without them.
const includeRefusedNotice = "slopcop: this SlopCop service cannot check excluded files that --include brings back yet, so the hosted check ran without them; only the local review reads them."

// preparedCheck is a check request ready to send, and the client to send it.
// The caller adds the attribution.
type preparedCheck struct {
	// pullRequestsWarned says gateCheck already warned that the repository's
	// pull requests are checked in another workspace.
	pullRequestsWarned bool
	client             *service.Client
	snapshot           gitx.Snapshot
	// reviewTree is the same size-filtered scope as the uploaded patch, but
	// without selected ignored policy files. snapshot.Tree stays unfiltered.
	reviewTree         string
	reviewBaseTree     string
	reviewMergedIn     []string
	reviewUnattributed string
	reviewMergedClean  bool
	// reviewSizeOmitted says the size filter left a file of the review's
	// own diff unread when the review reads another tree or baseline than
	// the patch; otherwise the patch's omittedFiles say it.
	reviewSizeOmitted bool
	// reviewIncluded are the files .bifrostignore or [check] exclude keeps
	// out of checks that --include, [review] include or [review] non_code
	// brought into the review tree.
	reviewIncluded []string
	// nonCode are the changed files [review] non_code names among those
	// .bifrostignore or [check] exclude keeps out of the static check: the
	// non-code review scope. scopesKnown is false when the [review] table
	// could not be read, which only a check that reviews nothing lets pass,
	// so its report names no scope instead of a wrong one.
	nonCode     map[string]bool
	scopesKnown bool
	// reviewNonCode are the non-code files in the review tree, which the
	// reviewers are told to read as documentation.
	reviewNonCode []string
	// reviewScope scopes the delta of a review since a clean one, from base
	// to tree, as the check scoped the change: see reviewScopeDelta.
	reviewScope func(base, tree string) (omitted, nonCode []string, err error)
	// reviewLeftOut are the changed files the filters kept out of the review
	// tree, which the reviewers are told exist, so a reference to one is not
	// reported as missing.
	reviewLeftOut []gitx.OmittedFile
	// withoutInclude is the check as it was before the request carried
	// --include, for a service from before include; nil when the request
	// carries none.
	withoutInclude *includeFallback
	// checkedTree is the tree the uploaded patch makes of the base: the
	// files the service analyzed.
	checkedTree  string
	omittedFiles []report.OmittedFile
	// dependencies are the changed lockfiles .bifrostignore or [check]
	// exclude keeps out of checks that the patch carries all the same, for
	// the hosted dependency check alone (see gitx.IsDependencyLockfile).
	dependencies []string
	// dependencyOnly says the patch carries nothing but dependencies.
	dependencyOnly bool
	// unsentDependencies are the excluded changed lockfiles whose patch was
	// too large to send, so the dependency check does not read them.
	unsentDependencies []string
	// binaryFiles are the changed binary files that stayed in scope.
	binaryFiles []report.BinaryFile
	staticErr   error
	request     service.Request
	repoRoot    string
	// workspace is the workspace the check is asked to run in, by the name
	// or id it was given or mapped to; empty for the login's own.
	workspace string
	// choice is that workspace with where it came from.
	choice workspaceChoice
	// workspaceID is the id of the workspace the check runs in, once a
	// repository listing or the choice names it; "" until then.
	workspaceID string
	// repositoryID is the repository's id in that workspace's listing, once
	// gateCheck has read it; "" before, and for one the workspace has not
	// added.
	repositoryID string
	// fingerprint names the check without its attribution, in that
	// workspace, so the Stop hook can tell a check it already has the
	// result of.
	fingerprint string
	// files and bytes describe the patch, for --verbose.
	files, bytes int
	// base says how the base was chosen.
	base baseResolution
	// failOn is the threshold the check is sent with: --fail-on when given,
	// else the repository's, else finding.
	failOn string
	// repositoryFailOn is the checked tree's [check] fail_on, "" when it
	// sets none.
	repositoryFailOn string
	// pushLevel is the level at which a new finding blocks the push: the
	// user's gate.blockOn, raised by repositoryFailOn as repositoryPushLevel
	// says.
	pushLevel string
}

// prepareCheck does the local work a check needs before it can be sent: it
// finds the repository, its base and selection, builds the patch, and
// resolves the service and credential. An empty failOn takes the checked
// tree's [check] fail_on, else finding.
func prepareCheck(opts *checkOptions, cfg config.Config, serviceFlag, version, failOn string) (preparedCheck, error) {
	var prepared preparedCheck
	repoRoot, err := gitx.Toplevel(opts.root)
	if err != nil {
		return prepared, err
	}
	resolution, err := resolveBases(repoRoot, opts.base, opts.baseExact)
	if err != nil {
		return prepared, err
	}
	selection, err := resolveSelection(repoRoot, opts)
	if err != nil {
		return prepared, err
	}
	// A default base that yields an empty patch, such as the upstream of a
	// branch with nothing unpushed, gives way to the next default, so a check
	// right after a push still covers the branch's work.
	snapshot, err := gitx.CaptureWorkingTree(repoRoot, selection.Files, includedSecrets(opts.include))
	if err != nil {
		return prepared, err
	}
	var base string
	var change gitx.WorkingChange
	for _, candidate := range resolution.bases {
		base = candidate
		// Resolve the base from the complete change before filtering. An
		// artifact-only change must not fall back to an unrelated older base.
		var changed []byte
		changed, err = gitx.RunBytes(repoRoot, nil, "diff", "--no-ext-diff", "--no-textconv", "--name-only", "--no-renames", "-z", base, snapshot.PatchTree)
		if err != nil {
			return prepared, err
		}
		if len(changed) > 0 {
			break
		}
	}
	reviewBaseTree, reviewMergedIn, reviewUnattributed := localReviewBase(repoRoot, base, snapshot.Tree, opts)
	filterBase := base
	if reviewBaseTree != "" {
		filterBase = reviewBaseTree
	}
	patchTree, reviewTree := snapshot.PatchTree, snapshot.Tree
	exclude := excludeOutsideSelection(repoRoot, snapshot.PatchTree, selection.Files)
	// An excluded lockfile reaches the dependency check only when a file-name
	// pattern alone excludes it, as the service decides.
	pastName := func(paths []string) (map[string]bool, error) {
		return reposize.ExcludedPastName(context.Background(), repoRoot, snapshot.PatchTree, paths)
	}
	// The repository's [review] table is read from the tree the service
	// receives, as its exclusions are. Only a check that reviews needs it: a
	// static-only check, and the Stop hook (no mode), which says nothing of
	// an error, leave a [review] table they cannot read alone.
	// Those two still read it when they can, to name each excluded file's
	// scope in the report.
	reviews := opts.mode != "" && opts.mode != modeStatic
	reviewScopes, scopesErr := reposize.ReviewScopes(context.Background(), repoRoot, snapshot.PatchTree)
	if scopesErr != nil {
		if reviews {
			return prepared, scopesErr
		}
		reviewScopes = reposize.Review{}
	}
	// The non-code files the review reads are found here and named to its
	// filter as exact paths, since [review] non_code is gitignore lines and
	// the filter reads paths and globs.
	reviewInclude := reviewScopes.Include
	var nonCodeReviewed []string
	if reviews && len(reviewScopes.NonCode) > 0 {
		if nonCodeReviewed, err = nonCodeChanged(repoRoot, filterBase, snapshot.Tree, exclude, reviewScopes); err != nil {
			return prepared, err
		}
	}
	var omitted []report.OmittedFile
	var dependencies, unsentDependencies []string
	var dependencyOnly bool
	var reviewIncluded []string
	var reviewLeftOut []gitx.OmittedFile
	reviewMergedClean, reviewSizeOmitted := false, false
	// withInclude is the upload when --include asks the hosted check for
	// excluded files: until the request carries include, the patch below
	// leaves them out, as a service from before include needs.
	var withInclude includedUpload
	{
		filtered, err := gitx.FilterCheckTree(repoRoot, base, patchTree, exclude, pastName, opts.include...)
		if err != nil {
			return prepared, err
		}
		patchTree = filtered.Tree
		omitted = reportOmitted(filtered.OmittedFiles)
		dependencies, dependencyOnly, unsentDependencies = filtered.Dependencies, filtered.OnlyDependencies, filtered.UnsentDependencies
		if len(opts.include) > 0 {
			patterns, err := withIncludedPaths(repoRoot, base, snapshot.PatchTree, exclude, opts.include)
			if err != nil {
				return prepared, err
			}
			hosted, err := gitx.FilterCheckTree(repoRoot, base, snapshot.PatchTree, includeOverExclude(exclude, opts.include, nil), pastName, patterns...)
			if err != nil {
				return prepared, err
			}
			change, err := gitx.TreePatch(repoRoot, base, hosted.Tree)
			if err != nil {
				return prepared, err
			}
			withInclude = includedUpload{tree: hosted.Tree, omitted: reportOmitted(hosted.OmittedFiles), dependencies: hosted.Dependencies, dependencyOnly: hosted.OnlyDependencies, unsentDependencies: hosted.UnsentDependencies, change: change}
		}
		// The review reads the patch's own tree unless it reads another tree
		// or baseline, or --include or [review] brings excluded files back
		// into it.
		// A patch that keeps a lockfile for the dependency check past the
		// exclusions or the size filter is not the review's: the reviewers
		// read neither.
		if snapshot.Tree == snapshot.PatchTree && reviewBaseTree == "" && len(opts.include) == 0 && len(reviewInclude) == 0 && len(nonCodeReviewed) == 0 && len(filtered.Dependencies) == 0 && len(filtered.LargeLockfiles) == 0 {
			reviewTree = patchTree
			reviewLeftOut = filtered.OmittedFiles
		} else {
			// The review reads what the hosted check would with include:
			// the files the patterns match as gitignore lines, and, as
			// before, the ones they match as paths or globs.
			brought := map[string]bool{}
			patterns, err := withIncludedPaths(repoRoot, filterBase, snapshot.Tree, exclude, opts.include)
			if err != nil {
				return prepared, err
			}
			filteredReview, err := gitx.FilterReviewTree(repoRoot, filterBase, snapshot.Tree, includeOverExclude(exclude, opts.include, brought), patterns, reviewInclude, nonCodeReviewed...)
			if err != nil {
				return prepared, err
			}
			reviewTree = filteredReview.Tree
			reviewLeftOut = filteredReview.OmittedFiles
			reviewIncluded = filteredReview.Reincluded
			for name := range brought {
				if !slices.Contains(reviewIncluded, name) {
					reviewIncluded = append(reviewIncluded, name)
				}
			}
			sort.Strings(reviewIncluded)
			// The size filter may still keep a non-code file out.
			nonCodeReviewed = slices.DeleteFunc(nonCodeReviewed, func(name string) bool { return !slices.Contains(reviewIncluded, name) })
			for _, file := range filteredReview.OmittedFiles {
				if file.Reason != gitx.OmittedExcluded {
					reviewSizeOmitted = true
					break
				}
			}
			if len(reviewMergedIn) > 0 && reviewBaseTree != "" && reviewBaseTree == reviewTree {
				sizeOmitted := false
				for _, file := range filteredReview.OmittedFiles {
					if file.Reason != gitx.OmittedExcluded {
						sizeOmitted = true
						break
					}
				}
				reviewMergedClean = !sizeOmitted
			}
		}
	}
	change, err = gitx.TreePatch(repoRoot, base, patchTree)
	if err != nil {
		return prepared, err
	}
	var inspected []gitx.BinaryFile
	if opts.mode == modeAI || opts.ai {
		inspected, err = gitx.InspectBinaryFiles(repoRoot, filterBase, reviewTree)
		if err != nil {
			return prepared, err
		}
	} else {
		// The upload with include holds every binary the one without it
		// does, and the excluded ones the patterns bring back.
		uploadTree := patchTree
		if withInclude.tree != "" {
			uploadTree = withInclude.tree
		}
		inspected, err = gitx.InspectBinaryFiles(repoRoot, base, uploadTree)
		if err != nil {
			return prepared, err
		}
		// The review can read another tree than the patch: from another
		// baseline, or with excluded files --include brought back.
		if opts.mode != modeStatic && (reviewBaseTree != "" || reviewTree != patchTree) {
			localBinaries, err := gitx.InspectBinaryFiles(repoRoot, filterBase, reviewTree)
			if err != nil {
				return prepared, err
			}
			seen := make(map[string]bool, len(inspected))
			for _, f := range inspected {
				seen[f.Path] = true
			}
			for _, f := range localBinaries {
				if !seen[f.Path] {
					seen[f.Path] = true
					inspected = append(inspected, f)
				}
			}
		}
	}
	var binaryFiles []report.BinaryFile
	for _, file := range inspected {
		binaryFiles = append(binaryFiles, report.BinaryFile{Path: file.Path, Bytes: file.Bytes, Format: file.Format, Verified: file.Format != "", Deleted: file.Deleted})
	}
	// The service reads [check] from the base with the change applied, which
	// is the tree the patch makes.
	repositoryFailOn, err := reposize.RepositoryFailOn(context.Background(), repoRoot, patchTree)
	if err != nil {
		return prepared, err
	}
	if failOn == "" {
		failOn = cmp.Or(repositoryFailOn, failOnFinding)
	}
	// Every excluded file a report can list gets its scope: the patch's, and
	// the ones left out of the upload --include makes.
	var nonCode map[string]bool
	if scopesErr == nil && len(reviewScopes.NonCode) > 0 {
		var excludedPaths []string
		for _, file := range slices.Concat(omitted, withInclude.omitted) {
			if file.Reason == gitx.OmittedExcluded && !slices.Contains(excludedPaths, file.Path) {
				excludedPaths = append(excludedPaths, file.Path)
			}
		}
		if len(excludedPaths) > 0 {
			if nonCode, err = reposize.MatchPatterns(context.Background(), excludedPaths, reviewScopes.NonCode); err != nil {
				return prepared, err
			}
		}
	}
	// runCheck refuses an invalid gate.blockOn before it gets here; the Stop
	// hook, which cannot say so, takes the default.
	pushLevel, err := pushBlockLevel(cfg)
	if err != nil {
		pushLevel = "error"
	}
	pushLevel = repositoryPushLevel(cfg, pushLevel, repositoryFailOn)
	prepared = preparedCheck{repoRoot: repoRoot, snapshot: snapshot, reviewTree: reviewTree, reviewBaseTree: reviewBaseTree, reviewMergedIn: reviewMergedIn, reviewUnattributed: reviewUnattributed, reviewMergedClean: reviewMergedClean, reviewSizeOmitted: reviewSizeOmitted, reviewIncluded: reviewIncluded, nonCode: nonCode, scopesKnown: scopesErr == nil, reviewNonCode: nonCodeReviewed, reviewScope: reviewScopeDelta(repoRoot, exclude, opts.include, reviewScopes), reviewLeftOut: reviewLeftOut, checkedTree: patchTree,
		omittedFiles: omitted, dependencies: dependencies, dependencyOnly: dependencyOnly, unsentDependencies: unsentDependencies, binaryFiles: binaryFiles, files: change.Files, bytes: len(change.Patch), base: resolution,
		failOn: failOn, repositoryFailOn: repositoryFailOn, pushLevel: pushLevel,
		request: service.Request{BaseCommit: base, Change: base64.StdEncoding.EncodeToString(change.Patch), FailOn: failOn}}
	if opts.mode == modeAI || opts.ai {
		return prepared, nil
	}
	origin, err := gitx.OriginURL(repoRoot)
	if err != nil {
		if opts.mode == "" {
			return prepared, err
		}
		prepared.staticErr = err
		return prepared, nil
	}
	repoURL, err := gitx.CanonicalRepoURL(origin)
	if err != nil {
		if opts.mode == "" {
			return prepared, err
		}
		prepared.staticErr = err
		return prepared, nil
	}
	target := resolveServiceURL(cfg, serviceFlag)
	token := resolveToken(cfg, target)
	client, err := service.New(target, token, "slopcop/"+version, opts.timeout)
	if err != nil {
		if opts.mode == "" {
			return prepared, err
		}
		prepared.staticErr = err
		return prepared, nil
	}
	request := service.Request{
		RepoURL:    repoURL,
		BaseCommit: base,
		Change:     base64.StdEncoding.EncodeToString(change.Patch),
		FailOn:     failOn,
		Certainty:  opts.certainty,
	}
	if !selection.IsEmpty() {
		request.Selection = &selection
	}
	if len(opts.include) > 0 {
		// The request carries the patterns and the patch the files they
		// bring back; the patch without them is kept for a service from
		// before include.
		prepared.withoutInclude = &includeFallback{change: request.Change, checkedTree: prepared.checkedTree, omitted: prepared.omittedFiles, dependencies: prepared.dependencies, dependencyOnly: prepared.dependencyOnly, unsentDependencies: prepared.unsentDependencies, files: prepared.files, bytes: prepared.bytes}
		request.Include = slices.Clone(opts.include)
		request.Change = base64.StdEncoding.EncodeToString(withInclude.change.Patch)
		prepared.checkedTree = withInclude.tree
		prepared.omittedFiles = withInclude.omitted
		prepared.dependencies = withInclude.dependencies
		prepared.dependencyOnly = withInclude.dependencyOnly
		prepared.unsentDependencies = withInclude.unsentDependencies
		prepared.files, prepared.bytes = withInclude.change.Files, len(withInclude.change.Patch)
	}
	choice := chooseWorkspace(opts.workspace, cfg, target, repoURL)
	workspace := choice.Value
	prepared.client = client
	prepared.request = request
	prepared.workspace = workspace
	prepared.choice = choice
	prepared.fingerprint = fingerprintCheck(target, token, workspace, request)
	return prepared, nil
}

// includedUpload is the patch of a check whose request carries --include,
// with the excluded files the patterns bring back.
type includedUpload struct {
	tree               string
	omitted            []report.OmittedFile
	dependencies       []string
	dependencyOnly     bool
	unsentDependencies []string
	change             gitx.WorkingChange
}

// includeFallback is what a check sends, checks and omits without
// --include in its request.
type includeFallback struct {
	change             string
	checkedTree        string
	omitted            []report.OmittedFile
	dependencies       []string
	dependencyOnly     bool
	unsentDependencies []string
	files, bytes       int
}

// dropInclude makes the check the one it was without include in its
// request, for a service that refused the field. It reports whether the
// request carried include.
func (p *preparedCheck) dropInclude() bool {
	fallback := p.withoutInclude
	if fallback == nil {
		return false
	}
	p.withoutInclude = nil
	p.request.Include = nil
	p.request.Change = fallback.change
	p.checkedTree = fallback.checkedTree
	p.omittedFiles = fallback.omitted
	p.dependencies = fallback.dependencies
	p.dependencyOnly = fallback.dependencyOnly
	p.unsentDependencies = fallback.unsentDependencies
	p.files, p.bytes = fallback.files, fallback.bytes
	return true
}

// reviewLeftOutFiles is files, the changed files a filter kept out of the
// review tree, as the review names them.
func reviewLeftOutFiles(files []gitx.OmittedFile) []review.LeftOutFile {
	var leftOut []review.LeftOutFile
	for _, file := range files {
		leftOut = append(leftOut, review.LeftOutFile{Path: file.Path, Bytes: file.Bytes, Reason: file.Reason})
	}
	return leftOut
}

func reportOmitted(files []gitx.OmittedFile) []report.OmittedFile {
	var omitted []report.OmittedFile
	for _, file := range files {
		omitted = append(omitted, report.OmittedFile{Path: file.Path, Bytes: file.Bytes, Reason: file.Reason})
	}
	return omitted
}

// validateInclude refuses --include patterns the check request cannot
// carry: the service's own bounds, and lines a gitignore file would read as
// blank or a comment, or that would span lines.
func validateInclude(patterns []string) error {
	if len(patterns) > service.MaxIncludePatterns {
		return fmt.Errorf("--include was given %d times; a check takes at most %d patterns", len(patterns), service.MaxIncludePatterns)
	}
	for _, pattern := range patterns {
		switch {
		case strings.TrimSpace(pattern) == "":
			return fmt.Errorf("--include must not be blank")
		case strings.HasPrefix(pattern, "#"):
			return fmt.Errorf("--include %q starts with #, which a gitignore line reads as a comment; write \\# for a path that starts with #", pattern)
		case len(pattern) > service.MaxIncludePatternBytes:
			return fmt.Errorf("an --include pattern is %d bytes; a pattern may be at most %d", len(pattern), service.MaxIncludePatternBytes)
		case strings.ContainsFunc(pattern, unicode.IsControl):
			return fmt.Errorf("--include %q contains a control character", pattern)
		}
	}
	return nil
}

// includedSecrets keeps the uncommitted files that look like they hold
// credentials which --include names, read as gitignore lines as it is
// everywhere else.
func includedSecrets(include []string) gitx.SecretKeeper {
	if len(include) == 0 {
		return nil
	}
	return func(paths []string) (map[string]bool, error) {
		return reposize.MatchPatterns(context.Background(), paths, include)
	}
}

// withheldSecretsNotice says which uncommitted files the check left out
// because they look like they hold credentials, and how to send one anyway.
func withheldSecretsNotice(withheld []string) string {
	if len(withheld) == 0 {
		return ""
	}
	return fmt.Sprintf("slopcop: left %d uncommitted file(s) that look like they hold credentials out of the upload and the copy of the change that reviewers read: %s. Add them to .gitignore, or pass --include <path> to check one anyway.", len(withheld), fileNames(withheld))
}

// fileNames names files for a message: the first five, then how many more.
func fileNames(names []string) string {
	const shown = 5
	if len(names) > shown {
		return allFileNames(names[:shown]) + fmt.Sprintf(" and %d more", len(names)-shown)
	}
	return allFileNames(names)
}

// allFileNames names every one of files for a message, where each one is a
// file to act on.
func allFileNames(names []string) string {
	printable := make([]string, len(names))
	for i, name := range names {
		printable[i] = report.Printable(name)
	}
	return strings.Join(printable, ", ")
}

// untrackedApprovedNotice warns that an approved tree holds untracked
// files, those the snapshot found untracked when it captured the tree. The
// approval names exactly the tree it saw, so the push gate accepts only a
// commit that includes them (#384).
func untrackedApprovedNotice(root string, untracked []string) string {
	if len(untracked) == 0 {
		return ""
	}
	return fmt.Sprintf("slopcop: the approved tree holds %d untracked file(s): %s. The push gate accepts only a commit that includes them; to leave them out, remove them or add them to %s, then check again.", len(untracked), allFileNames(untracked), excludeFile(root))
}

// includeOverExclude wraps exclude so that it keeps no changed path that
// include matches read as gitignore lines, the syntax of [check] exclude,
// from the repository root: those are the files a request carrying include
// has the service check. It adds each such path to brought, when set.
func includeOverExclude(exclude gitx.Excluder, include []string, brought map[string]bool) gitx.Excluder {
	if len(include) == 0 {
		return exclude
	}
	return func(paths []string) (map[string]bool, error) {
		excluded, err := exclude(paths)
		if err != nil || len(excluded) == 0 {
			return excluded, err
		}
		var candidates []string
		for name, ok := range excluded {
			if ok {
				candidates = append(candidates, name)
			}
		}
		sort.Strings(candidates)
		matched, err := reposize.MatchPatterns(context.Background(), candidates, include)
		if err != nil {
			return nil, err
		}
		for name, ok := range matched {
			if ok {
				delete(excluded, name)
				if brought != nil {
					brought[name] = true
				}
			}
		}
		return excluded, nil
	}
}

// withIncludedPaths is include with, as exact paths, the changed files
// between base and tree that exclude keeps out of checks and include
// matches as gitignore lines. gitx matches include as paths and globs only,
// so naming these files lets them past the size filter too, as the hosted
// check, which reads include as gitignore lines, takes them.
func withIncludedPaths(repoRoot, base, tree string, exclude gitx.Excluder, include []string) ([]string, error) {
	changed, err := gitx.RunBytes(repoRoot, nil, "-c", "core.quotePath=false", "diff", "--no-ext-diff", "--no-textconv", "--ignore-submodules=none", "--name-only", "-z", "--no-renames", base, tree)
	if err != nil {
		return nil, err
	}
	var paths []string
	for _, name := range bytes.Split(changed, []byte{0}) {
		if len(name) != 0 {
			paths = append(paths, string(name))
		}
	}
	patterns := slices.Clone(include)
	if len(paths) == 0 {
		return patterns, nil
	}
	brought := map[string]bool{}
	if _, err := includeOverExclude(exclude, include, brought)(paths); err != nil {
		return nil, err
	}
	for _, name := range slices.Sorted(maps.Keys(brought)) {
		patterns = append(patterns, name)
	}
	return patterns, nil
}

// nonCodeChanged is the changed files between base and tree in the non-code
// review scope: the ones exclude keeps out of the static check that
// [review] non_code matches as gitignore lines from the repository root,
// sorted. A path in two scopes is an error: one [review] include names too
// would be read as documentation and as code at once.
// reviewScopeDelta scopes a review's delta from base to tree as the check
// scopes the change itself: it runs the same review filter, so omitted names
// the paths the filter leaves out (by .bifrostignore, [check] exclude or the
// size filter, less what --include and the [review] scopes bring back), and
// nonCode the ones [review] non_code has the reviewers read as
// documentation.
func reviewScopeDelta(repoRoot string, exclude gitx.Excluder, include []string, scopes reposize.Review) func(base, tree string) (omitted, nonCode []string, err error) {
	return func(base, tree string) ([]string, []string, error) {
		var nonCode []string
		var err error
		if len(scopes.NonCode) > 0 {
			if nonCode, err = nonCodeChanged(repoRoot, base, tree, exclude, scopes); err != nil {
				return nil, nil, err
			}
		}
		patterns, err := withIncludedPaths(repoRoot, base, tree, exclude, include)
		if err != nil {
			return nil, nil, err
		}
		filtered, err := gitx.FilterReviewTree(repoRoot, base, tree, includeOverExclude(exclude, include, nil), patterns, scopes.Include, nonCode...)
		if err != nil {
			return nil, nil, err
		}
		omitted := make([]string, 0, len(filtered.OmittedFiles))
		for _, file := range filtered.OmittedFiles {
			omitted = append(omitted, file.Path)
		}
		nonCode = slices.DeleteFunc(nonCode, func(name string) bool { return slices.Contains(omitted, name) })
		return omitted, nonCode, nil
	}
}

func nonCodeChanged(repoRoot, base, tree string, exclude gitx.Excluder, scopes reposize.Review) ([]string, error) {
	changed, err := gitx.RunBytes(repoRoot, nil, "-c", "core.quotePath=false", "diff", "--no-ext-diff", "--no-textconv", "--ignore-submodules=none", "--name-only", "-z", "--no-renames", base, tree)
	if err != nil {
		return nil, err
	}
	var paths []string
	for _, name := range bytes.Split(changed, []byte{0}) {
		if len(name) != 0 {
			paths = append(paths, string(name))
		}
	}
	if len(paths) == 0 {
		return nil, nil
	}
	excluded, err := exclude(paths)
	if err != nil {
		return nil, err
	}
	var candidates []string
	for name, ok := range excluded {
		if ok {
			candidates = append(candidates, name)
		}
	}
	sort.Strings(candidates)
	matched, err := reposize.MatchPatterns(context.Background(), candidates, scopes.NonCode)
	if err != nil {
		return nil, err
	}
	nonCode := slices.Sorted(maps.Keys(matched))
	if len(nonCode) == 0 || len(scopes.Include) == 0 {
		return nonCode, nil
	}
	asCode, err := gitx.IncludedPaths(repoRoot, base, tree, scopes.Include)
	if err != nil {
		return nil, err
	}
	for _, name := range nonCode {
		if asCode[name] {
			return nil, fmt.Errorf(".slopcop/config.toml: %s is in two review scopes: [review] non_code and [review] include both match it. A path is reviewed as documentation or as code, so narrow one of the two", report.Printable(name))
		}
	}
	return nonCode, nil
}

// excludeOutsideSelection is the gitx.Excluder for a check: the paths the
// .bifrostignore files and [check] exclude of patchTree, the tree the service
// receives, keep out of every check, except the selected policy files, which
// the service must receive.
func excludeOutsideSelection(repoRoot, patchTree string, selected []string) gitx.Excluder {
	return func(paths []string) (map[string]bool, error) {
		excluded, err := reposize.ExcludedPaths(context.Background(), repoRoot, patchTree, paths)
		if err != nil {
			return nil, err
		}
		for _, file := range selected {
			delete(excluded, file)
		}
		return excluded, nil
	}
}

func omittedFilesNotice(files []report.OmittedFile) string {
	var notices []string
	var excludedFiles, nonCodeFiles, unreadNonCodeFiles, reviewedFiles, largeFiles int
	var excludedBytes, nonCodeBytes, unreadNonCodeBytes, reviewedBytes, largeBytes int64
	for _, file := range files {
		switch {
		case file.Reason == gitx.OmittedExcluded && file.Scope == report.ScopeNonCode && file.Reviewed:
			nonCodeFiles++
			nonCodeBytes += file.Bytes
		case file.Reason == gitx.OmittedExcluded && file.Scope == report.ScopeNonCode:
			unreadNonCodeFiles++
			unreadNonCodeBytes += file.Bytes
		case file.Reason == gitx.OmittedExcluded && file.Reviewed:
			reviewedFiles++
			reviewedBytes += file.Bytes
		case file.Reason == gitx.OmittedExcluded:
			excludedFiles++
			excludedBytes += file.Bytes
		default:
			largeFiles++
			largeBytes += file.Bytes
		}
	}
	if excludedFiles > 0 {
		notices = append(notices, fmt.Sprintf("slopcop: left %d changed file(s) (%d bytes) that .bifrostignore or [check] exclude keeps out of checks out of the upload and local review.", excludedFiles, excludedBytes))
	}
	if nonCodeFiles > 0 {
		notices = append(notices, fmt.Sprintf("slopcop: left %d non-code file(s) (%d bytes) out of the upload: [review] non_code asks the local review to read them as documentation, and no hosted policy checks them.", nonCodeFiles, nonCodeBytes))
	}
	if unreadNonCodeFiles > 0 {
		notices = append(notices, fmt.Sprintf("slopcop: left %d non-code file(s) (%d bytes) out of the upload, and no local review reads them in this check: it runs no review, or they are too large for one to read. No hosted policy checks what [review] non_code names.", unreadNonCodeFiles, unreadNonCodeBytes))
	}
	if reviewedFiles > 0 {
		notices = append(notices, fmt.Sprintf("slopcop: left %d changed file(s) (%d bytes) that .bifrostignore or [check] exclude keeps out of checks out of the upload; --include or [review] include asks the local review to read them, but no hosted policy checks them.", reviewedFiles, reviewedBytes))
	}
	if largeFiles > 0 {
		notices = append(notices, fmt.Sprintf("slopcop: omitted %d large JSON/binary file(s) (%d bytes) from upload and local review; their contents were not analyzed. The report lists paths, sizes and reasons. Use --include <path-or-glob> to check selected files.", largeFiles, largeBytes))
	}
	return strings.Join(notices, "\n")
}

// omittedFor is the patch's omitted files for a check in mode. Each file
// .bifrostignore or [check] exclude keeps out of the static check carries
// its scope, when the [review] table could be read: non-code for one
// [review] non_code names, review-only for one [review] include or --include
// has the reviewers read as code, ignored for the rest. The ones brought
// into the review are marked Reviewed when the review runs.
func (p preparedCheck) omittedFor(mode string) []report.OmittedFile {
	if len(p.omittedFiles) == 0 {
		return p.omittedFiles
	}
	files := slices.Clone(p.omittedFiles)
	for i := range files {
		if files[i].Reason != gitx.OmittedExcluded {
			continue
		}
		broughtBack := slices.Contains(p.reviewIncluded, files[i].Path)
		files[i].Reviewed = mode != modeStatic && broughtBack
		switch {
		case !p.scopesKnown:
		case p.nonCode[files[i].Path]:
			files[i].Scope = report.ScopeNonCode
		case broughtBack:
			files[i].Scope = report.ScopeReviewOnly
		default:
			files[i].Scope = report.ScopeIgnored
		}
	}
	return files
}

// unreviewedIncludeNotice says that --include named excluded files a check
// in mode, which runs no review, leaves unread: the ones it matches only as
// paths or globs, which the hosted check, reading it as gitignore lines,
// leaves out.
func unreviewedIncludeNotice(w io.Writer, prepared preparedCheck, mode string) {
	if mode != modeStatic {
		return
	}
	unread := 0
	for _, file := range prepared.omittedFiles {
		if file.Reason == gitx.OmittedExcluded && slices.Contains(prepared.reviewIncluded, file.Path) {
			unread++
		}
	}
	if unread > 0 {
		fmt.Fprintf(w, "slopcop: --include named %d changed file(s) that .bifrostignore or [check] exclude keeps out of hosted checks and that the hosted check does not bring back; only the local review reads those, and this check runs no review.\n", unread)
	}
}

// onlyOmitted reports a check the size filter emptied. One the exclusions
// helped empty is still sent, so the service can say what its [check]
// leaves out, or that it cannot read it.
func (p preparedCheck) onlyOmitted() bool {
	if p.bytes != 0 || len(p.omittedFiles) == 0 {
		return false
	}
	for _, file := range p.omittedFiles {
		if file.Reason == gitx.OmittedExcluded {
			return false
		}
	}
	return true
}

// onlyExcluded reports a change whose every changed file .bifrostignore or
// [check] exclude keeps out of checks, so nothing in it is in scope for the
// reviewers or the hosted policies. Excluded lockfiles the patch carries for
// the dependency check alone count as excluded: see onlyDependencies.
func (p preparedCheck) onlyExcluded() bool {
	if p.dependencyOnly {
		return !slices.ContainsFunc(p.omittedFiles, func(file report.OmittedFile) bool { return file.Reason != gitx.OmittedExcluded })
	}
	if p.bytes != 0 || len(p.omittedFiles) == 0 {
		return false
	}
	for _, file := range p.omittedFiles {
		if file.Reason != gitx.OmittedExcluded {
			return false
		}
	}
	return true
}

// dependencyLockfilesNotice says which excluded lockfiles the upload carries
// for the dependency check, and which it could not.
func dependencyLockfilesNotice(sent, unsent []string) string {
	var notices []string
	if len(sent) > 0 {
		notices = append(notices, fmt.Sprintf("slopcop: sent %d changed lockfile(s) that .bifrostignore or [check] exclude keeps out of checks (%s) for the dependency check only; no other hosted policy reads them, and the local review only if [review] include or --include names them.", len(sent), allFileNames(sent)))
	}
	if len(unsent) > 0 {
		notices = append(notices, fmt.Sprintf("slopcop: the dependency check did not read %d changed lockfile(s) that .bifrostignore or [check] exclude keeps out of checks (%s): with the lockfiles sent, their changes are over %d bytes, too large to send.", len(unsent), allFileNames(unsent), gitx.MaxCheckLockfilePatchBytes))
	}
	return strings.Join(notices, "\n")
}

// nothingInScope says the check has nothing to send or review: every changed
// file of the patch is excluded, its base is on origin, and, in a mode with
// a review, the review's
// own diff is empty too, with no file the size filter left unread. The review can read from another baseline than the
// patch (see localReviewBase), and changes it would read keep the check from
// being skipped.
func (p preparedCheck) nothingInScope(mode string) (bool, error) {
	// An excluded lockfile still goes to the dependency check.
	if !p.onlyExcluded() || len(p.dependencies) > 0 {
		return false, nil
	}
	// The skip approves the whole tree, so its base must already be on
	// origin, the repository the service checks: a base that is unpushed, or
	// only on another remote such as a fork, as --base-exact can name, would
	// carry unchecked commits into the approval. Such a check is sent, and
	// the service judges the base.
	pushed, err := gitx.Run(p.repoRoot, "for-each-ref", "--count=1", "--format=%(refname)", "--contains", p.request.BaseCommit, "refs/remotes/origin/")
	if err != nil || pushed == "" {
		return false, err
	}
	if mode == modeStatic {
		return true, nil
	}
	// A file the size filter left out of the review is in scope but unread.
	if p.reviewSizeOmitted {
		return false, nil
	}
	baseTree := p.reviewBaseTree
	if baseTree == "" {
		tree, err := gitx.Run(p.repoRoot, "rev-parse", "--verify", "--quiet", p.request.BaseCommit+"^{tree}")
		if err != nil {
			return false, err
		}
		baseTree = strings.TrimSpace(tree)
	}
	return p.reviewTree == baseTree, nil
}

// allFilesExcludedCode is the skip of a change whose every changed file
// .bifrostignore or [check] exclude keeps out of checks.
const allFilesExcludedCode = "all_files_excluded"

// excludedOnlyCheck ends a check whose every changed file .bifrostignore or
// [check] exclude keeps out of checks. Nothing in it is in scope, so nothing
// is sent, no reviewer starts, and no check credit is spent. The report says
// skipped, never clean, so it cannot pass for a check that ran, and it exits
// 0. The tree is approved for push all the same, or excluding a path would
// block every push that touches only it. A change cannot use this to exclude
// itself: the exclusions are read from the checked tree, and its own
// .slopcop/config.toml and .bifrostignore files are never excluded, so a
// change to them is always checked.
func excludedOnlyCheck(cmd *cobra.Command, opts *checkOptions, prepared preparedCheck, mode, fallback, format string, reportOptions report.Options) error {
	paths, source, err := excludedOnlySource(cmd.Context(), prepared)
	if err != nil {
		return err
	}
	summary := excludedOnlySummary(len(paths), source)
	if notice := withheldSecretsNotice(prepared.snapshot.Withheld); notice != "" {
		fmt.Fprintln(cmd.ErrOrStderr(), notice)
	}
	fmt.Fprintln(cmd.ErrOrStderr(), "slopcop: "+summary+"; nothing to check.")
	if notice := dependencyLockfilesNotice(nil, prepared.unsentDependencies); notice != "" {
		fmt.Fprintln(cmd.ErrOrStderr(), notice)
	}
	unreviewedIncludeNotice(cmd.ErrOrStderr(), prepared, mode)
	if prepared.base.warning != "" {
		fmt.Fprintln(cmd.ErrOrStderr(), prepared.base.warning)
	}
	if opts.verbose {
		for _, note := range prepared.base.notes {
			fmt.Fprintln(cmd.ErrOrStderr(), note)
		}
	}
	// The first check of a checkout arms the push gate, as one that opens
	// the review store does.
	if err := review.EnsureDir(prepared.repoRoot); err != nil {
		return err
	}
	if err := review.MarkReviewed(prepared.repoRoot, prepared.snapshot.Tree); err != nil {
		return err
	}
	// A static-only check reads no non-code file, and its report says so.
	reportOptions.OmittedFiles = prepared.omittedFor(modeStatic)
	reportOptions.LargeFiles = findLargeFiles(cmd, opts.verbose, prepared)
	reportOptions.BinaryFiles = prepared.binaryFiles
	reportOptions.Source = treeSource(prepared.repoRoot, prepared.checkedTree)
	reportOptions.Status = "skipped"
	reportOptions.EmptyChange = true
	reportOptions.Approved = true
	reportOptions.ReviewSkipped = report.ReviewSkippedOnlyExcluded
	if mode == modeStatic {
		reportOptions.ReviewSkipped = reviewSkippedReason(fallback)
	}
	skipped := report.Skipped{
		Code: allFilesExcludedCode, State: "no-analyzable-change", Repository: prepared.request.RepoURL,
		Message: strings.ToUpper(summary[:1]) + summary[1:] + ", so nothing was sent or reviewed; the tree is approved for push, since nothing in it is in scope.",
		Exclusions: &service.Exclusions{
			Config: source, Scopes: []service.ExclusionScope{}, Warnings: []service.ExclusionWarning{},
			ExcludedFiles: len(paths), OnlyExcluded: true,
		},
	}
	render := func(w io.Writer, format string) error {
		return report.WriteSkipped(w, skipped, format, reportOptions)
	}
	if err := render(cmd.OutOrStdout(), format); err != nil {
		return err
	}
	if err := writeSARIFFile(opts.sarifFile, render); err != nil {
		return err
	}
	if format == report.FormatHuman && agenthooks.GateInstalled(prepared.repoRoot) {
		fmt.Fprintf(cmd.ErrOrStderr(), "slopcop: tree %s may be pushed: every changed file is excluded from checks.\n", shortSHA(prepared.snapshot.Tree))
	}
	// In every format, since an agent reads json and commits what it approved.
	if agenthooks.GateInstalled(prepared.repoRoot) {
		if notice := untrackedApprovedNotice(prepared.repoRoot, prepared.snapshot.Untracked); notice != "" {
			fmt.Fprintln(cmd.ErrOrStderr(), notice)
		}
	}
	return silentExit{service.ExitClean}
}

// exclusionSource names the files that excluded paths: .slopcop/config.toml
// for those in byConfig, .bifrostignore for the rest.
func exclusionSource(paths []string, byConfig map[string]bool) string {
	fromConfig, fromIgnore := false, false
	for _, path := range paths {
		if byConfig[path] {
			fromConfig = true
		} else {
			fromIgnore = true
		}
	}
	switch {
	case fromConfig && fromIgnore:
		return ".bifrostignore and .slopcop/config.toml"
	case fromConfig:
		return ".slopcop/config.toml"
	default:
		return ".bifrostignore"
	}
}

// excludedOnlySource is the changed paths of an excluded-only check and
// which of .bifrostignore and .slopcop/config.toml keeps them out.
func excludedOnlySource(ctx context.Context, prepared preparedCheck) ([]string, string, error) {
	paths := make([]string, len(prepared.omittedFiles))
	for i, file := range prepared.omittedFiles {
		paths[i] = file.Path
	}
	byConfig, err := reposize.ConfigExcludedPaths(ctx, prepared.repoRoot, prepared.snapshot.PatchTree, paths)
	if err != nil {
		return nil, "", err
	}
	return paths, exclusionSource(paths, byConfig), nil
}

// excludedOnlySummary says that all n changed files are excluded by source.
func excludedOnlySummary(n int, source string) string {
	if n == 1 {
		return fmt.Sprintf("all 1 changed file is excluded by %s", source)
	}
	return fmt.Sprintf("all %d changed files are excluded by %s", n, source)
}

func omittedOnlyOutcome(prepared preparedCheck) staticOutcome {
	return staticOutcome{status: "skipped", skipped: &report.Skipped{
		Code: "all_files_omitted", State: "no-analyzable-change", Repository: prepared.request.RepoURL,
		Message: "Every changed file was omitted by the large-data size filter; nothing was uploaded or analyzed and no push approval was recorded.",
	}}
}

func resolveEnums(opts *checkOptions) (string, string, error) {
	format := strings.ToLower(strings.TrimSpace(opts.format))
	if format == "" {
		format = report.FormatHuman
	}
	switch format {
	case report.FormatHuman, report.FormatJSON, report.FormatSARIF:
	default:
		return "", "", fmt.Errorf("unknown format %q (expected human, json, or sarif)", opts.format)
	}
	// An empty level is the repository's, which prepareCheck reads.
	failOn := strings.ToLower(strings.TrimSpace(opts.failOn))
	switch failOn {
	case "", "never", failOnFinding, "note", "warning", "error":
	default:
		return "", "", fmt.Errorf(
			"unknown fail-on level %q (expected never, finding, note, warning, or error)",
			opts.failOn,
		)
	}
	return format, failOn, nil
}

// resolveBases lists the bases to try, in order. An explicit revision is the
// only one. Otherwise each is a commit the service can already resolve: the
// merge base with the branch upstream, then the remote default branch, or HEAD
// when neither is known. A wrong guess is corrected by the service's
// base_not_found remedy.
//
// --base names the branch the change started from and, like
// `git diff REV...HEAD`, resolves to its merge base with HEAD, so commits that
// landed on that branch after the branch point are not sent as reverse edits.
// When HEAD has since merged a line the named branch lacks, such as a newer
// origin default branch merged into a branch stacked on another PR, the merge
// base alone would send every merged-in commit too; mergedInBase moves past
// it. --base-exact uses the named commit as is.
func resolveBases(root, rev, exact string) (baseResolution, error) {
	var resolution baseResolution
	rev, exact = strings.TrimSpace(rev), strings.TrimSpace(exact)
	if rev != "" && exact != "" {
		return resolution, fmt.Errorf("--base and --base-exact cannot be used together")
	}
	if exact != "" {
		base, err := gitx.ResolveCommit(root, exact)
		if err != nil {
			return resolution, err
		}
		return baseResolution{bases: []string{base}}, nil
	}
	if rev != "" {
		commit, err := gitx.ResolveCommit(root, rev)
		if err != nil {
			return resolution, err
		}
		base, ok, err := gitx.MergeBase(root, "HEAD", commit)
		if err != nil {
			return resolution, err
		}
		if !ok {
			return resolution, fmt.Errorf(
				"%s has no merge base with HEAD; pass --base-exact %s to diff against it directly",
				rev, rev,
			)
		}
		return mergedInBase(root, rev, commit, base), nil
	}
	var bases []string
	if base, ok, err := gitx.UpstreamBase(root); err != nil {
		return resolution, err
	} else if ok {
		bases = append(bases, base)
	}
	if base, ok, err := gitx.OriginHeadBase(root); err != nil {
		return resolution, err
	} else if ok && (len(bases) == 0 || bases[0] != base) {
		bases = append(bases, base)
	}
	if len(bases) > 0 {
		return baseResolution{bases: bases}, nil
	}
	head, err := gitx.HeadCommit(root)
	if err != nil {
		return resolution, fmt.Errorf("this repository has no commits yet, so there is nothing to check")
	}
	return baseResolution{bases: []string{head}}, nil
}

// baseResolution is the bases to try, in order, and what the CLI has to say
// about how it chose them.
type baseResolution struct {
	bases []string
	// notes explain a base the CLI moved, for --verbose.
	notes []string
	// warning says the patch carries commits HEAD merged in from a line the
	// base lacks, which a check always prints.
	warning string
}

// mergedInBase settles the base for --base rev, whose merge base with HEAD
// is base. A branch stacked on rev that has since merged a newer default
// branch, or rev's own upstream, reaches commits rev does not, and diffing
// from base would send all of them as the change.
//
// The service needs a base it can fetch, so the base stays a real commit
// rather than a local synthetic merge: when a merged-in line's merge base
// with HEAD descends from base, as it does once rev has landed on that line,
// it holds everything base does and becomes the base, which leaves exactly
// the branch's own work. When the two lines have diverged, no fetchable
// commit holds both, so base stays and the result warns that the patch
// carries the merged-in commits.
//
// A line HEAD is already on, such as a commit that has landed on the default
// branch, is skipped: its merge base with HEAD is HEAD itself, HEAD merged
// nothing from it, and moving the base there would empty the patch.
func mergedInBase(root, rev, commit, base string) baseResolution {
	type line struct{ name, mergeBase string }
	var lines []line
	seen := map[string]bool{commit: true}
	head, _ := gitx.HeadCommit(root)
	for _, name := range []string{gitx.OriginHead(root), upstreamOf(root, rev)} {
		if name == "" {
			continue
		}
		tip, err := gitx.ResolveCommit(root, name)
		if err != nil || seen[tip] {
			continue
		}
		seen[tip] = true
		mergeBase, ok, err := gitx.MergeBase(root, "HEAD", tip)
		if err != nil || !ok || mergeBase == head {
			continue
		}
		lines = append(lines, line{name, mergeBase})
	}
	resolution := baseResolution{bases: []string{base}}
	for moved := true; moved; {
		moved = false
		for _, merged := range lines {
			if merged.mergeBase == base || !gitx.IsAncestor(root, base, merged.mergeBase) {
				continue
			}
			resolution.notes = append(resolution.notes, fmt.Sprintf(
				"slopcop: HEAD merged %s, which already holds %s's merge base %s, so the base is %s, the merge base with %s",
				merged.name, rev, shortSHA(base), shortSHA(merged.mergeBase), merged.name,
			))
			base = merged.mergeBase
			moved = true
		}
	}
	resolution.bases = []string{base}
	for _, merged := range lines {
		if gitx.IsAncestor(root, merged.mergeBase, base) {
			continue
		}
		count := gitx.CountCommits(root, base, merged.mergeBase)
		resolution.warning = fmt.Sprintf(
			"slopcop: HEAD merged %d commit(s) from %s that %s does not have, so the patch carries their changes too. "+
				"To check only this branch's work, merge %s into %s and push it, then check again; "+
				"to check the whole stack, pass --base %s.",
			count, merged.name, rev, merged.name, rev, merged.name,
		)
		break
	}
	return resolution
}

// upstreamOf is the upstream of the local branch rev names, or "".
func upstreamOf(root, rev string) string {
	if strings.HasPrefix(rev, "-") {
		return ""
	}
	return gitx.UpstreamOf(root, rev)
}

// resolveSelection collects the policy selection the service should evaluate
// in addition to its hosted catalog. The repository's own rules under
// .slopcop/policies join unless discovery is disabled.
func resolveSelection(root string, opts *checkOptions) (service.Selection, error) {
	var selection service.Selection
	var files []string
	if !opts.noDiscovery {
		discovered, err := discoverPolicies(root)
		if err != nil {
			return selection, err
		}
		files = append(files, discovered...)
	}
	for _, file := range opts.policies {
		relative, err := policyPath(root, file)
		if err != nil {
			return selection, err
		}
		files = append(files, relative)
	}
	selection.Files = dedupe(files)
	selection.PolicyIDs = dedupe(opts.policyIDs)
	selection.Packs = dedupe(opts.policyPacks)
	selection.Categories = dedupe(opts.policyCategories)
	return selection, nil
}

func discoverPolicies(root string) ([]string, error) {
	dir := filepath.Join(root, filepath.FromSlash(policyDirectory))
	info, err := os.Stat(dir)
	if errors.Is(err, fs.ErrNotExist) {
		return nil, nil
	}
	if err != nil {
		return nil, fmt.Errorf("read %s: %w", policyDirectory, err)
	}
	if !info.IsDir() {
		return nil, nil
	}
	var files []string
	err = filepath.WalkDir(dir, func(path string, entry fs.DirEntry, walkErr error) error {
		if walkErr != nil {
			return walkErr
		}
		if entry.IsDir() {
			return nil
		}
		if !entry.Type().IsRegular() || !strings.HasSuffix(entry.Name(), ".rqlp") {
			return nil
		}
		relative, err := filepath.Rel(root, path)
		if err != nil {
			return err
		}
		files = append(files, filepath.ToSlash(relative))
		return nil
	})
	if err != nil {
		return nil, fmt.Errorf("read %s: %w", policyDirectory, err)
	}
	sort.Strings(files)
	return files, nil
}

func policyPath(root, file string) (string, error) {
	file = strings.TrimSpace(file)
	if file == "" {
		return "", fmt.Errorf("policy file path is empty")
	}
	if !strings.HasSuffix(file, ".rqlp") {
		return "", fmt.Errorf("policy file must end in .rqlp: %s", file)
	}
	absolute := file
	if !filepath.IsAbs(absolute) {
		absolute = filepath.Join(root, file)
	}
	relative, err := filepath.Rel(root, absolute)
	if err != nil || relative == ".." || strings.HasPrefix(relative, ".."+string(filepath.Separator)) {
		return "", fmt.Errorf("policy file must be inside the repository: %s", file)
	}
	relative = filepath.ToSlash(relative)
	if !safeRelativePath(relative) {
		return "", fmt.Errorf("policy file path is not usable: %s", file)
	}
	return relative, nil
}

func safeRelativePath(path string) bool {
	if path == "" || strings.HasPrefix(path, "/") || strings.Contains(path, "\\") {
		return false
	}
	if len(path) > 4096 || strings.Contains(path, "\x00") {
		return false
	}
	for _, segment := range strings.Split(path, "/") {
		if segment == "" || segment == "." || segment == ".." {
			return false
		}
	}
	return true
}

func dedupe(values []string) []string {
	var out []string
	seen := make(map[string]bool, len(values))
	for _, value := range values {
		value = strings.TrimSpace(value)
		if value == "" || seen[value] {
			continue
		}
		seen[value] = true
		out = append(out, value)
	}
	return out
}

func resolveServiceURL(cfg config.Config, flagValue string) string {
	for _, candidate := range []string{
		flagValue,
		os.Getenv("SLOPCOP_SERVICE"),
	} {
		if value := strings.TrimSpace(candidate); value != "" {
			return value
		}
	}
	return cfg.DefaultService()
}

// reportedService is the service URL a report names: the client's, without
// any user, query or fragment, so a credential in the URL stays out of it.
func reportedService(baseURL string) string {
	parsed, err := url.Parse(baseURL)
	if err != nil {
		return ""
	}
	parsed.User = nil
	parsed.RawQuery = ""
	parsed.ForceQuery = false
	parsed.Fragment = ""
	parsed.RawFragment = ""
	return parsed.String()
}

// resolveToken is the credential for the service a command talks to:
// $SLOPCOP_TOKEN, which CI sets for the one service it uses, else the login
// stored for that service. A login stored for another service is never sent.
func resolveToken(cfg config.Config, serviceURL string) string {
	if token := strings.TrimSpace(os.Getenv("SLOPCOP_TOKEN")); token != "" {
		return token
	}
	return cfg.TokenFor(serviceURL)
}

func valueOr(value, fallback string) string {
	if value == "" {
		return fallback
	}
	return value
}

func shortSHA(value string) string {
	if len(value) > 12 {
		return value[:12]
	}
	return value
}

// staticBlockingCount uses the service's new findings. The service lists the
// most severe findings first, so omitted findings cannot hide a higher rank.
func staticBlockingCount(response service.Response, level string) int {
	count := 0
	for _, finding := range response.Findings {
		if blocksPush(finding, level) {
			count++
		}
	}
	return count
}

// blocksPush says whether a finding is new and at or above the push level.
// A severity the CLI does not know counts as an error; info never blocks.
func blocksPush(finding service.Finding, level string) bool {
	if level == "never" || !finding.New || finding.Severity == "info" {
		return false
	}
	rank := map[string]int{"note": 1, "warning": 2, "error": 3}
	severity := rank[finding.Severity]
	if severity == 0 {
		severity = 3
	}
	return level == "finding" || severity >= rank[level]
}

// pullRequestFailOn is the threshold a SlopCop pull request check applies to
// a repository whose .slopcop/config.toml sets no [check] fail_on: any new
// definite finding fails the pull request, whatever its severity. The push
// level (gate.blockOn) is the CLI's and defaults to error, so without a
// repository threshold the two disagree about every finding in between.
// advisoryFindings counts those, and the docs' exit-codes page states the
// rules side by side; change it with this constant if the service's rule
// changes.
const pullRequestFailOn = failOnFinding

// pullRequestLevel is the threshold a pull request check applies to a
// repository with [check] fail_on set to repository ("" for none).
func pullRequestLevel(repository string) string {
	return cmp.Or(repository, pullRequestFailOn)
}

// levelStrictness orders the thresholds from the one that fails on nothing
// to the one that fails on any finding.
var levelStrictness = map[string]int{"never": 0, "error": 1, "warning": 2, "note": 3, failOnFinding: 4}

// repositoryPushLevel is the push level for a check of a tree whose [check]
// fail_on is repository. The repository's threshold, which its pull request
// checks apply, raises the default push level so the two agree, but never
// lowers it: a change can set its own fail_on, and what blocks a push stays
// the human's to loosen. A gate.blockOn the user set stands as it is.
func repositoryPushLevel(cfg config.Config, level, repository string) string {
	if repository == "" || (cfg.Gate != nil && cfg.Gate.BlockOn != "") {
		return level
	}
	if levelStrictness[repository] > levelStrictness[level] {
		return repository
	}
	return level
}

// advisoryFindings counts the new findings that do not block the push at
// level but fail a pull request check at prLevel: the definite ones below the
// push level and at or above prLevel. A service from before certainty omits
// it, and listed only definite findings. An info finding fails neither. The
// new findings the service left out of the list (summary.omittedFindings)
// count too, unless prLevel is never: the push gate does not see them, so
// none blocks, and their severity is unknown. Under --certainty all some of
// those may be less certain, so the count can then run high, never low.
func advisoryFindings(response service.Response, level, prLevel string) int {
	// A push level at least as strict as the pull request's blocks every
	// finding that fails it, omitted ones included: the service lists the
	// most severe first, so an omitted one is no more severe than a listed
	// one that did not block.
	if levelStrictness[prLevel] <= levelStrictness[level] {
		return 0
	}
	count := int(response.Summary.OmittedFindings)
	for _, finding := range response.Findings {
		definite := finding.Certainty == "" || finding.Certainty == certaintyDefinite
		if definite && blocksPush(finding, prLevel) && !blocksPush(finding, level) {
			count++
		}
	}
	return count
}

// advisoryNotice is the stderr line for a tree that was approved for push
// with findings a pull request check fails on. Without it a change that is
// green at the push gate goes red on the pull request with no warning.
func advisoryNotice(count int, level, repository string) string {
	noun, verb := "findings", "do"
	if count == 1 {
		noun, verb = "finding", "does"
	}
	failsOn := "any new " + pullRequestFailOn
	if repository != "" {
		failsOn = fmt.Sprintf("new findings at or above %s, this repository's [check] fail_on", repository)
	}
	return fmt.Sprintf("slopcop: %d new static %s below the push level (%s) %s not block the push, but a SlopCop pull request check fails on %s. "+
		"Before you open a pull request, fix them, run `slopcop ignore <id>` for a false positive, "+
		"or keep deliberate test inputs out of the rule with [check] in .slopcop/config.toml.",
		count, noun, level, verb, failsOn)
}

// staticPasses says whether the static half allows the tree to be approved
// for push. A half that did not run (ai mode) or skipped an inactive
// repository allows it; otherwise it needs a finished response of a known
// status with no new finding at or above the push level and no run failure.
// Findings below that level are advisory, and --fail-on plays no part, so no
// option of a check can loosen what blocks a push. A rule that could not
// answer for a cause of its own (unsupported, timed out) does not block, but
// a run failure left every check of an analyzer run without an answer, such
// as when the analyzer process was killed, so that run checked nothing.
func staticPasses(static staticOutcome, mode, level string) bool {
	return mode == modeAI || static.skipped != nil ||
		(static.response != nil && static.response.KnownStatus() &&
			staticBlockingCount(*static.response, level) == 0 && len(static.response.RunFailures) == 0)
}

// staticApproves is staticPasses for the approval of a tree. A skip for a
// workspace out of checks leaves the review alone to judge the change, so
// only a clean review of the whole change approves beside it. syntheticBase
// says the review read from a base that absorbed merged-in changes, which
// only the static half was to check; an empty review, as of a clean
// upstream merge, likewise relies on that half.
func staticApproves(static staticOutcome, verdict review.Verdict, syntheticBase bool, mode, level string) bool {
	return staticAccepts(static, syntheticBase, mode, level) && (!outOfChecks(static) || verdict.Status == review.StatusClean)
}

// staticAccepts is staticPasses for what an override may build on: a skip
// for a workspace out of checks beside a review from a synthetic base left
// the merged-in changes unread by either half, so no override accepts it.
func staticAccepts(static staticOutcome, syntheticBase bool, mode, level string) bool {
	return staticPasses(static, mode, level) && !(outOfChecks(static) && syntheticBase)
}

// reviewPasses says whether the review half allows the tree to be approved.
// A change the repository's own exclusions emptied leaves the reviewers
// nothing to read, so an empty review passes it, as the service's "Nothing
// checked" does. A clean upstream merge whose synthetic review baseline
// absorbed all merged-in changes likewise leaves nothing new to review
// locally while the static half still checks the real-base patch. The size
// filter emptying a change is not the same: those files are in scope but
// went unread, so it stays unapproved.
func reviewPasses(mode string, verdict review.Verdict, prepared preparedCheck) bool {
	// An empty review passes only when nothing in its scope went unread.
	excludedOnly := prepared.onlyExcluded() && !prepared.reviewSizeOmitted
	return mode == modeStatic || verdict.Status == review.StatusClean ||
		((excludedOnly || prepared.reviewMergedClean) && verdict.Status == review.StatusEmpty)
}

// staticRunFailedOnly says the static half blocks the push only because an
// analyzer run failed: the service answered, with no new finding at or above
// the push level, but a run failure left every check of an analyzer run
// without an answer. Running the check again is the first remedy; when the
// run keeps failing, `slopcop override --reason` may accept the tree.
func staticRunFailedOnly(static staticOutcome, mode, level string) bool {
	return mode != modeAI && static.skipped == nil && static.response != nil && static.response.KnownStatus() &&
		staticBlockingCount(*static.response, level) == 0 && len(static.response.RunFailures) > 0
}

// staticRateLimited says the service refused the static half with
// rate_limited. The limit is the login's or the workspace's, not a judgment
// of the change, so the half checked nothing.
func staticRateLimited(static staticOutcome, mode string) bool {
	return mode != modeAI && static.failure != nil && static.failure.Body.Code == rateLimitedCode
}

// staticNotRun is why the static half blocks the push only because it
// checked nothing: its analyzer run failed, which an override may accept, or
// the service rate-limited it, which only a person may. It is
// review.StaticRan otherwise, a real static failure or a blocking finding
// included.
func staticNotRun(static staticOutcome, mode, level string) review.NotRun {
	switch {
	case staticRunFailedOnly(static, mode, level):
		return review.StaticRunFailed
	case staticRateLimited(static, mode):
		return review.StaticRateLimited
	}
	return review.StaticRan
}

// runFailureNotice is the stderr line for a check whose tree is unapproved
// only because the static half checked nothing, its analyzer run failed or
// the service rate-limited it, when an override would accept it. It is ""
// otherwise. It prints in every format: an agent reads json and would
// otherwise find no way past a run that fails every time.
func runFailureNotice(static staticOutcome, verdict review.Verdict, prepared preparedCheck, mode, level string) string {
	notRun := staticNotRun(static, mode, level)
	if mode != modeBoth || notRun == review.StaticRan ||
		(!reviewPasses(mode, verdict, prepared) && !verdict.Overridable()) {
		return ""
	}
	if notRun == review.StaticRateLimited {
		wait := "Wait"
		if seconds := static.failure.RetryAfterSeconds(); seconds > 0 {
			wait = fmt.Sprintf("Wait the %d seconds the service asked for", seconds)
		}
		return "slopcop: the service rate-limited the static check, so it checked nothing and the tree is not approved for push. " +
			wait + " and run the check again. If the limit lasts, only the user may accept the tree: " +
			"propose it with `slopcop override --propose --reason \"why this tree is safe to push\"`, and tell them the service refused to check it."
	}
	failure := static.response.RunFailures[0]
	cause := report.Printable(failure.Reason)
	if detail := strings.TrimSpace(failure.Detail); detail != "" {
		cause += ": " + report.Printable(detail)
	}
	return fmt.Sprintf("slopcop: the static analyzer run failed (%s), so it checked nothing and the tree is not approved for push. "+
		"Run the check again. If it fails the same way again, `slopcop override --reason \"why this tree is safe to push\"` "+
		"approves this tree only, with the reason recorded; report the failure to SlopCop.", cause)
}

// originHasNoBranches is gitx.OriginHasNoBranches, which reaches the network;
// tests replace it.
var originHasNoBranches = gitx.OriginHasNoBranches

// staticAvailability says whether the static half could have run beside a
// review-only check, from what the checkout and the login say: it needs an
// origin on a host the service checks, a token for the service, and a commit of the
// repository the service can read, which origin lacks while it has no
// branch. originEmpty says it could not run only for that last reason, as
// before the first push of a new repository. Asking origin is the last step,
// so a checkout without a login never reaches the network.
func staticAvailability(ctx context.Context, cfg config.Config, serviceFlag, root string) (available, originEmpty bool) {
	origin, err := gitx.OriginURL(root)
	if err != nil {
		return false, false
	}
	repoURL, err := gitx.CanonicalRepoURL(origin)
	if err != nil || localRepository(repoURL).State == statusUnsupported {
		return false, false
	}
	if resolveToken(cfg, resolveServiceURL(cfg, serviceFlag)) == "" {
		return false, false
	}
	ctx, cancel := context.WithTimeout(ctx, 10*time.Second)
	defer cancel()
	if originHasNoBranches(ctx, root) {
		return false, true
	}
	return true, false
}

// reviewOnlyReason is why a passing review-only check did not approve its
// tree, for the push line.
const reviewOnlyReason = "only the review ran (--mode ai), and this repository can run the static check; run `slopcop check` so both halves check it"

// reviewOnlyRefusedNotice is the stderr line for a passing review-only check
// that does not approve its tree because the static half could have run. It
// takes the tree.
const reviewOnlyRefusedNotice = "slopcop: the review passed, but tree %s is not approved for push: a review-only check (--mode ai) does not approve a tree when this repository can run the static check. " +
	"Run `slopcop check` to check it with both halves, or `slopcop check --mode static` for the static half alone."

// firstPushApprovalNotice is the stderr line for a review-only approval that
// stands because origin has no branch yet. It takes the tree and the base.
const firstPushApprovalNotice = "slopcop: approved without a static check: tree %s may be pushed on the review alone, because origin has no branches yet and the service cannot read any commit of this repository. " +
	"After this first push, run `slopcop check --mode static --base-exact %s` to run the static check on the same change."

// approvalReason names why a check did not approve its tree, for the line a
// person or agent reads before pushing. It checks the causes in the order the
// approval rule does.
func approvalReason(empty, reviewPassed bool, verdict review.Verdict, static staticOutcome, mode, level string) string {
	if empty {
		// A check of nothing approves nothing, and no override follows
		// from it: the way out for a commit the remote already has, such
		// as a release tag of a merged commit, is a push that names it
		// (#350).
		return "nothing was checked (empty change). To push a commit the remote already has, such as a release tag, name it in a push run as its own command (git push origin <tag>), which needs no check; to check work, pass --base"
	}
	if !reviewPassed {
		if verdict.Status == review.StatusFindings {
			return "the review found problems (fix them, or override wrong ones with slopcop override)"
		}
		return "the review did not complete"
	}
	if mode != modeAI && static.response != nil && static.response.KnownStatus() {
		if n := staticBlockingCount(*static.response, level); n > 0 {
			return fmt.Sprintf("%d static finding(s) at or above %s", n, level)
		}
		if failures := static.response.RunFailures; len(failures) > 0 {
			remedy := "run the check again"
			if mode == modeBoth {
				remedy += ", and if it keeps failing, accept the tree with slopcop override --reason"
			}
			return fmt.Sprintf("the static analyzer run failed (%s), so it checked nothing; %s", failures[0].Reason, remedy)
		}
	}
	if outOfChecks(static) {
		return "the workspace has no checks left, so the static check was skipped, and the local review did not check the change on its own"
	}
	if staticRateLimited(static, mode) {
		remedy := "wait and run the check again"
		if mode == modeBoth {
			remedy += ", and if the limit lasts, propose an override with slopcop override --propose for the user to accept"
		}
		return "the service rate-limited the static check, so it checked nothing; " + remedy
	}
	return "the static check did not complete (failed, pending, or unknown status)"
}

// reviewersStartingNotice says which reviewers are about to run and, when one
// of them or a fallback runs on Codex, what a Codex reviewer can read. A check
// that reuses a saved review starts no reviewer, so it says neither.
func reviewersStartingNotice(w io.Writer, settings review.Settings) {
	fmt.Fprintf(w, "slopcop: reviewing with %s; this can take several minutes.\n", reviewerNames(settings.Reviewers, settings.ReviewerEfforts))
	if review.UsesCodex(settings) {
		fmt.Fprintln(w, "slopcop: "+review.CodexReadNotice())
	}
}

func reviewerNames(families []review.Family, efforts ...[]string) string {
	if len(families) == 0 {
		return "no configured reviewers"
	}
	names := make([]string, len(families))
	for i, f := range families {
		effort := ""
		if len(efforts) > 0 && i < len(efforts[0]) {
			effort = efforts[0][i]
		}
		names[i] = review.FormatReviewerSpec(f, effort)
	}
	return strings.Join(names, ", ")
}

// maxQuotedFileBytes bounds the file a report reads to quote a finding's
// span.
const maxQuotedFileBytes = 4 << 20

// treeSource reads files from the tree a check uploaded, so a report quotes
// the text the service analyzed rather than a later edit. The path is the
// service's, so it only ever names an object in that tree.
func treeSource(root, tree string) report.Source {
	if tree == "" {
		return nil
	}
	return func(path string) ([]byte, bool) {
		object := tree + ":" + path
		size, err := gitx.Run(root, "cat-file", "-s", object)
		if err != nil {
			return nil, false
		}
		if bytes, err := strconv.Atoi(size); err != nil || bytes > maxQuotedFileBytes {
			return nil, false
		}
		content, err := gitx.RunBytes(root, nil, "cat-file", "blob", object)
		return content, err == nil
	}
}

// warnLowCredits says on stderr, at the point of use and before a check is
// refused, that the workspace's free checks and credits, or its plan's
// changes, are running low or have run out. JSON carries the same figures in
// its credits or changes block instead.
func warnLowCredits(cmd *cobra.Command, response *service.Response) {
	if response == nil {
		return
	}
	if line := report.LowBalanceLine(response.Credits, response.Changes); line != "" {
		fmt.Fprintln(cmd.ErrOrStderr(), line)
	}
}

// localReviewBase keeps synthetic trees private to the local reviewer. The
// hosted patch must continue to use a fetchable commit.
func localReviewBase(root, base, tree string, opts *checkOptions) (string, []string, string) {
	if strings.TrimSpace(opts.baseExact) != "" {
		return "", nil, ""
	}
	names := []string{gitx.OriginHead(root)}
	if opts.base != "" {
		names = append(names, upstreamOf(root, opts.base))
	}
	head, _ := gitx.HeadCommit(root)
	var commits, lines []string
	seen := map[string]bool{}
	for _, name := range names {
		if name == "" {
			continue
		}
		tip, err := gitx.ResolveCommit(root, name)
		if err != nil || tip == base {
			continue
		}
		mb, ok, err := gitx.MergeBase(root, head, tip)
		if err != nil || !ok || mb == head || gitx.IsAncestor(root, mb, base) || seen[mb] {
			continue
		}
		seen[mb] = true
		commits = append(commits, mb)
		lines = append(lines, name)
	}
	if len(commits) == 0 {
		return "", nil, ""
	}
	reason := fmt.Sprintf("HEAD merged commits from %s that base %s does not have", strings.Join(lines, ", "), shortSHA(base))
	independent, err := gitx.Run(root, append([]string{"merge-base", "--independent"}, commits...)...)
	if err != nil {
		return "", nil, reason + ": " + err.Error()
	}
	commits = strings.Fields(independent)
	if len(commits) != 1 {
		return "", nil, reason + "; multiple independent merged lines"
	}
	mb := commits[0]
	if gitx.IsAncestor(root, base, mb) {
		baseTree, err := gitx.Run(root, "rev-parse", mb+"^{tree}")
		if err != nil {
			return "", nil, reason + ": " + err.Error()
		}
		return baseTree, []string{mb}, ""
	}
	supported, err := gitx.SupportsMergeTreeWriteTree(root)
	if err != nil {
		return "", nil, reason + ": " + err.Error()
	}
	if !supported {
		return "", nil, reason + "; synthetic baseline requires Git >= 2.39.5"
	}
	baseline, err := gitx.MergeTreeBaseline(root, base, mb, tree)
	if err != nil {
		return "", nil, reason + "; merge-tree fallback: " + err.Error()
	}
	return baseline, []string{mb}, ""
}

// reusedLine says whose identical check answered this one and that it was
// not charged. The name comes from the service, so it is kept printable.
func reusedLine(from service.ReusedFrom, now time.Time) string {
	return fmt.Sprintf("slopcop: answered from the identical check %s started %s in this workspace; this check was not charged.",
		report.Printable(from.Name), checkAge(now.Sub(from.StartedAt)))
}

// checkAge is how long ago a check started, at most an hour for one reused.
func checkAge(age time.Duration) string {
	switch minutes := int(age.Round(time.Minute) / time.Minute); {
	case minutes < 1:
		return "just now"
	case minutes == 1:
		return "a minute ago"
	default:
		return fmt.Sprintf("%d minutes ago", minutes)
	}
}
