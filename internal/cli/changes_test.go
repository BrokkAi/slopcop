package cli

import (
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/BrokkAi/slopcop/internal/report"
	"github.com/BrokkAi/slopcop/internal/review"
	"github.com/BrokkAi/slopcop/internal/service"
)

// The tests below run against a service that prices by reviewed change and
// so answers a changes block in place of credits. The tests of a service
// that prices by check, which sends credits or nothing, are the existing
// ones (credits_test.go, no_checks_left_test.go, account_test.go): the CLI
// says there exactly what it said before.

// changesBlock is a changes block as the service sends it, after a comma.
func changesBlock(fields string) string {
	return `,
	"changes": {"plan": "team", "periodStartedAt": "2026-12-01T00:00:00Z", "periodEndsAt": "2027-01-01T00:00:00Z",
		"planUrl": "https://slopcop.test/credits", ` + fields + `}`
}

// whoamiWithChanges is whoamiBody with a changes block for the login's
// workspace.
func whoamiWithChanges(fields string) string {
	return strings.TrimSuffix(whoamiBody, "\n}") + changesBlock(fields) + "\n}"
}

const (
	teamChanges   = `"status": "active", "changesIncluded": 150, "changesUsed": 112.5, "changesLeft": 37.5, "credits": 12, "creditsSpendable": 10, "low": false, "runOut": false`
	lowChanges    = `"status": "active", "changesIncluded": 150, "changesUsed": 125, "changesLeft": 25, "credits": 4, "creditsSpendable": 4, "low": true, "runOut": false`
	runOutChanges = `"status": "active", "changesIncluded": 150, "changesUsed": 150, "changesLeft": 0, "credits": 0, "creditsSpendable": 0, "low": false, "runOut": true`
	pausedChanges = `"status": "paused", "changesIncluded": 150, "changesUsed": 0, "changesLeft": 0, "credits": 0, "creditsSpendable": 0, "low": false, "runOut": true`
	trialChanges  = `"status": "trialing", "changesIncluded": 150, "changesUsed": 3, "changesLeft": 147, "credits": 0, "creditsSpendable": 0, "low": false, "runOut": false`
)

const lowChangesLine = "slopcop: 25 changes left on this workspace's plan this period (until 2027-01-01), and 4 change credits; a workspace owner can change the plan, or add change credits or raise the spend cap, whichever the Credits page shows is short, at https://slopcop.test/credits\n"

// A check answer that carries changes says when they run low, once, after
// the report, and JSON carries the block as the service sent it.
func TestCheckWarnsWhenThePlanIsLowOnChanges(t *testing.T) {
	isolateUserConfig(t)
	repo := newRepo(t, "https://github.com/BrokkAi/slopcop.git")
	writeFile(t, repo, "src/main.go", "package main\n")
	runGit(t, repo, "add", "-A")
	runGit(t, repo, "commit", "-qm", "base")
	writeFile(t, repo, "src/main.go", "package main\n\nfunc main() {}\n")
	base := runGit(t, repo, "rev-parse", "HEAD")
	block := changesBlock(lowChanges)
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		_, _ = fmt.Fprintf(w, creditsAnswer, base, block)
	}))
	defer server.Close()
	check := func(extra ...string) (int, string, string) {
		t.Helper()
		args := append([]string{"check", "--mode", "static", "--root", repo, "--service", server.URL, "--base", "HEAD"}, extra...)
		return runCLI(t, args...)
	}

	code, _, stderr := check()
	if code != 0 || strings.Count(stderr, lowChangesLine) != 1 || !strings.HasSuffix(stderr, lowChangesLine) {
		t.Errorf("exit = %d, stderr = %q, want the low-changes line once", code, stderr)
	}

	code, stdout, stderr := check("--format", "json")
	var document struct {
		Credits *service.Credits `json:"credits"`
		Changes *service.Changes `json:"changes"`
	}
	if code != 0 || json.Unmarshal([]byte(stdout), &document) != nil {
		t.Fatalf("json exit = %d, stdout = %s", code, stdout)
	}
	if document.Credits != nil || document.Changes == nil || document.Changes.Plan != "team" || *document.Changes.ChangesLeft != 25 ||
		!document.Changes.Low || document.Changes.PlanURL != "https://slopcop.test/credits" {
		t.Errorf("json = %+v %+v", document.Credits, document.Changes)
	}
	if strings.Contains(stderr, "changes left") {
		t.Errorf("json mode wrote the warning to stderr: %s", stderr)
	}

	// Run out: said too, and the check that ran is still clean.
	block = changesBlock(runOutChanges)
	code, _, stderr = check()
	if code != 0 || !strings.Contains(stderr, "no changes left on its plan this period: the static check of a new change is skipped (neutral, not failed) until 2027-01-01") {
		t.Errorf("run out: exit = %d, stderr = %q", code, stderr)
	}

	// Plenty left: quiet.
	block = changesBlock(teamChanges)
	if code, _, stderr = check(); code != 0 || strings.Contains(stderr, "changes left") {
		t.Errorf("plenty: exit = %d, stderr = %q", code, stderr)
	}
}

// whoami and status name the plan priced by change and what is left of it,
// and their JSON carries the block; the older plan field stays for older
// readers.
func TestWhoamiAndStatusShowThePlansChanges(t *testing.T) {
	isolateUserConfig(t)
	t.Setenv("SLOPCOP_TOKEN", "secret")
	server, _ := accountServiceAnswering(t, whoamiWithChanges(teamChanges), nil)

	code, stdout, stderr := runCLI(t, "whoami", "--service", server.URL)
	want := "Account:   dave <dave@example.com>\n" +
		"Workspace: Dave (personal, owner)\n" +
		"Plan:      Team\n" +
		"Changes:   37.5 of 150 changes left this period, until 2027-01-01; 12 change credits (10 spendable within the spend cap)\n" +
		"Service:   " + server.URL + "\n"
	if code != 0 || stdout != want {
		t.Errorf("whoami: exit = %d, stdout = %q, want %q, stderr = %s", code, stdout, want, stderr)
	}
	code, stdout, _ = runCLI(t, "whoami", "--format", "json", "--service", server.URL)
	var decoded struct {
		Plan    string           `json:"plan"`
		Changes *service.Changes `json:"changes"`
	}
	if code != 0 || json.Unmarshal([]byte(stdout), &decoded) != nil || decoded.Plan != "free" || decoded.Changes == nil ||
		decoded.Changes.Plan != "team" || decoded.Changes.CreditsSpendable != 10 {
		t.Errorf("whoami json: exit = %d, %s", code, stdout)
	}

	repo := newRepo(t, "https://github.com/Acme/widgets.git")
	code, stdout, stderr = runCLI(t, "status", "--root", repo, "--service", server.URL)
	if code != 0 || !strings.Contains(stdout, "Plan:       Team\nChanges:    37.5 of 150 changes left this period, until 2027-01-01;") {
		t.Errorf("status: exit = %d, stdout = %q, stderr = %s", code, stdout, stderr)
	}
	code, stdout, _ = runCLI(t, "status", "--root", repo, "--format", "json", "--service", server.URL)
	decoded.Changes = nil
	if code != 0 || json.Unmarshal([]byte(stdout), &decoded) != nil || decoded.Changes == nil || *decoded.Changes.ChangesIncluded != 150 {
		t.Errorf("status json: exit = %d, %s", code, stdout)
	}

	// In another workspace than the login's, status says nothing of
	// either's allowance beside the Login line, as for the older plan.
	code, stdout, _ = runCLI(t, "status", "--root", repo, "--workspace", "Acme team", "--service", server.URL)
	if code != 0 || strings.Contains(stdout, "Changes:") || !strings.Contains(stdout, "Login:      Dave (personal, owner), Team plan\n") {
		t.Errorf("status in another workspace: exit = %d, stdout = %q", code, stdout)
	}
}

// The plan's state reads in the Plan line: a trial and when it ends.
func TestWhoamiNamesATrial(t *testing.T) {
	isolateUserConfig(t)
	t.Setenv("SLOPCOP_TOKEN", "secret")
	server, _ := accountServiceAnswering(t, whoamiWithChanges(trialChanges), nil)
	code, stdout, _ := runCLI(t, "whoami", "--service", server.URL)
	if code != 0 || !strings.Contains(stdout, "Plan:      Team (trial, until 2027-01-01)\nChanges:   147 of 150 changes left this period, until 2027-01-01\n") {
		t.Errorf("exit = %d, stdout = %q", code, stdout)
	}
}

// A check refused for a plan with no changes left is skipped, never
// failed, says so in the plan's words, and the passing review decides it.
func TestNoChangesLeftSkipsTheStaticHalfInThePlansWords(t *testing.T) {
	repo, serviceURL := noChecksLeftRepoAnswering(t, "clean", "", whoamiWithChanges(runOutChanges))

	code, out, stderr := runCLI(t, "check", "--root", repo, "--service", serviceURL, "--format", "json", "--timeout", "30s")
	var doc struct {
		noChecksLeftDoc
		Changes *service.Changes `json:"changes"`
	}
	if err := json.Unmarshal([]byte(out), &doc); err != nil {
		t.Fatalf("stdout is not JSON: %v: %q, stderr = %q", err, out, stderr)
	}
	if code != service.ExitClean || doc.Status != "skipped" || !doc.Approved || doc.Code != report.NoChecksLeftCode || doc.State != "out-of-checks" ||
		doc.Review == nil || doc.Review.Status != string(review.StatusClean) || doc.Changes == nil || !doc.Changes.RunOut {
		t.Fatalf("exit = %d, json = %+v: %s %s", code, doc, out, stderr)
	}
	if !strings.Contains(doc.Message, "no changes left on its plan this period, so the static check of this change was skipped. The local review still ran") ||
		doc.TopUpURL != "https://slopcop.test/credits" ||
		doc.Remedy != "A workspace owner can change the plan, or add change credits or raise the spend cap, whichever the Credits page shows is short, at https://slopcop.test/credits, or the next period's changes arrive on 2027-01-01." {
		t.Errorf("message = %q, remedy = %q, topUpUrl = %q", doc.Message, doc.Remedy, doc.TopUpURL)
	}
	if strings.Contains(stderr, "insufficient_credits") || !strings.Contains(stderr, "may be pushed") {
		t.Errorf("stderr = %s", stderr)
	}

	// Static only: skipped, exit 0, nothing approved.
	code, out, stderr = runCLI(t, "check", "--root", repo, "--service", serviceURL, "--mode", "static", "--format", "json", "--timeout", "30s")
	if err := json.Unmarshal([]byte(out), &doc); err != nil {
		t.Fatalf("static: stdout is not JSON: %v: %q, stderr = %q", err, out, stderr)
	}
	if code != service.ExitClean || doc.Status != "skipped" || !strings.Contains(doc.Message, "No local review runs in static mode") {
		t.Errorf("static: exit = %d, json = %+v", code, doc)
	}
}

// A paused plan is named as paused, with picking a plan as the remedy.
func TestPausedPlanSkipsTheStaticHalf(t *testing.T) {
	repo, serviceURL := noChecksLeftRepoAnswering(t, "clean", "", whoamiWithChanges(pausedChanges))
	code, out, stderr := runCLI(t, "check", "--root", repo, "--service", serviceURL, "--mode", "static", "--timeout", "30s")
	if code != service.ExitClean || !strings.HasPrefix(out, "Static check: skipped\nYour SlopCop workspace's plan is paused, so the static check was skipped.") ||
		!strings.Contains(out, "A workspace owner picks a plan at https://slopcop.test/credits") {
		t.Errorf("exit = %d, stdout = %q, stderr = %q", code, out, stderr)
	}
}

// A refusal in a workspace other than the login's is worded as before:
// whoami says nothing of that workspace's plan.
func TestNoChangesLeftInAnotherWorkspaceKeepsTheGeneralWords(t *testing.T) {
	free := &service.Changes{Plan: "free", Status: "active", PeriodEndsAt: "2027-01-01T00:00:00Z", RunOut: true}
	if got := changesRemedy(free, "https://slopcop.test/credits"); got != "A workspace owner can move to a paid plan at https://slopcop.test/credits, or the next period's changes arrive on 2027-01-01." {
		t.Errorf("free remedy: %q", got)
	}
	if got := refusedPlan(t.Context(), nil); got != nil {
		t.Errorf("no client: %+v", got)
	}
	repo, serviceURL := noChecksLeftRepoAnswering(t, "clean", "", whoamiWithChanges(runOutChanges))
	code, out, stderr := runCLI(t, "check", "--root", repo, "--service", serviceURL, "--workspace", teamID, "--mode", "static", "--format", "json", "--timeout", "30s")
	doc := decodeNoChecksLeft(t, out, stderr)
	if code != service.ExitClean || doc.Status != "skipped" || !strings.Contains(doc.Message, "Your SlopCop workspace has no checks left") || strings.Contains(out, `"changes"`) {
		t.Errorf("exit = %d, json = %+v: %s", code, doc, out)
	}
}

// The audit plan says what an audit is under per-change pricing: one change
// sized by its largest slice, with each block of 8 checks after the first
// counting once more, and what the plan has left.
func TestAuditChangesText(t *testing.T) {
	left, included := 37.5, 150.0
	plan := &auditWorkspace{Changes: &service.Changes{Plan: "team", Status: "active", PeriodEndsAt: "2027-01-01T00:00:00Z",
		ChangesIncluded: &included, ChangesLeft: &left, CreditsSpendable: 10}}
	want := " On the workspace's plan an audit counts as one change of the branch it runs on, however many slices it sends: its largest slice (3.0 MiB) sets the size and every 8 checks after the first 8 count once more, so on a branch not checked before 20 checks come to at most about 15 changes." +
		" The workspace has 37.5 of its 150 changes left this period, until 2027-01-01, and 10 change credits it may spend."
	if got := auditCostText(20, 3<<20, plan); got != want {
		t.Errorf("plan:\n got %q\nwant %q", got, want)
	}
	plan.Changes.RunOut = true
	if got := auditCostText(1, 1000, plan); !strings.Contains(got, "so on a branch not checked before 1 check comes to at most about 0.5 changes") ||
		!strings.Contains(got, "no changes left this period, so the service would refuse the checks that add to the change until 2027-01-01") {
		t.Errorf("run out: %q", got)
	}
	plan.Changes.Status = service.ChangesPaused
	if got := auditCostText(4, 1000, plan); got != " The workspace's plan is paused, so the service would refuse these checks until a workspace owner picks a plan." {
		t.Errorf("paused: %q", got)
	}
	for checks, wantChanges := range map[int]float64{1: 1, 8: 1, 9: 2, 17: 3} {
		if got := auditChangeEstimate(checks, 250*1024); got != wantChanges {
			t.Errorf("%d checks of one band: %v, want %v", checks, got, wantChanges)
		}
	}
	if got := auditChangeEstimate(1, 250*1024+1); got != 2 {
		t.Errorf("one byte past a band: %v", got)
	}
}

// The hook says once in a session that the plan is low on changes, as it
// does for credits.
func TestHookSaysOnceInASessionThatChangesAreLow(t *testing.T) {
	isolateHook(t)
	repo := newRepo(t, "https://github.com/BrokkAi/slopcop.git")
	writeFile(t, repo, "demo.go", "package demo\n")
	writeSessionEdits(t, repo, "demo.go")
	left, included := 2.5, 20.0
	fake := &fakeService{active: []string{"BrokkAi/slopcop"}, changes: &service.Changes{Plan: "free", Status: "active",
		PeriodEndsAt: "2027-01-01T00:00:00Z", ChangesIncluded: &included, ChangesLeft: &left, Low: true}}
	server := fake.start(t, repo)

	want := "slopcop: 2.5 changes left on this workspace's plan this period (until 2027-01-01); a workspace owner can move to a paid plan on the Credits page in SlopCop"
	if output := runTestHook(t, server.URL, stopPayload(repo, false)); !strings.HasPrefix(output.SystemMessage, want) {
		t.Fatalf("output = %+v, want the low-changes line", output)
	}
	writeFile(t, repo, "demo.go", "package demo // changed\n")
	if output := runTestHook(t, server.URL, stopPayload(repo, false)); strings.Contains(output.SystemMessage, "changes left") || fake.checks != 2 {
		t.Fatalf("second output = %+v, checks = %d", output, fake.checks)
	}
}

// An audit plan for the login's own workspace on a plan priced by change
// says what the audit comes to, in its text and as changesEstimate, and
// carries the plan as workspace.changes.
func TestAuditPlanSaysWhatTheAuditComesToInChanges(t *testing.T) {
	isolateUserConfig(t)
	t.Setenv("SLOPCOP_TOKEN", "secret")
	repo := auditRepo(t)
	server, _ := accountServiceAnswering(t, whoamiWithChanges(teamChanges), nil)

	code, stdout, stderr := runCLI(t, "audit", "--root", repo, "--service", server.URL, "--plan", "--format", "json")
	var plan struct {
		Checks          int      `json:"checks"`
		ChangesEstimate *float64 `json:"changesEstimate"`
		Workspace       struct {
			Changes *service.Changes `json:"changes"`
		} `json:"workspace"`
	}
	if code != 0 || json.Unmarshal([]byte(stdout), &plan) != nil {
		t.Fatalf("exit = %d, stdout = %s, stderr = %s", code, stdout, stderr)
	}
	// A few small files: one small change.
	if plan.Checks != 1 || plan.ChangesEstimate == nil || *plan.ChangesEstimate != 0.5 || plan.Workspace.Changes == nil || plan.Workspace.Changes.Plan != "team" {
		t.Errorf("plan = %+v (estimate %v): %s", plan, plan.ChangesEstimate, stdout)
	}

	code, stdout, _ = runCLI(t, "audit", "--root", repo, "--service", server.URL, "--plan")
	if code != 0 || !strings.Contains(stdout, "so on a branch not checked before 1 check comes to at most about 0.5 changes. The workspace has 37.5 of its 150 changes left this period, until 2027-01-01, and 10 change credits it may spend.") {
		t.Errorf("human plan: exit = %d, stdout = %s", code, stdout)
	}

	// A service that prices by check sends no changes, and the plan has no
	// estimate.
	old, _ := accountService(t, nil)
	code, stdout, _ = runCLI(t, "audit", "--root", repo, "--service", old.URL, "--plan", "--format", "json")
	if code != 0 || strings.Contains(stdout, "changesEstimate") || strings.Contains(stdout, `"changes"`) {
		t.Errorf("older service: exit = %d, stdout = %s", code, stdout)
	}
}

// A Free plan has no change credits, so an audit plan out of changes names
// a paid plan instead.
func TestAuditChangesTextOnAnExhaustedFreePlan(t *testing.T) {
	left, included := 0.0, 20.0
	plan := &auditWorkspace{Changes: &service.Changes{Plan: "free", Status: "active", PeriodEndsAt: "2027-01-01T00:00:00Z",
		ChangesIncluded: &included, ChangesLeft: &left, RunOut: true}}
	if got := auditCostText(2, 1000, plan); !strings.HasSuffix(got, "until 2027-01-01, or until a workspace owner moves to a paid plan.") || strings.Contains(got, "change credits") {
		t.Errorf("free run out: %q", got)
	}
}
