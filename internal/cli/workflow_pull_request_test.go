package cli

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/BrokkAi/slopcop/internal/service"
)

const workflowHead = "89abcdef0123456789abcdef0123456789abcdef"

// pullRequestRun sets up a GitHub Actions run of event for a pull request of
// BrokkAi/slopcop whose head is head.
func pullRequestRun(t *testing.T, event, head string) {
	t.Helper()
	path := filepath.Join(t.TempDir(), "event.json")
	payload := `{"repository":{"html_url":"https://github.com/BrokkAi/slopcop"},"pull_request":{"number":12,"head":{"ref":"fix","sha":"` + head + `","repo":{"html_url":"https://github.com/BrokkAi/slopcop"}}}}`
	if err := os.WriteFile(path, []byte(payload), 0o600); err != nil {
		t.Fatal(err)
	}
	t.Setenv("GITHUB_ACTIONS", "true")
	t.Setenv("GITHUB_EVENT_NAME", event)
	t.Setenv("GITHUB_EVENT_PATH", path)
	t.Setenv("GITHUB_RUN_ID", "4242")
	// The merge commit a pull_request run checks out, which is not the head.
	t.Setenv("GITHUB_SHA", strings.Repeat("f", 40))
}

func TestWorkflowOfCheckIsAPullRequestRunOfTheCheckedRepository(t *testing.T) {
	const repoURL = "https://github.com/BrokkAi/slopcop"
	for _, event := range []string{"pull_request", "pull_request_target"} {
		pullRequestRun(t, event, strings.ToUpper(workflowHead))
		got := workflowOfCheck(repoURL)
		if got == nil || *got != (service.Workflow{Provider: "github_actions", PullRequest: 12, HeadCommit: workflowHead, RunID: 4242}) {
			t.Fatalf("%s: workflow = %+v", event, got)
		}
	}

	pullRequestRun(t, "pull_request", workflowHead)
	t.Setenv("GITHUB_RUN_ID", "not a number")
	if got := workflowOfCheck(repoURL); got == nil || got.RunID != 0 {
		t.Fatalf("a malformed run id: %+v", got)
	}

	for name, setup := range map[string]func(){
		"outside Actions":    func() { t.Setenv("GITHUB_ACTIONS", "") },
		"a push":             func() { t.Setenv("GITHUB_EVENT_NAME", "push") },
		"a review event":     func() { t.Setenv("GITHUB_EVENT_NAME", "pull_request_review") },
		"no event file":      func() { t.Setenv("GITHUB_EVENT_PATH", "") },
		"a short head":       func() { pullRequestRun(t, "pull_request", "89abcdef") },
		"not a commit id":    func() { pullRequestRun(t, "pull_request", strings.Repeat("z", 40)) },
		"another repository": func() {},
	} {
		pullRequestRun(t, "pull_request", workflowHead)
		setup()
		checked := repoURL
		if name == "another repository" {
			checked = "https://github.com/BrokkAi/other"
		}
		if got := workflowOfCheck(checked); got != nil {
			t.Errorf("%s: workflow = %+v", name, got)
		}
	}
}

// A check in a pull request's workflow names the pull request and its head,
// and keeps the service's note of the App's check in the JSON report.
func TestACheckInAPullRequestWorkflowNamesItAndReportsTheOverlap(t *testing.T) {
	repo := trackedRepo(t, "clean")
	pullRequestRun(t, "pull_request", workflowHead)
	server := newTrackingService(t, "", nil)
	server.answerExtra = `"pullRequestOverlap":{"pullRequest":12,"headCommit":"` + workflowHead + `","appCheckId":"a1b2c3d4-0000-4000-8000-000000000001","appCheckUrl":"https://slopcop.example/app/checks/a1b2","message":"Both started static checks."},`
	code, stdout, stderr := runCLI(t, "check", "--root", repo, "--service", server.URL, "--mode", "static", "--format", "json")
	if code != 0 {
		t.Fatalf("exit %d: %s", code, stderr)
	}
	if len(server.checks) != 1 {
		t.Fatalf("checks = %d", len(server.checks))
	}
	sent, _ := server.checks[0]["workflow"].(map[string]any)
	if sent["provider"] != "github_actions" || sent["pullRequest"] != float64(12) || sent["headCommit"] != workflowHead || sent["runId"] != float64(4242) {
		t.Fatalf("workflow = %v", server.checks[0]["workflow"])
	}
	var out struct {
		Status  string                      `json:"status"`
		Overlap *service.PullRequestOverlap `json:"pullRequestOverlap"`
	}
	if err := json.Unmarshal([]byte(stdout), &out); err != nil {
		t.Fatalf("%v: %s", err, stdout)
	}
	if out.Status != "clean" || out.Overlap == nil || out.Overlap.Message != "Both started static checks." || out.Overlap.AppCheckURL == "" {
		t.Fatalf("report = %s", stdout)
	}
}

func TestACheckOutsideAPullRequestWorkflowNamesNone(t *testing.T) {
	repo := trackedRepo(t, "clean")
	server := newTrackingService(t, "", nil)
	runCLI(t, "check", "--root", repo, "--service", server.URL, "--mode", "static", "--format", "json")
	if len(server.checks) != 1 {
		t.Fatalf("checks = %d", len(server.checks))
	}
	if _, ok := server.checks[0]["workflow"]; ok {
		t.Fatalf("workflow = %v", server.checks[0]["workflow"])
	}
}

// refusingService refuses, as a service from before them does, a check that
// carries any of fields, and records which fields each request carried.
func refusingService(t *testing.T, fields ...string) (*httptest.Server, *[][]string) {
	t.Helper()
	var sent [][]string
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		var body map[string]any
		_ = json.NewDecoder(r.Body).Decode(&body)
		var carried []string
		for _, field := range []string{"workflow", "localReview"} {
			if _, ok := body[field]; ok {
				carried = append(carried, field)
			}
		}
		sent = append(sent, carried)
		w.Header().Set("Content-Type", "application/json")
		for _, field := range fields {
			if _, ok := body[field]; ok {
				w.WriteHeader(http.StatusBadRequest)
				_, _ = w.Write([]byte(`{"code":"invalid_request","message":"Unknown field.","remedy":"Update.","retryable":false}`))
				return
			}
		}
		_, _ = w.Write([]byte(`{"status":"clean","baseCommit":"0000000000000000000000000000000000000000","applied":true,"summary":{},"findings":[],"incomplete":[]}`))
	}))
	t.Cleanup(server.Close)
	return server, &sent
}

func workflowRequest() service.Request {
	return service.Request{
		RepoURL:     "https://github.com/BrokkAi/slopcop",
		BaseCommit:  "0000000000000000000000000000000000000000",
		LocalReview: &service.LocalReview{Mode: service.LocalReviewStatic, Skipped: service.SkippedCI},
		Workflow:    &service.Workflow{Provider: service.WorkflowGitHubActions, PullRequest: 12, HeadCommit: workflowHead},
	}
}

// A service that knows localReview but not workflow keeps the local review
// summary: only the newer field is dropped.
func TestSendCheckDropsARefusedWorkflow(t *testing.T) {
	server, sent := refusingService(t, "workflow")
	client, err := service.New(server.URL, "", "slopcop/test", time.Minute)
	if err != nil {
		t.Fatal(err)
	}
	request := workflowRequest()
	if _, err := sendCheck(context.Background(), client, &request, nil); err != nil {
		t.Fatal(err)
	}
	if request.Workflow != nil || request.LocalReview == nil || len(*sent) != 2 || strings.Join((*sent)[1], ",") != "localReview" {
		t.Fatalf("workflow = %+v, localReview = %+v, sends = %v", request.Workflow, request.LocalReview, *sent)
	}
}

// A service from before both drops both, newest first.
func TestSendCheckDropsWorkflowThenLocalReview(t *testing.T) {
	server, sent := refusingService(t, "workflow", "localReview")
	client, err := service.New(server.URL, "", "slopcop/test", time.Minute)
	if err != nil {
		t.Fatal(err)
	}
	request := workflowRequest()
	if _, err := sendCheck(context.Background(), client, &request, nil); err != nil {
		t.Fatal(err)
	}
	if request.Workflow != nil || request.LocalReview != nil || len(*sent) != 3 || len((*sent)[2]) != 0 {
		t.Fatalf("sends = %v", *sent)
	}
}

const overlapReport = `{"status":"clean","checkId":"chk","summary":{"newFindings":0},"findings":[],
 "pullRequestOverlap":{"pullRequest":12,"headCommit":"` + workflowHead + `","appCheckId":"a1b2c3d4-0000-4000-8000-000000000001",
  "appCheckUrl":"https://slopcop.example/app/checks/a1b2","message":"Both started static checks for @someone <b>here</b>."}}`

// The note goes to the job summary and stderr, never to the outputs, and
// changes no exit code.
func TestCommentPutsTheOverlapInTheJobSummary(t *testing.T) {
	isolateUserConfig(t)
	clearGitHubEnv(t)
	outputs := filepath.Join(t.TempDir(), "output")
	summary := filepath.Join(t.TempDir(), "summary")
	t.Setenv("GITHUB_OUTPUT", outputs)
	t.Setenv("GITHUB_STEP_SUMMARY", summary)

	code, stdout, stderr := runCLI(t, "comment", "--report", tempFile(t, "r.json", overlapReport), "--dry-run")
	if code != 0 {
		t.Fatalf("exit = %d, stderr = %s", code, stderr)
	}
	if strings.Contains(stdout, "Both started") {
		t.Errorf("the summary comment carries the note: %s", stdout)
	}
	job, _ := os.ReadFile(summary)
	if !strings.Contains(string(job), "> [!NOTE]\n> Both started static checks for @​someone &lt;b&gt;here&lt;/b&gt;. [View the App's check](https://slopcop.example/app/checks/a1b2).\n") {
		t.Errorf("job summary = %s", job)
	}
	if !strings.Contains(stderr, "slopcop: Both started static checks for @someone <b>here</b>. https://slopcop.example/app/checks/a1b2\n") {
		t.Errorf("stderr = %s", stderr)
	}
	if got, _ := os.ReadFile(outputs); strings.Contains(string(got), "Both started") {
		t.Errorf("outputs = %s", got)
	}
}

func TestCommentWithoutAnOverlapAddsNoNote(t *testing.T) {
	isolateUserConfig(t)
	clearGitHubEnv(t)
	summary := filepath.Join(t.TempDir(), "summary")
	t.Setenv("GITHUB_STEP_SUMMARY", summary)
	if code, _, stderr := runCLI(t, "comment", "--report", tempFile(t, "r.json", commentReport), "--dry-run"); code != 0 {
		t.Fatalf("exit = %d, stderr = %s", code, stderr)
	}
	if job, _ := os.ReadFile(summary); strings.Contains(string(job), "[!NOTE]") {
		t.Errorf("job summary = %s", job)
	}
}
