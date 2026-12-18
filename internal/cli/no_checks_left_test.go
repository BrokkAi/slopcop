package cli

import (
	"encoding/json"
	"net/http"
	"os"
	"strings"
	"testing"

	"github.com/BrokkAi/slopcop/internal/config"
	"github.com/BrokkAi/slopcop/internal/gitx"
	"github.com/BrokkAi/slopcop/internal/report"
	"github.com/BrokkAi/slopcop/internal/review"
	"github.com/BrokkAi/slopcop/internal/service"
)

// noChecksLeftDoc is what the tests read of a check's JSON report.
type noChecksLeftDoc struct {
	Status        string `json:"status"`
	StaticStatus  string `json:"staticStatus"`
	Approved      bool   `json:"approved"`
	Code          string `json:"code"`
	State         string `json:"state"`
	Message       string `json:"message"`
	Remedy        string `json:"remedy"`
	TopUpURL      string `json:"topUpUrl"`
	ReviewSkipped string `json:"reviewSkipped"`
	Review        *struct {
		Status string `json:"status"`
	} `json:"review"`
}

// noChecksLeftRepo is a checkout with one changed file, a reviewer that
// answers fakeMode, the push gate installed, and a service that refuses
// every check as out of credits, naming topUp when it is not "".
func noChecksLeftRepo(t *testing.T, fakeMode, topUp string) (repo, serviceURL string) {
	t.Helper()
	return noChecksLeftRepoAnswering(t, fakeMode, topUp, whoamiBody)
}

// noChecksLeftRepoAnswering is noChecksLeftRepo with whoami answering
// whoami, such as with a plan priced by change.
func noChecksLeftRepoAnswering(t *testing.T, fakeMode, topUp, whoami string) (repo, serviceURL string) {
	t.Helper()
	isolateUserConfig(t)
	realRepositoryCheck(t)
	t.Setenv("SLOPCOP_TOKEN", "secret")
	repo = newRepo(t, "https://github.com/Acme/widgets.git")
	writeFile(t, repo, "README.md", "changed\n")
	t.Setenv("SLOPCOP_FAKE_ACP", "1")
	cfg := config.Config{Mode: "both", Review: &config.Review{Reviewers: []string{"terra"}, Adapters: map[string]config.Adapter{"codex": {Command: []string{os.Args[0], "-test.run=^TestFakeAgent$", "--fake-mode=" + fakeMode}}}}}
	if _, err := config.Save(cfg); err != nil {
		t.Fatal(err)
	}
	server, _ := accountServiceAnswering(t, whoami, func(w http.ResponseWriter, r *http.Request, _ map[string]any) {
		if r.URL.Path != "/v1/check" {
			t.Errorf("unexpected POST %s", r.URL.Path)
		}
		body := map[string]any{"code": "insufficient_credits", "message": "Your workspace is out of credits.", "remedy": "Add credits, then retry.", "retryable": false}
		if topUp != "" {
			body["topUpUrl"] = topUp
		}
		w.Header().Set("Content-Type", "application/json")
		w.WriteHeader(http.StatusPaymentRequired)
		_ = json.NewEncoder(w).Encode(body)
	})
	installUserGate(t)
	return repo, server.URL
}

func decodeNoChecksLeft(t *testing.T, out, stderr string) noChecksLeftDoc {
	t.Helper()
	var doc noChecksLeftDoc
	if err := json.Unmarshal([]byte(out), &doc); err != nil {
		t.Fatalf("stdout is not JSON: %v: %q, stderr = %q", err, out, stderr)
	}
	return doc
}

func approvedTree(t *testing.T, repo string) bool {
	t.Helper()
	tree, err := gitx.WorkingTreeID(repo, nil)
	if err != nil {
		t.Fatal(err)
	}
	ok, err := review.Reviewed(repo, tree)
	if err != nil {
		t.Fatal(err)
	}
	return ok
}

// A workspace out of checks keeps the local review: the static half is
// skipped, not failed, and a passing review approves the tree for push.
func TestNoChecksLeftSkipsTheStaticHalfAndThePassingReviewApproves(t *testing.T) {
	const topUp = "https://slopcop.test/credits"
	repo, serviceURL := noChecksLeftRepo(t, "clean", topUp)

	code, out, stderr := runCLI(t, "check", "--root", repo, "--service", serviceURL, "--format", "json", "--timeout", "30s")
	doc := decodeNoChecksLeft(t, out, stderr)
	if code != service.ExitClean || doc.Status != "skipped" || !doc.Approved || doc.Code != report.NoChecksLeftCode ||
		doc.State != "out-of-checks" || doc.TopUpURL != topUp || doc.Review == nil || doc.Review.Status != string(review.StatusClean) || doc.ReviewSkipped != "" {
		t.Fatalf("exit = %d, json = %+v: %s %s", code, doc, out, stderr)
	}
	if !strings.Contains(doc.Message, "no checks left, so the static check was skipped") || !strings.Contains(doc.Message, "The local review still ran") ||
		!strings.Contains(doc.Remedy, topUp) {
		t.Errorf("message = %q, remedy = %q", doc.Message, doc.Remedy)
	}
	for _, want := range []string{
		"slopcop: Your SlopCop workspace has no checks left, so the static check was skipped. The local review still ran, and its result is this check's result. Add checks or upgrade at " + topUp,
		"may be pushed: it passed the local review. The static check was skipped, as the workspace has no checks left.",
	} {
		if !strings.Contains(stderr, want) {
			t.Errorf("stderr lacks %q: %s", want, stderr)
		}
	}
	if strings.Contains(stderr, "insufficient_credits") || strings.Contains(stderr, "slopcop override") {
		t.Errorf("stderr reports a failure: %s", stderr)
	}
	if !approvedTree(t, repo) {
		t.Error("the tree is not approved for push after a passing review")
	}

	code, human, humanErr := runCLI(t, "check", "--root", repo, "--service", serviceURL, "--timeout", "30s")
	if code != service.ExitClean || !strings.HasPrefix(human, "Static check: skipped\nYour SlopCop workspace has no checks left") ||
		!strings.Contains(human, "Add checks or upgrade at "+topUp) || !strings.Contains(human, "Review:") {
		t.Errorf("human: exit = %d, stdout = %q, stderr = %q", code, human, humanErr)
	}
}

// The review's verdict decides the check when the static half is skipped:
// findings fail it and leave the tree unapproved, and they stay overridable.
func TestNoChecksLeftLeavesReviewFindingsToDecide(t *testing.T) {
	repo, serviceURL := noChecksLeftRepo(t, "findings", "")

	code, out, stderr := runCLI(t, "check", "--root", repo, "--service", serviceURL, "--format", "json", "--timeout", "30s")
	doc := decodeNoChecksLeft(t, out, stderr)
	if code != service.ExitFindings || doc.Status != "findings" || doc.StaticStatus != "skipped" || doc.Approved ||
		doc.Code != report.NoChecksLeftCode || doc.Review == nil || doc.Review.Status != string(review.StatusFindings) {
		t.Fatalf("exit = %d, json = %+v: %s %s", code, doc, out, stderr)
	}
	if doc.TopUpURL != "" || !strings.Contains(doc.Remedy, supportContact) {
		t.Errorf("without a top-up link: topUpUrl = %q, remedy = %q", doc.TopUpURL, doc.Remedy)
	}
	if !strings.Contains(stderr, "may not be pushed yet: the review found problems") {
		t.Errorf("stderr lacks the push line for review findings: %s", stderr)
	}
	if approvedTree(t, repo) {
		t.Error("the tree is approved for push beside review findings")
	}
	if code, overrideOut, overrideErr := runCLI(t, "override", "--root", repo, "--reason", "the finding is a deliberate example in the fixture"); code != 0 {
		t.Fatalf("override of the review's findings: exit = %d, stdout = %q, stderr = %q", code, overrideOut, overrideErr)
	}
}

// A static-only check of a workspace out of checks is skipped and exits 0.
// Nothing checked the change, so it approves nothing, and an approval an
// earlier check gave the same tree stands.
func TestNoChecksLeftStaticOnlyIsSkippedAndApprovesNothing(t *testing.T) {
	const topUp = "https://slopcop.test/credits"
	repo, serviceURL := noChecksLeftRepo(t, "clean", topUp)

	code, out, stderr := runCLI(t, "check", "--root", repo, "--service", serviceURL, "--mode", "static", "--format", "json", "--timeout", "30s")
	doc := decodeNoChecksLeft(t, out, stderr)
	if code != service.ExitClean || doc.Status != "skipped" || doc.Approved || doc.Code != report.NoChecksLeftCode ||
		doc.Review != nil || doc.ReviewSkipped != report.ReviewSkippedStaticMode || doc.TopUpURL != topUp {
		t.Fatalf("exit = %d, json = %+v: %s %s", code, doc, out, stderr)
	}
	if !strings.Contains(doc.Message, "No local review runs in static mode, so nothing checked this change.") || strings.Contains(doc.Message, "still ran") {
		t.Errorf("message = %q", doc.Message)
	}
	if !strings.Contains(stderr, "slopcop: Your SlopCop workspace has no checks left") || strings.Contains(stderr, "may be pushed") {
		t.Errorf("stderr = %s", stderr)
	}
	if approvedTree(t, repo) {
		t.Error("a static-only check that checked nothing approved the tree")
	}

	// A check with a passing review approves the tree; a static-only rerun
	// that is skipped again leaves that approval alone.
	if code, _, stderr := runCLI(t, "check", "--root", repo, "--service", serviceURL, "--format", "json", "--timeout", "30s"); code != service.ExitClean || !approvedTree(t, repo) {
		t.Fatalf("both mode: exit = %d, approved = %v: %s", code, approvedTree(t, repo), stderr)
	}
	if code, _, stderr := runCLI(t, "check", "--root", repo, "--service", serviceURL, "--mode", "static", "--format", "json", "--timeout", "30s"); code != service.ExitClean || !approvedTree(t, repo) {
		t.Fatalf("static rerun: exit = %d, approved = %v: %s", code, approvedTree(t, repo), stderr)
	}
}

// Only the out-of-checks refusal is a skip: another billing or permission
// refusal still fails the check and needs a person.
func TestOtherRefusalsStillFailTheStaticHalf(t *testing.T) {
	isolateUserConfig(t)
	realRepositoryCheck(t)
	t.Setenv("SLOPCOP_TOKEN", "secret")
	repo := newRepo(t, "https://github.com/Acme/widgets.git")
	writeFile(t, repo, "README.md", "changed\n")
	for _, refusal := range []string{"owner_required", "no_access", "active_repository_limit_reached"} {
		server, _ := accountService(t, func(w http.ResponseWriter, _ *http.Request, _ map[string]any) {
			w.Header().Set("Content-Type", "application/json")
			w.WriteHeader(http.StatusForbidden)
			_ = json.NewEncoder(w).Encode(map[string]any{"code": refusal, "message": "Refused.", "remedy": "Ask an owner.", "retryable": false})
		})
		code, out, stderr := runCLI(t, "check", "--root", repo, "--service", server.URL, "--mode", "static", "--format", "json", "--timeout", "30s")
		doc := decodeNoChecksLeft(t, out, stderr)
		if code != service.ExitNeedsPerson || doc.Status != "failed" || doc.Code != refusal || doc.Approved {
			t.Errorf("%s: exit = %d, json = %+v: %s", refusal, code, doc, stderr)
		}
	}
}

// A review that did not finish checked nothing either, so the skip does not
// say the review ran, and the check fails as a failed review does.
func TestNoChecksLeftWithAFailedReviewClaimsNoReview(t *testing.T) {
	repo, serviceURL := noChecksLeftRepo(t, "auth-required", "")

	code, out, stderr := runCLI(t, "check", "--root", repo, "--service", serviceURL, "--format", "json", "--timeout", "30s")
	doc := decodeNoChecksLeft(t, out, stderr)
	if code != service.ExitIncomplete || doc.Approved || doc.Code != report.NoChecksLeftCode ||
		doc.Review == nil || doc.Review.Status != string(review.StatusFailed) {
		t.Fatalf("exit = %d, json = %+v: %s %s", code, doc, out, stderr)
	}
	if !strings.Contains(doc.Message, "The local review did not complete, so this check does not pass.") || strings.Contains(doc.Message+stderr, "still ran") {
		t.Errorf("message = %q, stderr = %s", doc.Message, stderr)
	}
	if approvedTree(t, repo) {
		t.Error("the tree is approved after a failed review")
	}
}

// Beside a skip for a workspace out of checks only a clean review approves:
// an empty one, as of a clean upstream merge the review baseline absorbed,
// left the merged changes to the static half that did not run.
func TestNoChecksLeftApprovesOnlyBesideACleanReview(t *testing.T) {
	skipped := noChecksLeftOutcome("https://github.com/Acme/widgets", &service.Error{Body: service.ErrorBody{Code: insufficientCreditsCode}}, nil)
	for status, want := range map[review.Status]bool{
		review.StatusClean: true, review.StatusEmpty: false, review.StatusFindings: false, review.StatusFailed: false,
	} {
		if got := staticApproves(skipped, review.Verdict{Status: status}, false, modeBoth, "error"); got != want {
			t.Errorf("review %s: staticApproves = %v, want %v", status, got, want)
		}
	}
	// Other skips keep their rule: an excluded-only change approves beside an
	// empty review.
	excluded := staticOutcome{status: "skipped", skipped: &report.Skipped{Code: allFilesExcludedCode}}
	if !staticApproves(excluded, review.Verdict{Status: review.StatusEmpty}, false, modeBoth, "error") {
		t.Error("an excluded-only skip no longer approves beside an empty review")
	}
	// A clean review that read from a base absorbing merged-in changes did
	// not read those changes, so it approves nothing beside the skip either.
	if staticApproves(skipped, review.Verdict{Status: review.StatusClean}, true, modeBoth, "error") {
		t.Error("a clean review of part of the change approved it beside the skip")
	}
	// Nor may an override accept that review's findings.
	if staticAccepts(skipped, true, modeBoth, "error") || !staticAccepts(skipped, false, modeBoth, "error") {
		t.Error("staticAccepts does not refuse only the skip beside a synthetic review base")
	}
	if got := noChecksLeftMessage(modeBoth, review.StatusClean, true, nil); !strings.Contains(got, "read only part of the change") {
		t.Errorf("partial review message = %q", got)
	}
	if got := noChecksLeftMessage(modeBoth, review.StatusEmpty, false, nil); !strings.Contains(got, "nothing checked this change and it is not approved") {
		t.Errorf("empty review message = %q", got)
	}
}
