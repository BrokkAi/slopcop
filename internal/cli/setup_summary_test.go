package cli

import (
	"bytes"
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/BrokkAi/slopcop/internal/review"
	"github.com/BrokkAi/slopcop/internal/service"
)

func TestLocalReviewPlanSaysWhyTheReviewDidNotRun(t *testing.T) {
	for _, tc := range []struct {
		mode, fallback string
		wantMode, skip string
		none           bool
	}{
		{mode: modeBoth, wantMode: service.LocalReviewBoth},
		{mode: modeStatic, wantMode: service.LocalReviewStatic, skip: service.SkippedChosen},
		{mode: modeStatic, fallback: staticForCI, wantMode: service.LocalReviewStatic, skip: service.SkippedCI},
		{mode: modeStatic, fallback: staticForNoReviewers, wantMode: service.LocalReviewStatic, skip: service.SkippedNoReviewers},
		{mode: modeAI, none: true},
	} {
		plan := localReviewPlan(tc.mode, tc.fallback, 2, "1.2.3")
		if tc.none {
			if plan != nil {
				t.Fatalf("%s: plan = %+v, want none", tc.mode, plan)
			}
			continue
		}
		if plan == nil || plan.Mode != tc.wantMode || plan.Skipped != tc.skip || plan.Reviewers != 2 || plan.CLIVersion != "1.2.3" {
			t.Fatalf("%s/%s: plan = %+v", tc.mode, tc.fallback, plan)
		}
	}
	// The service takes at most eight reviewers and a plain version.
	if plan := localReviewPlan(modeBoth, "", 40, "dev build (dirty)"); plan.Reviewers != maxSummaryReviewers || plan.CLIVersion != "" {
		t.Fatalf("bounded plan = %+v", plan)
	}
	if plan := hookReviewPlan(1, "1.2.3"); plan.Mode != service.LocalReviewStatic || plan.Skipped != service.SkippedHook {
		t.Fatalf("hook plan = %+v", plan)
	}
}

func TestSummarizeCountsReviewersAndNothingElse(t *testing.T) {
	verdict := review.Verdict{Reused: true, Reviewers: []review.Reviewer{
		{Status: review.StatusFindings}, {Status: review.StatusClean}, {Status: review.StatusFailed},
	}}
	summary := summarize(service.LocalReview{Mode: service.LocalReviewBoth, Reviewers: 3}, verdict)
	if summary.Finished != 2 || summary.Failed != 1 || !summary.Reused {
		t.Fatalf("summary = %+v", summary)
	}
	encoded, err := json.Marshal(summary)
	if err != nil {
		t.Fatal(err)
	}
	var fields map[string]any
	if err := json.Unmarshal(encoded, &fields); err != nil {
		t.Fatal(err)
	}
	for name := range fields {
		switch name {
		case "mode", "skipped", "reviewers", "cliVersion", "finished", "failed", "reused":
		default:
			t.Fatalf("the summary carries %q: %s", name, encoded)
		}
	}
}

// The plan goes with every check and the outcome follows the review,
// whatever the workspace tracks.
func TestACheckSendsItsReviewPlanAndOutcome(t *testing.T) {
	for _, tracking := range []string{"", "off", "findings"} {
		t.Run("tracking="+tracking, func(t *testing.T) {
			repo := trackedRepo(t, "findings")
			server := newTrackingService(t, tracking, nil)
			code, _, stderr := runCLI(t, "check", "--root", repo, "--service", server.URL, "--format", "json")
			if code != 1 {
				t.Fatalf("exit %d: %s", code, stderr)
			}
			if len(server.checks) != 1 {
				t.Fatalf("checks = %d", len(server.checks))
			}
			plan, _ := server.checks[0]["localReview"].(map[string]any)
			if plan["mode"] != "both" || plan["reviewers"] != float64(1) || plan["skipped"] != nil {
				t.Fatalf("plan = %v", server.checks[0]["localReview"])
			}
			if len(server.summaries) != 1 {
				t.Fatalf("summaries = %d", len(server.summaries))
			}
			got := server.summaries[0]
			if got["mode"] != "both" || got["finished"] != float64(1) || got["failed"] != float64(0) {
				t.Fatalf("summary = %v", got)
			}
			for name := range got {
				switch name {
				case "mode", "reviewers", "cliVersion", "finished", "failed", "reused":
				default:
					t.Fatalf("the summary carries %q: %v", name, got)
				}
			}
		})
	}
}

func TestAStaticCheckSendsThePlanAndNoOutcome(t *testing.T) {
	repo := trackedRepo(t, "findings")
	server := newTrackingService(t, "", nil)
	runCLI(t, "check", "--root", repo, "--service", server.URL, "--mode", "static", "--format", "json")
	if len(server.checks) != 1 {
		t.Fatalf("checks = %d", len(server.checks))
	}
	plan, _ := server.checks[0]["localReview"].(map[string]any)
	if plan["mode"] != "static" || plan["skipped"] != "chosen" {
		t.Fatalf("plan = %v", server.checks[0]["localReview"])
	}
	if len(server.summaries) != 0 {
		t.Fatalf("summaries = %v", server.summaries)
	}
}

func TestSetupNotesArePrintedAndReported(t *testing.T) {
	repo := trackedRepo(t, "clean")
	server := newTrackingService(t, "", nil)
	server.answerExtra = `"setup":[{"code":"pull_request_checks_off","message":"pull request checks are off for this repository."}],`
	_, stdout, stderr := runCLI(t, "check", "--root", repo, "--service", server.URL, "--format", "json")
	if !strings.Contains(stderr, "Setup: pull request checks are off for this repository.") {
		t.Fatalf("stderr = %s", stderr)
	}
	var out struct {
		Setup []service.SetupNote `json:"setup"`
	}
	if err := json.Unmarshal([]byte(stdout), &out); err != nil {
		t.Fatalf("%v: %s", err, stdout)
	}
	if len(out.Setup) != 1 || out.Setup[0].Code != "pull_request_checks_off" {
		t.Fatalf("setup = %+v", out.Setup)
	}
}

func TestPrintSetupNotesSkipsAnEmptyNote(t *testing.T) {
	var out bytes.Buffer
	printSetupNotes(&out, nil)
	printSetupNotes(&out, &service.Response{Setup: []service.SetupNote{{Code: "x"}, {Code: "y", Message: "do this."}}})
	if out.String() != "Setup: do this.\n" {
		t.Fatalf("out = %q", out.String())
	}
}

// A service from before localReview refuses the field; the check is sent
// again without it.
func TestSendCheckDropsARefusedLocalReview(t *testing.T) {
	sends := 0
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		var body map[string]any
		_ = json.NewDecoder(r.Body).Decode(&body)
		sends++
		w.Header().Set("Content-Type", "application/json")
		if _, ok := body["localReview"]; ok {
			w.WriteHeader(http.StatusBadRequest)
			_, _ = w.Write([]byte(`{"code":"invalid_change","message":"Unknown field.","remedy":"Update.","retryable":false}`))
			return
		}
		_, _ = w.Write([]byte(`{"status":"clean","baseCommit":"0000000000000000000000000000000000000000","applied":true,"summary":{},"findings":[],"incomplete":[]}`))
	}))
	defer server.Close()
	client, err := service.New(server.URL, "", "slopcop/test", time.Minute)
	if err != nil {
		t.Fatal(err)
	}
	request := service.Request{
		RepoURL:     "https://github.com/BrokkAi/slopcop",
		BaseCommit:  "0000000000000000000000000000000000000000",
		LocalReview: &service.LocalReview{Mode: service.LocalReviewBoth, Reviewers: 1},
	}
	if _, err := sendCheck(context.Background(), client, &request, nil); err != nil {
		t.Fatal(err)
	}
	if request.LocalReview != nil || sends != 2 {
		t.Fatalf("localReview = %+v after %d sends", request.LocalReview, sends)
	}
}

// A service that knows include but not localReview keeps the included files:
// only the newer field is dropped.
func TestSendCheckKeepsIncludeWhenOnlyLocalReviewIsRefused(t *testing.T) {
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		var body map[string]any
		_ = json.NewDecoder(r.Body).Decode(&body)
		w.Header().Set("Content-Type", "application/json")
		if _, ok := body["localReview"]; ok {
			w.WriteHeader(http.StatusBadRequest)
			_, _ = w.Write([]byte(`{"code":"invalid_change","message":"Unknown field.","remedy":"Update.","retryable":false}`))
			return
		}
		_, _ = w.Write([]byte(`{"status":"clean","baseCommit":"0000000000000000000000000000000000000000","applied":true,"summary":{},"findings":[],"incomplete":[]}`))
	}))
	defer server.Close()
	client, err := service.New(server.URL, "", "slopcop/test", time.Minute)
	if err != nil {
		t.Fatal(err)
	}
	request := service.Request{
		RepoURL:     "https://github.com/BrokkAi/slopcop",
		BaseCommit:  "0000000000000000000000000000000000000000",
		Include:     []string{"research/*.py"},
		Attribution: &service.Attribution{Harness: "claude-code"},
		LocalReview: &service.LocalReview{Mode: service.LocalReviewStatic, Skipped: service.SkippedChosen},
	}
	if _, err := sendCheck(context.Background(), client, &request, nil); err != nil {
		t.Fatal(err)
	}
	if request.LocalReview != nil || request.Include == nil || request.Attribution == nil {
		t.Fatalf("request = %+v", request)
	}
}
