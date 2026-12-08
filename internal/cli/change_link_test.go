package cli

import (
	"context"
	"testing"
	"time"

	"github.com/BrokkAi/slopcop/internal/review"
	"github.com/BrokkAi/slopcop/internal/service"
)

// listedIn makes the repository lookup answer as a listing of workspace does.
func listedIn(t *testing.T, workspace string) {
	t.Helper()
	original := checkRepository
	checkRepository = func(context.Context, *service.Client, string) (statusRepository, error) {
		return statusRepository{State: statusActive, Enabled: true, Active: true, listedIn: workspace}, nil
	}
	t.Cleanup(func() { checkRepository = original })
}

// checkSent runs a static check of repo against server and returns the
// request it sent.
func checkSent(t *testing.T, repo string, server *trackingService) map[string]any {
	t.Helper()
	before := len(server.checks)
	code, _, stderr := runCLI(t, "check", "--root", repo, "--service", server.URL, "--mode", "static", "--format", "json")
	if code != 0 {
		t.Fatalf("exit %d: %s", code, stderr)
	}
	if len(server.checks) != before+1 {
		t.Fatalf("checks = %d", len(server.checks))
	}
	return server.checks[before]
}

// Every check names its change, not only one whose review is reported: the
// tracking service here answers no reviewTracking at all.
func TestEveryCheckNamesTheChangeItBelongsTo(t *testing.T) {
	clearGitHubEnv(t)
	repo := trackedRepo(t, "clean")
	server := newTrackingService(t, "", nil)
	listedIn(t, answerWorkspace)
	runGit(t, repo, "checkout", "-q", "-b", "feature/usage")

	sent := checkSent(t, repo, server)
	if sent["changeKey"] != review.ChangeKey(answerWorkspace, "feature/usage") {
		t.Fatalf("changeKey = %v, want the key of the listing's workspace and the branch", sent["changeKey"])
	}
	for _, field := range []string{"pullRequestNumber", "defaultBranch"} {
		// Outside a pull request's run; this clone has no origin/HEAD.
		if _, ok := sent[field]; ok {
			t.Fatalf("%s = %v", field, sent[field])
		}
	}

	// Once the clone knows origin's default branch, the check says whether
	// it is on it.
	runGit(t, repo, "update-ref", "refs/remotes/origin/main", "HEAD")
	runGit(t, repo, "symbolic-ref", "refs/remotes/origin/HEAD", "refs/remotes/origin/main")
	if sent := checkSent(t, repo, server); sent["defaultBranch"] != false {
		t.Fatalf("defaultBranch = %v on a feature branch", sent["defaultBranch"])
	}
	runGit(t, repo, "checkout", "-q", "-B", "main")
	sent = checkSent(t, repo, server)
	if sent["defaultBranch"] != true || sent["changeKey"] != review.ChangeKey(answerWorkspace, "main") {
		t.Fatalf("on main: %v", sent)
	}

	// Without a workspace id there is nothing to hash the branch with.
	listedIn(t, "")
	if sent := checkSent(t, repo, server); sent["changeKey"] != nil {
		t.Fatalf("no workspace: changeKey = %v", sent["changeKey"])
	}
	listedIn(t, answerWorkspace)

	// A detached HEAD names no change.
	runGit(t, repo, "checkout", "-q", "--detach")
	sent = checkSent(t, repo, server)
	for _, field := range []string{"changeKey", "pullRequestNumber", "defaultBranch"} {
		if _, ok := sent[field]; ok {
			t.Fatalf("detached: %s = %v", field, sent[field])
		}
	}
}

// In a pull request's run Actions checks out detached: the change is the
// branch the event names, and the pull request is sent with it.
func TestACheckInAPullRequestRunNamesItsPullRequestAndBranch(t *testing.T) {
	repo := trackedRepo(t, "clean")
	runGit(t, repo, "checkout", "-q", "--detach")
	pullRequestRun(t, "pull_request", workflowHead)
	server := newTrackingService(t, "", nil)
	listedIn(t, answerWorkspace)
	sent := checkSent(t, repo, server)
	if sent["changeKey"] != review.ChangeKey(answerWorkspace, "fix") || sent["pullRequestNumber"] != float64(12) {
		t.Fatalf("changeKey = %v, pullRequestNumber = %v", sent["changeKey"], sent["pullRequestNumber"])
	}
}

// A service from before the change link refuses it; the check is sent again
// without it and keeps the older fields.
func TestSendCheckDropsARefusedChangeLink(t *testing.T) {
	server, sent := refusingService(t, "changeKey")
	client, err := service.New(server.URL, "", "slopcop/test", time.Minute)
	if err != nil {
		t.Fatal(err)
	}
	request := workflowRequest()
	onDefault := false
	request.ChangeKey, request.PullRequestNumber, request.DefaultBranch = review.ChangeKey(answerWorkspace, "fix"), 12, &onDefault
	if _, err := sendCheck(context.Background(), client, &request, nil); err != nil {
		t.Fatal(err)
	}
	if request.HasChangeLink() || request.Workflow == nil || request.LocalReview == nil || len(*sent) != 2 {
		t.Fatalf("request = %+v, sends = %v", request, *sent)
	}
}
