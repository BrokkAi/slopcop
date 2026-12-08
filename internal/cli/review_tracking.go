package cli

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"strings"
	"sync"
	"time"

	"github.com/spf13/cobra"

	"github.com/BrokkAi/slopcop/internal/config"
	"github.com/BrokkAi/slopcop/internal/gitx"
	"github.com/BrokkAi/slopcop/internal/review"
	"github.com/BrokkAi/slopcop/internal/service"
)

// reviewReportTimeout bounds everything one command sends about a local
// review. Tracking must never hold up a check or an override. A variable
// so a test of a stalled report need not wait it out.
var reviewReportTimeout = 3 * time.Second

// workspaceLookupTimeout is the part of that a stalled workspace lookup can
// use, so the report itself is still sent.
const workspaceLookupTimeout = time.Second

// maxDispositionSends bounds the requests one undo has open at a time.
const maxDispositionSends = 4

// reviewCheckRef is the hosted check a review ran beside, or nil when the
// check gave no id to name it by. Only a check that ran both halves counts,
// and only the answer's exact "findings" turns tracking on, so a CLI upgrade
// alone never starts sending.
func reviewCheckRef(mode string, static staticOutcome, client *service.Client) *review.CheckRef {
	response := static.response
	if mode != modeBoth || response == nil || client == nil || response.CheckID == "" || !response.KnownStatus() {
		return nil
	}
	return &review.CheckRef{
		ID:        response.CheckID,
		Service:   client.BaseURL,
		Workspace: firstWorkspaceID(response.WorkspaceID, client.Workspace),
		Tracked:   response.ReviewTracking == review.TrackingFindings,
	}
}

// pullRequestOfCheck is the pull request a GitHub Actions run is for, read
// from the run's event payload at path, and the branch it is of. Both are
// zero unless the event is a pull request's of the checked repository: a
// workflow can check another repository with --root, and that one's reviews
// are not this pull request's. The branch is named only for a pull request
// from the repository itself, since a fork's branch name, such as main, is
// another branch here.
func pullRequestOfCheck(path, repoURL string) (number int, headBranch string) {
	event, ok := pullRequestEventOf(path, repoURL)
	if !ok {
		return 0, ""
	}
	return event.number, event.headBranch
}

// setChangeLink names, on a check request, the change the check belongs to,
// the same way a review report does (reportReview): a hash of the check's
// workspace and the branch, and the pull request in its own CI run. Actions
// checks a pull request out detached, so there the branch is the one the
// event names. It says whether the branch is origin's default branch only
// when this clone knows origin/HEAD. workspace is the id the check runs in;
// without it, or on a detached HEAD, no key is sent.
func setChangeLink(request *service.Request, workspace, root, branch string) {
	request.DropChangeLink()
	var headBranch string
	request.PullRequestNumber, headBranch = pullRequestOfCheck(os.Getenv("GITHUB_EVENT_PATH"), request.RepoURL)
	if branch == "" {
		branch = headBranch
	}
	request.ChangeKey = review.ChangeKey(workspace, branch)
	if request.ChangeKey == "" {
		return
	}
	if head, ok := strings.CutPrefix(gitx.OriginHead(root), "origin/"); ok && head != "" {
		onDefault := head == branch
		request.DefaultBranch = &onDefault
	}
}

// pullRequestEvent is what a workflow event payload says of the checked
// repository's pull request.
type pullRequestEvent struct {
	number int
	// headBranch is the head branch, for a pull request from the repository
	// itself only.
	headBranch string
	// headSHA is the pull request's head commit as the payload names it.
	headSHA string
}

// pullRequestEventOf reads the event payload at path, and is false unless it
// holds a pull request of the repository repoURL names.
func pullRequestEventOf(path, repoURL string) (pullRequestEvent, bool) {
	if path == "" || repoURL == "" {
		return pullRequestEvent{}, false
	}
	data, err := os.ReadFile(path)
	if err != nil {
		return pullRequestEvent{}, false
	}
	type repository struct {
		HTMLURL string `json:"html_url"`
	}
	var event struct {
		Repository  repository `json:"repository"`
		PullRequest *struct {
			Number int `json:"number"`
			Head   struct {
				Ref  string     `json:"ref"`
				SHA  string     `json:"sha"`
				Repo repository `json:"repo"`
			} `json:"head"`
		} `json:"pull_request"`
	}
	if json.Unmarshal(data, &event) != nil || event.PullRequest == nil || event.PullRequest.Number <= 0 {
		return pullRequestEvent{}, false
	}
	same := func(r repository) bool {
		url, err := gitx.CanonicalRepoURL(r.HTMLURL)
		return err == nil && strings.EqualFold(url, repoURL)
	}
	if !same(event.Repository) {
		return pullRequestEvent{}, false
	}
	found := pullRequestEvent{number: event.PullRequest.Number, headSHA: event.PullRequest.Head.SHA}
	if same(event.PullRequest.Head.Repo) {
		found.headBranch = event.PullRequest.Head.Ref
	}
	return found, true
}

// firstWorkspaceID is the first candidate that is a workspace id, or "".
func firstWorkspaceID(candidates ...string) string {
	for _, candidate := range candidates {
		if uuidPattern.MatchString(candidate) {
			return candidate
		}
	}
	return ""
}

// reportReview sends the finished review of a tracked check. It runs after
// the report is printed and has no result: whatever happens here, the check's
// output and exit are what they were. --verbose hears why it did not land.
// repoURL is the canonical URL of the checked repository, and branch the
// branch the check's snapshot was taken on, "" when detached.
func reportReview(cmd *cobra.Command, ref *review.CheckRef, client *service.Client, root, repoURL, branch string, verdict review.Verdict, settings review.Settings, version string, verbose bool) {
	if ref == nil {
		// A review with no check to report to, as in --mode ai, still counts
		// as the newest to hold its findings: an override of one must not
		// reach an older tracked check through it.
		_ = review.RememberLocalReview(root, verdict)
		return
	}
	note := func(format string, args ...any) {
		if verbose {
			fmt.Fprintf(cmd.ErrOrStderr(), "slopcop: review not reported: "+format+"\n", args...)
		}
	}
	command := func(f review.Family) []string { return review.CommandFor(f, settings) }
	body, ok := review.BuildReport(verdict, version, command)
	if !ok {
		return
	}
	checked := *ref
	remember := func(replace bool) {
		// A tracked check holds what its report carried. One that is not holds
		// every finding it reported, so none can be sent to an older check.
		var keys []string
		if checked.Tracked {
			keys = body.Keys()
		}
		if err := review.RememberCheck(root, checked, verdict, keys, replace); err != nil {
			note("could not remember the check: %v", err)
		}
	}
	if !ref.Tracked {
		remember(true)
		return
	}
	ctx, cancel := context.WithTimeout(cmd.Context(), reviewReportTimeout)
	defer cancel()
	limited := client.BestEffort(reviewReportTimeout)
	// An older service's answer names no workspace, and a check in the login's
	// own workspace has none on the client, so ask which one the login is in.
	if checked.Workspace == "" {
		lookup, stop := context.WithTimeout(ctx, workspaceLookupTimeout)
		if whoami, err := limited.Whoami(lookup); err == nil {
			checked.Workspace = firstWorkspaceID(whoami.Workspace.ID)
		}
		stop()
	}
	// Without a workspace id a request would go to whichever workspace the
	// login is in by then, so nothing is sent, now or for later overrides.
	if checked.Workspace == "" {
		note("the check's workspace is not known")
		checked.Tracked = false
		remember(true)
		return
	}
	limited.Workspace = checked.Workspace
	// Which change the review was of, so the service can add up what a
	// change's reviews cost: a hash of the branch, and the pull request
	// when this is its CI run. Actions checks a pull request out detached,
	// so there the branch is the one the event names: the same key as a
	// review of that branch on a developer's machine.
	var headBranch string
	body.PullRequest, headBranch = pullRequestOfCheck(os.Getenv("GITHUB_EVENT_PATH"), repoURL)
	if branch == "" {
		branch = headBranch
	}
	body.Change = review.ChangeKey(checked.Workspace, branch)
	if !body.Reused {
		body.Run = review.NewRunID()
	}
	status, err := limited.ReportReview(ctx, ref.ID, body)
	var refused *service.Error
	switch {
	case errors.As(err, &refused) && refused.StatusCode >= 400 && refused.StatusCode < 500:
		// The service answered that it would not store this report. A report
		// recorded here before still stands, so an entry for it is kept.
		note("%v", err)
		checked.Tracked = false
		remember(false)
	case err != nil:
		note("%v", err)
		remember(false) // It may have landed before the answer was lost.
	case status == "recorded":
		remember(true)
	case status == "already_recorded":
		// The first report stands, and its findings with it. Without a record
		// of what it held, as when another checkout sent it, nothing later can
		// name its findings, so this check is not tracked here.
		if !review.KnownCheck(root, checked.ID) {
			checked.Tracked = false
		}
		remember(false)
	case status == "off":
		checked.Tracked = false
		remember(true)
	default:
		note("the service answered status %q", status)
		remember(false)
	}
}

// sendDispositions tells the service of an override made on tracked checks.
// The local override has already succeeded; nothing here can change that, and
// nothing is printed.
func sendDispositions(ctx context.Context, serviceFlag, version string, refs []review.CheckRef, disposition service.ReviewDisposition) {
	if len(refs) == 0 {
		return
	}
	cfg, err := config.Load()
	if err != nil {
		return
	}
	ctx, cancel := context.WithTimeout(ctx, reviewReportTimeout)
	defer cancel()
	var wg sync.WaitGroup
	slots := make(chan struct{}, maxDispositionSends)
	for _, ref := range refs {
		client := dispositionClient(cfg, serviceFlag, version, ref)
		if !ref.Tracked || client == nil {
			continue
		}
		wg.Add(1)
		go func() {
			defer wg.Done()
			select {
			case slots <- struct{}{}:
				defer func() { <-slots }()
			case <-ctx.Done():
				return
			}
			_, _ = client.RecordReviewDisposition(ctx, ref.ID, disposition)
		}()
	}
	wg.Wait()
}

// dispositionClient is a client for the service and workspace the check ran
// against, or nil without a credential for it or a workspace id to name. $SLOPCOP_TOKEN belongs to the
// service this command is pointed at, so it is not sent to any other.
func dispositionClient(cfg config.Config, serviceFlag, version string, ref review.CheckRef) *service.Client {
	if !uuidPattern.MatchString(ref.Workspace) {
		return nil
	}
	token := cfg.TokenFor(ref.Service)
	if strings.TrimRight(strings.TrimSpace(resolveServiceURL(cfg, serviceFlag)), "/") == ref.Service {
		token = resolveToken(cfg, ref.Service)
	}
	if token == "" {
		return nil
	}
	client, err := service.New(ref.Service, token, "slopcop/"+version, reviewReportTimeout)
	if err != nil {
		return nil
	}
	client.Workspace = ref.Workspace
	return client.BestEffort(reviewReportTimeout)
}
