package review

import (
	"encoding/json"
	"fmt"
	"reflect"
	"regexp"
	"strings"
	"testing"
)

func reportOf(t *testing.T, v Verdict) Report {
	t.Helper()
	report, ok := BuildReport(v, "1.2.3", func(Family) []string {
		return []string{"npx", "--yes", "@agentclientprotocol/codex-acp@2.5.0"}
	})
	if !ok {
		t.Fatal("no report")
	}
	return report
}

func TestBuildReportFromVerdicts(t *testing.T) {
	reply := "- [P1] Handle leaks `src/a.go:10-12`\nThe file is never closed, see `short()`.\nTags: category=resource-leak api=os.File\n" +
		"- [P3] Unlocated point\nNo place named.\n"
	v := Verdict{
		Status:       StatusFindings,
		IntentSource: "actual user messages from the identified Codex rollout",
		Capture:      Capture{BaseTree: strings.Repeat("a", 40), Tree: strings.Repeat("b", 40)},
		DurationsMs:  map[string]int64{"1-terra": 1500},
		Reviewers: []Reviewer{
			{Name: "1-terra", Family: Terra, Adapter: "codex", Model: "gpt-terra-5", Effort: "high", Status: StatusFindings, Text: reply},
			{Name: "2-flash", Family: Flash, Status: StatusFindings, Text: "I looked around and this seems off to me.\nSecond line."},
			{Name: "3-haiku", Family: Haiku, Model: "haiku", ModelVersion: "5.5", Status: StatusClean, Text: CleanReply},
			{Name: "fallback1-sol", Family: Sol, Status: StatusFailed, Error: "boom", StandsInFor: "1-terra"},
		},
	}
	report := reportOf(t, v)
	if report.IntentSource != "codex-rollout" || report.Mode != "both" || report.CLIVersion != "1.2.3" || report.Origin != ReportOriginCLI {
		t.Fatalf("report = %+v", report)
	}
	first := report.Reviewers[0]
	if first.Position != 1 || first.AdapterVersion != "2.5.0" || first.Model != "gpt-terra-5" || *first.DurationMs != 1500 ||
		first.ParseQuality != ParsePartial || first.FindingCount != 2 {
		t.Fatalf("first = %+v", first)
	}
	got := first.Findings[0]
	if got.Category != "resource-leak" || got.API != "os.File" || got.Path != "src/a.go" || *got.StartLine != 10 || *got.EndLine != 12 ||
		got.Message != "The file is never closed, see `short()`." {
		t.Fatalf("finding = %+v", got)
	}
	if un := first.Findings[1]; un.Title != "" || un.Message != "" || un.Path != "" || un.Priority != "P3" {
		t.Fatalf("a finding without a location keeps no text: %+v", un)
	}
	broken := report.Reviewers[1]
	if broken.ParseQuality != ParseUnparsed || broken.FindingCount != 1 || broken.Status != StatusFindings ||
		len(broken.Findings) != 1 || broken.Findings[0].Title != "" || broken.Findings[0].Message != "" {
		t.Fatalf("a reply that breaks the format = %+v", broken)
	}
	if clean := report.Reviewers[2]; clean.ParseQuality != ParseParsed || clean.FindingCount != 0 {
		t.Fatalf("clean = %+v", clean)
	}
	// A verdict saved before reviewers had a kind gets one from its text.
	if failed := report.Reviewers[3]; failed.Position != 4 || failed.Status != StatusFailed || failed.ParseQuality != "" || failed.FailureKind != FailureOther {
		t.Fatalf("fallback = %+v", failed)
	}
	// An alias goes with the version it stood for, which prices it later.
	if haiku := report.Reviewers[2]; haiku.Model != "haiku" || haiku.ModelVersion != "5.5" {
		t.Fatalf("haiku = %+v", haiku)
	}
	body, _ := json.Marshal(report)
	if !strings.Contains(string(body), `"model":"haiku","modelVersion":"5.5"`) || strings.Count(string(body), `"failureKind"`) != 1 {
		t.Fatalf("body = %s", body)
	}
	for _, never := range []string{"looked around", "boom", "actual user messages"} {
		if strings.Contains(string(body), never) {
			t.Fatalf("body holds %q: %s", never, body)
		}
	}
}

func TestBuildReportNothingRan(t *testing.T) {
	if _, ok := BuildReport(Verdict{Status: StatusEmpty}, "1", nil); ok {
		t.Fatal("a review no reviewer ran has no report")
	}
}

func TestReportStripsCodeAndUnsafePaths(t *testing.T) {
	long := strings.Repeat("x", 60)
	reply := "- [P1] Leak `src/a.go:1`\nSee ```\nsecret := 1\n``` and ~~~\ntilde := 2\n~~~ and `" + long + "` here and ``" + long + "`x`` too.\n- [P2] Abs `/Users/me/a.go:3`\nHome path.\n"
	report := reportOf(t, Verdict{Status: StatusFindings, Reviewers: []Reviewer{{Name: "1-terra", Family: Terra, Status: StatusFindings, Text: reply}}})
	findings := report.Reviewers[0].Findings
	if m := findings[0].Message; strings.Contains(m, "secret") || strings.Contains(m, "tilde") || strings.Contains(m, long) || !strings.Contains(m, codeOmitted) {
		t.Fatalf("message = %q", m)
	}
	if findings[1].Path != "" || findings[1].Title != "" {
		t.Fatalf("an absolute path is not sent: %+v", findings[1])
	}
}

func TestReportBounds(t *testing.T) {
	var reply strings.Builder
	for i := range 150 {
		fmt.Fprintf(&reply, "- [P2] Finding %d `src/a.go:%d`\n%s\n", i, i+1, strings.Repeat("é<", 240))
	}
	var reviewers []Reviewer
	for i := range 10 {
		reviewers = append(reviewers, Reviewer{Name: fmt.Sprintf("%d-terra", i+1), Family: Terra, Status: StatusFindings, Text: reply.String()})
	}
	report := reportOf(t, Verdict{Status: StatusFindings, Reviewers: reviewers})
	if len(report.Reviewers) != maxReportReviewers {
		t.Fatalf("reviewers = %d", len(report.Reviewers))
	}
	body, _ := json.Marshal(report)
	if len(body) > 256*1024 {
		t.Fatalf("body = %d bytes", len(body))
	}
	for _, r := range report.Reviewers {
		if r.FindingCount != 150 || len(r.Findings) > maxReportFindings || len(r.Findings) == 0 {
			t.Fatalf("count = %d, kept = %d", r.FindingCount, len(r.Findings))
		}
	}
}

func TestReportSaysWhatAStandingOverrideLeftOut(t *testing.T) {
	reply := "- [P1] Kept `src/a.go:1`\nStays.\n- [P2] Left out `src/b.go:5`\nOverridden earlier.\n"
	v := Verdict{Status: StatusFindings, Reviewers: []Reviewer{{Name: "1-terra", Family: Terra, Status: StatusFindings, Text: reply}}}
	left := v.reported()[1]
	v.Overridden = []OverriddenFinding{{Finding: left, OverrideID: "rv-aaaaaaaaaaaa", Match: MatchWords}}
	v.PromptOverrides = []string{"rv-aaaaaaaaaaaa", "rv-bbbbbbbbbbbb"}
	report := reportOf(t, v)
	if len(report.PromptOverrides) != 2 {
		t.Fatalf("prompt overrides = %v", report.PromptOverrides)
	}
	row := report.Reviewers[0]
	if row.FindingCount != 2 || len(row.Findings) != 1 || row.OverriddenCount != 1 ||
		row.Overridden[0] != (ReportOverridden{Key: left.ID, OverrideKey: "rv-aaaaaaaaaaaa", Match: MatchWords}) {
		t.Fatalf("row = %+v", row)
	}
}

func TestTagLine(t *testing.T) {
	plain := "- [P1] Title `a.go:1`\nBody text.\n"
	tagged := "- [P1] Title `a.go:1`\nBody text.\nTags: category=security api=net/http\n"
	unknown := "- [P1] Title `a.go:1`\nBody text.\nTags: category=vibes\n"
	prose := "- [P1] Title `a.go:1`\nBody text.\nTags: this is a sentence about tags\n"
	want := ParseFindings("r", plain, nil)[0]
	if want.Category != "" || want.API != "" || want.Message != "Body text." {
		t.Fatalf("plain = %+v", want)
	}
	got := ParseFindings("r", tagged, nil)[0]
	if got.ID != want.ID || got.Message != want.Message || got.Category != "security" || got.API != "net/http" {
		t.Fatalf("tagged = %+v", got)
	}
	if got := ParseFindings("r", unknown, nil)[0]; got.Category != "" || got.ID != want.ID {
		t.Fatalf("unknown = %+v", got)
	}
	if got := ParseFindings("r", prose, nil)[0]; !strings.Contains(got.Message, "sentence about tags") {
		t.Fatalf("prose = %+v", got)
	}
	if b, _ := json.Marshal(got); strings.Contains(string(b), "category") {
		t.Fatalf("the JSON report gains a field: %s", b)
	}
}

func TestTrimKeepsChecksAStandingOverrideConcerns(t *testing.T) {
	var checks []trackedCheck
	for i := range maxTrackedChecks + 5 {
		checks = append(checks, trackedCheck{CheckRef: CheckRef{ID: fmt.Sprint(i)}})
	}
	checks[0].Keys = []string{"rv-aaaaaaaaaaaa"}
	kept := trimTrackedChecks(checks, []FindingOverride{{ID: "rv-aaaaaaaaaaaa"}})
	if len(kept) != maxTrackedChecks || kept[0].ID != "0" || kept[1].ID != "6" {
		t.Fatalf("kept %d, first %s then %s", len(kept), kept[0].ID, kept[1].ID)
	}
}

func TestReportNamesTheTreeTheReviewersRead(t *testing.T) {
	v := Verdict{Status: StatusClean, Capture: Capture{Tree: strings.Repeat("a", 40), DiffTree: strings.Repeat("b", 40)},
		Reviewers: []Reviewer{{Name: "1-terra", Family: Terra, Status: StatusClean, Text: CleanReply}}}
	if got := reportOf(t, v).Tree; got != v.Capture.DiffTree {
		t.Fatalf("tree = %s", got)
	}
}

func TestReportKeysAreTheFindingsSent(t *testing.T) {
	var reply strings.Builder
	for i := range 150 {
		fmt.Fprintf(&reply, "- [P2] Finding %d `src/a.go:%d`\nBody.\n", i, i+1)
	}
	report := reportOf(t, Verdict{Status: StatusFindings, Reviewers: []Reviewer{{Name: "1-terra", Family: Terra, Status: StatusFindings, Text: reply.String()}}})
	if keys := report.Keys(); len(keys) != maxReportFindings {
		t.Fatalf("keys = %d", len(keys))
	}
}

func TestUnparsedOllamaReplyIsAnUnparsedRow(t *testing.T) {
	v := Verdict{Status: StatusFailed, Reviewers: []Reviewer{{Name: "1-ollama", Family: Ollama, Adapter: ollamaAdapter, Status: StatusFailed,
		Text: "Looks mostly fine, maybe check the loop.", Error: "the reviewer's reply was not a verdict"}}}
	row := reportOf(t, v).Reviewers[0]
	if row.ParseQuality != ParseUnparsed || row.FindingCount != 1 || len(row.Findings) != 0 || row.Status != StatusFailed {
		t.Fatalf("row = %+v", row)
	}
	body, _ := json.Marshal(row)
	if strings.Contains(string(body), "loop") {
		t.Fatalf("reply text sent: %s", body)
	}
}

func TestAPITagGetsTheCodeFilter(t *testing.T) {
	long := strings.Repeat("y", 50)
	reply := "- [P1] Leak `src/a.go:1`\nBody.\nTags: api=`" + long + "`\n"
	f := reportOf(t, Verdict{Status: StatusFindings, Reviewers: []Reviewer{{Name: "1-terra", Family: Terra, Status: StatusFindings, Text: reply}}}).Reviewers[0].Findings[0]
	if f.API != "" {
		t.Fatalf("api = %q", f.API)
	}
}

func TestBacktickedAPINameIsKept(t *testing.T) {
	reply := "- [P1] Leak `src/a.go:1`\nBody.\nTags: category=resource-leak api=`os.File`\n"
	f := reportOf(t, Verdict{Status: StatusFindings, Reviewers: []Reviewer{{Name: "1-terra", Family: Terra, Status: StatusFindings, Text: reply}}}).Reviewers[0].Findings[0]
	if f.API != "os.File" {
		t.Fatalf("api = %q", f.API)
	}
}

func TestStripperLeavesProseBetweenSpans(t *testing.T) {
	for in, want := range map[string]string{
		"`port` panics on any input that is not a valid `u16`":        "`port` panics on any input that is not a valid `u16`",
		"port` panics on any input that is not a valid and long `u16": "port` panics on any input that is not a valid and long `u16",
		"see `" + strings.Repeat("z", 50) + "` here":                  "see " + codeOmitted + " here",
		"Stray ` here, then `" + strings.Repeat("s", 50) + "` leaks":  "Stray ` here, then " + codeOmitted + " leaks",
		"two ``a`" + strings.Repeat("d", 50) + "`` spans":             "two " + codeOmitted + " spans",
		"Use `` oddly, see `" + strings.Repeat("q", 60) + "` here":    "Use `` oddly, see " + codeOmitted + " here",
		"padded `  " + strings.Repeat("p", 50) + "  ` code":           "padded " + codeOmitted + " code",
		"Use ``foo`" + strings.Repeat("r", 60) + "` end":              "Use ``foo" + codeOmitted + " end",
		"contains_index` accepts an index equal to the length":        "contains_index` accepts an index equal to the length",
	} {
		if got := reportText(in, maxTitleChars); got != want {
			t.Errorf("reportText(%q) = %q, want %q", in, got, want)
		}
	}
}

func TestReportCarriesUsageAndNeverTheLocalCost(t *testing.T) {
	reported, multiplier := 0.0421, 0.33
	used := Usage{Prompts: 2, Unreported: 1, InputTokens: 1200, CachedReadTokens: 90000, CachedWriteTokens: 4000,
		OutputTokens: 800, ReasoningTokens: 300, ReportedUSD: &reported, RequestMultiplier: &multiplier, Partial: true}
	v := Verdict{
		Status:  StatusClean,
		Capture: Capture{BaseTree: strings.Repeat("a", 40), Tree: strings.Repeat("b", 40)},
		Reviewers: []Reviewer{
			{Name: "1-sonnet", Family: Sonnet, Adapter: "claude", Status: StatusClean, Text: CleanReply,
				Usage: &used, Cost: &Cost{USD: 12.34, Source: CostConfigured, Price: "sonnet"}, Billing: BillingSubscription},
			{Name: "2-terra", Family: Terra, Adapter: "codex", Status: StatusFailed, Error: "never started"},
		},
	}
	report := reportOf(t, v)
	first := report.Reviewers[0]
	if first.Usage == nil || !reflect.DeepEqual(*first.Usage, used) || first.Billing != BillingSubscription {
		t.Fatalf("usage = %+v, billing = %q", first.Usage, first.Billing)
	}
	if second := report.Reviewers[1]; second.Usage != nil || second.Billing != "" {
		t.Fatalf("a reviewer that was never prompted = %+v", second)
	}
	body, _ := json.Marshal(report)
	// The service prices the tokens itself: the figure worked out here, and
	// the price it used, stay on this machine.
	for _, never := range []string{`"cost"`, "12.34", "configured", `"price"`} {
		if strings.Contains(string(body), never) {
			t.Fatalf("body holds %s: %s", never, body)
		}
	}
	for _, want := range []string{`"usage":{"prompts":2,"unreported":1,"inputTokens":1200,"cachedReadTokens":90000,"cachedWriteTokens":4000,"outputTokens":800,"reasoningTokens":300,"reportedUsd":0.0421,"requestMultiplier":0.33,"partial":true}`, `"billing":"subscription"`} {
		if !strings.Contains(string(body), want) {
			t.Fatalf("body lacks %s: %s", want, body)
		}
	}

	// A reused review ran no model, so it reports no usage.
	v.Reused, v.Reviewers = true, withoutUsage(v.Reviewers)
	if reused := reportOf(t, v).Reviewers[0]; reused.Usage != nil || reused.Billing != "" {
		t.Fatalf("reused = %+v", reused)
	}
}

func TestReportUsageIsCutToTheServiceBounds(t *testing.T) {
	huge, negative, fine := 20000.0, -1.0, 1.0
	cut := reportUsage(&Usage{Prompts: 5000, Unreported: 4000, InputTokens: maxReportTokens + 1, OutputTokens: 10,
		ReasoningTokens: 50, ReportedUSD: &huge, RequestMultiplier: &negative})
	if cut.Prompts != maxReportPrompts || cut.Unreported != maxReportPrompts || cut.InputTokens != maxReportTokens ||
		cut.ReasoningTokens != 10 || cut.ReportedUSD != nil || cut.RequestMultiplier != nil || !cut.Partial {
		t.Fatalf("cut = %+v", cut)
	}
	kept := reportUsage(&Usage{Prompts: 1, InputTokens: 7, OutputTokens: 3, ReportedUSD: &fine, RequestMultiplier: &fine})
	if kept.Partial || *kept.ReportedUSD != 1 || *kept.RequestMultiplier != 1 || kept.InputTokens != 7 {
		t.Fatalf("kept = %+v", kept)
	}
	if reportUsage(nil) != nil || reportUsage(&Usage{}) != nil {
		t.Fatal("a reviewer that was never prompted has no usage to send")
	}
}

func TestChangeKeyNamesABranchWithoutItsName(t *testing.T) {
	const workspace = "aaaaaaaa-0000-4000-8000-000000000001"
	key := ChangeKey(workspace, "dave/customer-acme-fix")
	if !regexp.MustCompile(`^[0-9a-f]{32}$`).MatchString(key) {
		t.Fatalf("key = %q", key)
	}
	// The service computes the same key from a pull request's head branch, to
	// count a branch's reviews with its pull request, and its tests hold this
	// value too (change_key in server/src/review_costs.rs of bifrost-service).
	// Changing how the key is made orphans every stored one.
	if key != "43097a7eae8380d9face830203dea54f" {
		t.Fatalf("key = %q, which the service would no longer match", key)
	}
	if key != ChangeKey(strings.ToUpper(workspace), "dave/customer-acme-fix") {
		t.Fatal("the same workspace and branch give the same key")
	}
	if key == ChangeKey(workspace, "dave/other") || key == ChangeKey("bbbbbbbb-0000-4000-8000-000000000002", "dave/customer-acme-fix") {
		t.Fatal("another branch, or the same branch in another workspace, is another change")
	}
	if ChangeKey(workspace, "") != "" || ChangeKey("", "main") != "" {
		t.Fatal("a detached HEAD, or no workspace, has no key")
	}
}

// TestReportSendsTheFailureKindNotTheError checks that a failed reviewer's
// row carries the kind it was given, and never the error text, which can
// quote the repository.
func TestReportSendsTheFailureKindNotTheError(t *testing.T) {
	v := Verdict{Status: StatusFailed, Capture: Capture{BaseTree: strings.Repeat("a", 40), Tree: strings.Repeat("b", 40)}, Reviewers: []Reviewer{
		{Name: "1-flash", Family: Flash, Adapter: "dsh", Status: StatusFailed, Error: "incomplete turn: secret_repo_text", FailureKind: FailureIncompleteTurn},
		{Name: "2-terra", Family: Terra, Status: StatusFailed, Error: "the reviewer made no progress for 5m0s"},
	}}
	report := reportOf(t, v)
	if report.Reviewers[0].FailureKind != FailureIncompleteTurn || report.Reviewers[1].FailureKind != FailureInactivity {
		t.Fatalf("rows = %+v", report.Reviewers)
	}
	body, _ := json.Marshal(report)
	if !strings.Contains(string(body), `"failureKind":"incomplete_turn"`) || strings.Contains(string(body), "secret_repo_text") {
		t.Fatalf("body = %s", body)
	}
}
