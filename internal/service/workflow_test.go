package service

import (
	"context"
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"
)

// A workflow's check names its pull request and head in the request, and in
// every wait by id, so the service can say whether the App checked that head
// too; the answer's note is kept.
func TestCheckNamesTheWorkflowsPullRequestAndReadsTheOverlap(t *testing.T) {
	const checkID = "6f1c2a7e-3b4d-4e5f-8a9b-0c1d2e3f4a5b"
	const head = "89abcdef0123456789abcdef0123456789abcdef"
	var seen []string
	var posted map[string]any
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		body, _ := io.ReadAll(r.Body)
		seen = append(seen, r.Method+" "+r.URL.RequestURI())
		if r.Method == http.MethodPost {
			_ = json.Unmarshal(body, &posted)
		}
		w.Header().Set("Content-Type", "application/json")
		if len(seen) < 2 {
			w.Header().Set("Retry-After", "5")
			w.WriteHeader(http.StatusServiceUnavailable)
			_, _ = w.Write([]byte(`{"code": "check_running", "message": "Still running.", "remedy": "Wait.", "retryable": true, "checkId": "` + checkID + `"}`))
			return
		}
		_, _ = w.Write([]byte(`{"checkId": "` + checkID + `", "status": "clean", "baseCommit": "0123456789abcdef0123456789abcdef01234567", "summary": {},
			"pullRequestOverlap": {"pullRequest": 12, "headCommit": "` + head + `", "appCheckId": "a1b2c3d4-0000-4000-8000-000000000001",
				"appCheckUrl": "https://slopcop.example/app/checks/a1b2", "message": "Both started static checks."}}`))
	}))
	defer server.Close()

	client, err := New(server.URL, "secret", "", 0)
	if err != nil {
		t.Fatal(err)
	}
	client.wait = func(context.Context, time.Duration) error { return nil }
	workflow := &Workflow{Provider: WorkflowGitHubActions, PullRequest: 12, HeadCommit: head, RunID: 99}
	response, err := client.Check(context.Background(), Request{Change: "ZGlmZg==", Workflow: workflow})
	if err != nil {
		t.Fatalf("Check: %v", err)
	}
	sent, _ := posted["workflow"].(map[string]any)
	if sent["provider"] != "github_actions" || sent["pullRequest"] != float64(12) || sent["headCommit"] != head || sent["runId"] != float64(99) {
		t.Fatalf("workflow = %v", posted["workflow"])
	}
	want := "GET /v1/check/" + checkID + "?workflowHeadCommit=" + head + "&workflowPullRequest=12"
	if len(seen) != 2 || seen[1] != want {
		t.Fatalf("requests = %q, want the wait %q", seen, want)
	}
	overlap := response.PullRequestOverlap
	if overlap == nil || overlap.PullRequest != 12 || overlap.HeadCommit != head || overlap.AppCheckID == "" ||
		overlap.AppCheckURL != "https://slopcop.example/app/checks/a1b2" || overlap.Message != "Both started static checks." {
		t.Fatalf("overlap = %+v", overlap)
	}
}

// A check that names no workflow sends neither the field nor the query.
func TestCheckWithoutAWorkflowNamesNone(t *testing.T) {
	encoded, err := json.Marshal(Request{})
	if err != nil {
		t.Fatal(err)
	}
	if strings.Contains(string(encoded), "workflow") {
		t.Fatalf("request = %s", encoded)
	}
}
