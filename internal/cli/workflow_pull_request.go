package cli

import (
	"os"
	"regexp"
	"strconv"
	"strings"

	"github.com/BrokkAi/slopcop/internal/service"
)

// fullCommitID is a full SHA-1 commit id.
var fullCommitID = regexp.MustCompile(`^[0-9a-f]{40}$`)

// workflowOfCheck is the pull request a GitHub Actions pull_request or
// pull_request_target run is checking, for the check request's workflow, or
// nil anywhere else, as on a push, outside Actions, or when the checked
// repository is not the event's. The head is the pull request's own head
// commit, not GITHUB_SHA, which on pull_request is the merge commit the
// workflow checks out.
func workflowOfCheck(repoURL string) *service.Workflow {
	if os.Getenv("GITHUB_ACTIONS") != "true" {
		return nil
	}
	switch os.Getenv("GITHUB_EVENT_NAME") {
	case "pull_request", "pull_request_target":
	default:
		return nil
	}
	event, ok := pullRequestEventOf(os.Getenv("GITHUB_EVENT_PATH"), repoURL)
	head := strings.ToLower(event.headSHA)
	if !ok || !fullCommitID.MatchString(head) {
		return nil
	}
	workflow := &service.Workflow{
		Provider:    service.WorkflowGitHubActions,
		PullRequest: event.number,
		HeadCommit:  head,
	}
	if runID, err := strconv.ParseInt(strings.TrimSpace(os.Getenv("GITHUB_RUN_ID")), 10, 64); err == nil && runID > 0 {
		workflow.RunID = runID
	}
	return workflow
}
