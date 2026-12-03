package cli

import (
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/BrokkAi/slopcop/internal/config"
	"github.com/BrokkAi/slopcop/internal/gitx"
	"github.com/BrokkAi/slopcop/internal/review"
)

// A review that failed after a reviewer reported findings, as when its state
// could not be saved, found something against the tree, so it withdraws the
// approval like any check with findings.
func TestFailedReviewWithFindingsKeepsNoApproval(t *testing.T) {
	verdict := review.Verdict{Status: review.StatusFailed, Reviewers: []review.Reviewer{{Status: review.StatusFindings}}}
	keep, err := keepsLaterApproval(preparedCheck{}, false, time.Now(), modeBoth, verdict, staticOutcome{}, "error")
	if err != nil || keep {
		t.Fatalf("keepsLaterApproval = %v, %v; want false", keep, err)
	}
}

// When the reviewers hang, the way out is `slopcop check --mode static`. A
// clean static check approves the tree, and the hung check's late end, with
// a review that did not finish and a clean static half, must leave that
// approval standing. An approval the tree had before the hung check started
// is withdrawn as before.
func TestHungReviewLeavesLaterStaticApproval(t *testing.T) {
	for _, tc := range []struct {
		name                       string
		approveBefore, renew, kept bool
	}{
		{name: "approved while the review hung", kept: true},
		{name: "approved before the check started", approveBefore: true},
		{name: "approval renewed while the review hung", approveBefore: true, renew: true, kept: true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			isolateUserConfig(t)
			installUserGate(t)
			repo := newRepo(t, "https://github.com/BrokkAi/slopcop.git")
			writeFile(t, repo, "README.md", "changed\n")
			trace := filepath.Join(t.TempDir(), "agent.trace")
			t.Setenv("SLOPCOP_FAKE_ACP", "1")
			cfg := config.Config{Mode: "both", Review: &config.Review{Reviewers: []string{"terra"}, Adapters: map[string]config.Adapter{"codex": {Command: []string{os.Args[0], "-test.run=^TestFakeAgent$", "--fake-mode=hang", "--fake-trace=" + trace}}}}}
			if _, err := config.Save(cfg); err != nil {
				t.Fatal(err)
			}
			server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
				w.Header().Set("Content-Type", "application/json")
				_, _ = w.Write([]byte(`{"status":"clean","baseCommit":"0123456789abcdef0123456789abcdef01234567","applied":true,"summary":{"files":1,"newFindings":0},"findings":[]}`))
			}))
			defer server.Close()
			snapshot, err := gitx.CaptureWorkingTree(repo, nil, nil)
			if err != nil {
				t.Fatal(err)
			}
			if tc.approveBefore {
				if err := review.MarkReviewed(repo, snapshot.Tree); err != nil {
					t.Fatal(err)
				}
			}
			if !tc.approveBefore || tc.renew {
				// The static-only check the agent runs once the reviewer
				// hangs approves the tree while the hung check still runs.
				go func() {
					deadline := time.Now().Add(10 * time.Second)
					for time.Now().Before(deadline) {
						if data, _ := os.ReadFile(trace); strings.Contains(string(data), "prompt\n") {
							_ = review.MarkReviewed(repo, snapshot.Tree)
							_ = review.NoteStaticApproval(repo, snapshot.Tree)
							return
						}
						time.Sleep(10 * time.Millisecond)
					}
				}()
			}
			code, out, stderr := runCLI(t, "check", "--root", repo, "--service", server.URL, "--format", "json", "--review-timeout", "2s")
			if code == 0 {
				t.Fatalf("a check whose review timed out passed: %s %s", out, stderr)
			}
			reviewed, err := review.Reviewed(repo, snapshot.Tree)
			if err != nil {
				t.Fatal(err)
			}
			if reviewed != tc.kept {
				t.Fatalf("approval standing = %v, want %v: %s", reviewed, tc.kept, stderr)
			}
			if kept := strings.Contains(stderr, "another check approved it while this one ran"); kept != tc.kept {
				t.Fatalf("kept-approval notice = %v, want %v: %s", kept, tc.kept, stderr)
			}
		})
	}
}
