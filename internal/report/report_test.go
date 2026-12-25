package report

import (
	"bytes"
	"encoding/json"
	"fmt"
	"io"
	"reflect"
	"slices"
	"sort"
	"strings"
	"testing"
	"time"

	"github.com/BrokkAi/slopcop/internal/gitx"
	"github.com/BrokkAi/slopcop/internal/review"
	"github.com/BrokkAi/slopcop/internal/service"
)

const baseCommit = "0123456789abcdef0123456789abcdef01234567"

func line(value int) *int { return &value }

func finding(path string, at int, severity, policy string) service.Finding {
	return service.Finding{
		PolicyID:  policy,
		Severity:  severity,
		Certainty: "definite",
		Path:      path,
		StartLine: line(at),
		EndLine:   line(at),
		Title:     policy + " title",
		New:       true,
	}
}

func existing(path string, at int, severity, policy string) service.Finding {
	found := finding(path, at, severity, policy)
	found.New = false
	return found
}

func sampleFindings() []service.Finding {
	note := finding("new file.py", 1, "info", "bifrost.maintainability.complexity")
	return []service.Finding{
		finding("cli.py", 2, "warning", "bifrost.correctness.dynamic-evaluation"),
		finding("cli.py", 5, "warning", "bifrost.correctness.dynamic-evaluation"),
		note,
	}
}

// response builds a completed check over a change touching three files.
func response(status, failOn string, findings []service.Finding) service.Response {
	fresh := 0
	for _, finding := range findings {
		if finding.New {
			fresh++
		}
	}
	return service.Response{
		Status:     status,
		BaseCommit: baseCommit,
		Applied:    true,
		Summary: service.Summary{
			Files:               3,
			Findings:            len(findings),
			NewFindings:         fresh,
			ExistingFindings:    len(findings) - fresh,
			IncompletePolicyIDs: []string{},
			FailOn:              failOn,
		},
		Findings:   findings,
		Incomplete: []service.IncompletePolicy{},
	}
}

// mixed holds one new finding among findings that were already in the code.
func mixed() service.Response {
	return response(service.StatusFindings, "finding", []service.Finding{
		existing("server/domain.rs", 12, "error", "acme.unwrap"),
		finding("server/domain.rs", 703, "warning", "bifrost.performance.regex-compile-in-loop"),
		existing("server/domain.rs", 910, "warning", "acme.guard"),
		existing("server/main.rs", 4, "note", "acme.length"),
	})
}

func failed() service.Response {
	failure := response(service.StatusIncomplete, "finding", []service.Finding{})
	failure.Applied = false
	failure.Summary.IncompletePolicies = 1
	failure.Failure = "The analysis could not be completed."
	return failure
}

func withIncomplete(r service.Response, total int, policies ...service.IncompletePolicy) service.Response {
	r.Status = service.StatusIncomplete
	r.Incomplete = policies
	r.Summary.IncompletePolicies = total
	r.Summary.IncompletePolicyIDs = nil
	for _, policy := range policies {
		r.Summary.IncompletePolicyIDs = append(r.Summary.IncompletePolicyIDs, policy.PolicyID)
	}
	return r
}

func render(t *testing.T, r service.Response, format string) string {
	t.Helper()
	return renderWith(t, r, format, Options{})
}

func renderWith(t *testing.T, r service.Response, format string, options Options) string {
	t.Helper()
	var out bytes.Buffer
	if err := Write(&out, r, format, options); err != nil {
		t.Fatalf("Write: %v", err)
	}
	return out.String()
}

func TestHumanListsEachFindingThenTheSummary(t *testing.T) {
	got := render(t, response(service.StatusFindings, "finding", sampleFindings()), FormatHuman)
	want := "New findings\n" +
		"  [warning] bifrost.correctness.dynamic-evaluation: bifrost.correctness.dynamic-evaluation title\n" +
		"    Location: cli.py:2\n" +
		"    Certainty: definite\n" +
		"\n" +
		"  [warning] bifrost.correctness.dynamic-evaluation: bifrost.correctness.dynamic-evaluation title\n" +
		"    Location: cli.py:5\n" +
		"    Certainty: definite\n" +
		"\n" +
		"Notes\n" +
		"  [info] bifrost.maintainability.complexity: bifrost.maintainability.complexity title\n" +
		"    Location: new file.py:1\n" +
		"    Certainty: definite\n" +
		"\n" +
		"2 new findings across 1 file(s); 1 note: bifrost.maintainability.complexity title | Analysis complete\n"
	if got != want {
		t.Errorf("the file count is files with findings, not changed files:\n%s", got)
	}

	clean := render(t, response(service.StatusClean, "finding", []service.Finding{}), FormatHuman)
	if clean != "No new findings | Analysis complete\n" {
		t.Errorf("clean = %q", clean)
	}

	unlocated := finding("cli.py", 1, "warning", "p")
	unlocated.StartLine = nil
	unlocated.Title = "evil\x1b[2J‮title\nnext"
	got = render(t, response(service.StatusFindings, "finding", []service.Finding{unlocated}), FormatHuman)
	if !strings.Contains(got, "    Location: cli.py\n") {
		t.Errorf("unlocated = %q", got)
	}
	if !strings.Contains(got, "[warning] p: evil�[2J�title�next\n") {
		t.Errorf("control characters reached the terminal: %q", got)
	}
	if !strings.HasSuffix(got, "\n1 new finding across 1 file(s) | Analysis complete\n") {
		t.Errorf("summary = %q", got)
	}
}

func TestHumanListsNewFindingsAndCountsTheRest(t *testing.T) {
	got := render(t, mixed(), FormatHuman)
	want := "New findings\n" +
		"  [warning] bifrost.performance.regex-compile-in-loop: bifrost.performance.regex-compile-in-loop title\n" +
		"    Location: server/domain.rs:703\n" +
		"    Certainty: definite\n" +
		"\n" +
		"1 new finding across 1 file(s); 3 already in the code | Analysis complete\n"
	if got != want {
		t.Errorf("default = %q", got)
	}

	got = renderWith(t, mixed(), FormatHuman, Options{ShowExisting: true})
	for _, want := range []string{
		"New findings\n  [warning] bifrost.performance.regex-compile-in-loop",
		"Already in the code (never fail the check)\n  [error] acme.unwrap",
		"    Location: server/main.rs:4\n",
		"\n1 new finding across 1 file(s); 3 already in the code | Analysis complete\n",
	} {
		if !strings.Contains(got, want) {
			t.Errorf("show existing = %q, want %q", got, want)
		}
	}
	if strings.Index(got, "acme.unwrap") < strings.Index(got, "regex-compile-in-loop") {
		t.Errorf("new findings come first: %q", got)
	}

	onlyExisting := response(service.StatusClean, "finding", []service.Finding{existing("a.go", 1, "error", "p")})
	if got := render(t, onlyExisting, FormatHuman); got != "No new findings; 1 already in the code | Analysis complete\n" {
		t.Errorf("only existing = %q", got)
	}

	// The service lists only new findings and counts the rest in the summary;
	// the summary line still says how many were already there.
	counted := response(service.StatusFindings, "finding", []service.Finding{
		finding("server/domain.rs", 703, "warning", "bifrost.performance.regex-compile-in-loop"),
	})
	counted.Summary.ExistingFindings = 72
	if got := render(t, counted, FormatHuman); !strings.HasSuffix(got, "\n1 new finding across 1 file(s); 72 already in the code | Analysis complete\n") {
		t.Errorf("counted existing = %q", got)
	}
}

func TestHumanSaysWhyTheAnalysisDidNotComplete(t *testing.T) {
	got := render(t, failed(), FormatHuman)
	if got != "No new findings | Analysis did not complete: The analysis could not be completed.\n" {
		t.Errorf("failed = %q", got)
	}

	partial := withIncomplete(
		response(service.StatusFindings, "finding", []service.Finding{finding("cli.py", 2, "warning", "p")}),
		3,
		service.IncompletePolicy{PolicyID: "a.first", Reason: "timed_out"},
		service.IncompletePolicy{PolicyID: "evil\x1b[2J", Reason: "base_comparison_failed"},
		service.IncompletePolicy{PolicyID: "z.last", Reason: "unsupported", Detail: "type=taint_evaluation\x1b[2J"},
	)
	got = render(t, partial, FormatHuman)
	want := "| Analysis incomplete: 3 check(s) did not complete\n" +
		"Incomplete: a.first (timed_out), evil�[2J (base_comparison_failed), z.last (unsupported: type=taint_evaluation�[2J)\n"
	if !strings.HasSuffix(got, want) {
		t.Errorf("incomplete = %q", got)
	}
	var document map[string]any
	if err := json.Unmarshal([]byte(render(t, partial, FormatJSON)), &document); err != nil {
		t.Fatalf("json: %v", err)
	}
	incomplete := document["incomplete"].([]any)
	if first := incomplete[0].(map[string]any); first["detail"] != nil {
		t.Errorf("a check without a detail = %v", first)
	}
	if last := incomplete[2].(map[string]any); last["detail"] != "type=taint_evaluation\x1b[2J" {
		t.Errorf("json detail = %v", last)
	}

	many := withIncomplete(
		response(service.StatusClean, "finding", []service.Finding{}),
		60,
		service.IncompletePolicy{PolicyID: "acme.p00", Reason: "timed_out"},
	)
	got = render(t, many, FormatHuman)
	if !strings.HasSuffix(got, "Incomplete: acme.p00 (timed_out), and 59 more\n") {
		t.Errorf("unnamed checks = %q", got)
	}
}

func TestOmittedFindingsAreSaidInEveryFormat(t *testing.T) {
	cut := response(service.StatusFindings, "warning", sampleFindings())
	cut.Summary.OmittedFindings = 45
	notice := "45 more new finding(s) were not reported because the change has more than " +
		"a check may report; the most severe are listed"

	got := render(t, cut, FormatHuman)
	want := "\n2 new findings across 1 file(s); 1 note: bifrost.maintainability.complexity title; +45 not reported | Analysis complete\n" +
		"Omitted: " + notice + ".\n"
	if !strings.HasSuffix(got, want) {
		t.Errorf("human = %q", got)
	}

	var document map[string]any
	if err := json.Unmarshal([]byte(render(t, cut, FormatJSON)), &document); err != nil {
		t.Fatalf("json: %v", err)
	}
	summary := document["summary"].(map[string]any)
	if summary["omittedFindings"] != float64(45) || document["status"] != "findings" {
		t.Errorf("json = %v", document)
	}

	var log map[string]any
	if err := json.Unmarshal([]byte(render(t, cut, FormatSARIF)), &log); err != nil {
		t.Fatalf("sarif: %v", err)
	}
	invocation := log["runs"].([]any)[0].(map[string]any)["invocations"].([]any)[0].(map[string]any)
	if invocation["executionSuccessful"] != true {
		t.Errorf("invocation = %v", invocation)
	}
	wantNotifications := []any{map[string]any{
		"level":      "note",
		"message":    map[string]any{"text": notice},
		"properties": map[string]any{"slopcop.omittedFindings": float64(45)},
	}}
	if !reflect.DeepEqual(invocation["toolExecutionNotifications"], wantNotifications) {
		t.Errorf("notifications = %v", invocation["toolExecutionNotifications"])
	}

	if strings.Contains(render(t, response(service.StatusFindings, "warning", sampleFindings()), FormatHuman), "not reported") {
		t.Error("a whole report said findings were left out")
	}
}

// lessCertainFindings is 0 under --certainty all, and every format must still
// carry it then, so a consumer can tell the filter took effect. A service from
// before the field omits it, and no format may claim 0 for that.
func TestLessCertainFindingsSurviveZeroAndAbsence(t *testing.T) {
	cases := []struct {
		name  string
		sent  string
		want  any
		human string
	}{
		{"all", `"lessCertainFindings": 0,`, float64(0), "No new findings | Analysis complete\n"},
		{"definite", `"lessCertainFindings": 2,`, float64(2),
			"No new findings; 2 less certain not shown (--certainty all) | Analysis complete\n"},
		{"older service", ``, nil, "No new findings | Analysis complete\n"},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			var decoded service.Response
			body := `{"status": "clean", "baseCommit": "` + baseCommit + `", "applied": true,
				"summary": {"files": 1, "findings": 0, "newFindings": 0, ` + tc.sent + ` "incompletePolicies": 0, "failOn": "finding"},
				"findings": [], "incomplete": []}`
			if err := json.Unmarshal([]byte(body), &decoded); err != nil {
				t.Fatal(err)
			}

			if got := render(t, decoded, FormatHuman); got != tc.human {
				t.Errorf("human = %q, want %q", got, tc.human)
			}

			var document map[string]any
			if err := json.Unmarshal([]byte(render(t, decoded, FormatJSON)), &document); err != nil {
				t.Fatalf("json: %v", err)
			}
			got, present := document["summary"].(map[string]any)["lessCertainFindings"]
			if present != (tc.want != nil) || got != tc.want {
				t.Errorf("json lessCertainFindings = %v (present %v), want %v", got, present, tc.want)
			}

			var log map[string]any
			if err := json.Unmarshal([]byte(render(t, decoded, FormatSARIF)), &log); err != nil {
				t.Fatalf("sarif: %v", err)
			}
			properties := log["runs"].([]any)[0].(map[string]any)["properties"].(map[string]any)
			got, present = properties["slopcop.lessCertainFindings"]
			if present != (tc.want != nil) || got != tc.want {
				t.Errorf("sarif slopcop.lessCertainFindings = %v (present %v), want %v", got, present, tc.want)
			}
		})
	}
}

func TestJSONIsTheStructuredReport(t *testing.T) {
	got := render(t, response(service.StatusClean, "error", sampleFindings()), FormatJSON)
	if !strings.HasSuffix(got, "}\n") || !strings.Contains(got, "\n  \"status\"") {
		t.Errorf("not pretty printed: %q", got)
	}
	var document map[string]any
	if err := json.Unmarshal([]byte(got), &document); err != nil {
		t.Fatalf("json: %v", err)
	}
	var keys []string
	for key := range document {
		keys = append(keys, key)
	}
	sort.Strings(keys)
	if want := []string{"approved", "baseCommit", "findings", "incomplete", "inconclusive", "status", "summary"}; !reflect.DeepEqual(keys, want) {
		t.Errorf("keys = %v, want %v", keys, want)
	}
	wantSummary := map[string]any{
		"files":                 float64(3),
		"findings":              float64(3),
		"newFindings":           float64(3),
		"existingFindings":      float64(0),
		"incompletePolicies":    float64(0),
		"incompletePolicyIds":   []any{},
		"inconclusive":          float64(0),
		"inconclusiveElsewhere": float64(0),
		"omittedFindings":       float64(0),
		"remappedIgnores":       float64(0),
		"failOn":                "error",
	}
	if !reflect.DeepEqual(document["summary"], wantSummary) {
		t.Errorf("summary = %v", document["summary"])
	}
	wantFinding := map[string]any{
		"policyId":  "bifrost.maintainability.complexity",
		"severity":  "info",
		"certainty": "definite",
		"path":      "new file.py",
		"startLine": float64(1),
		"endLine":   float64(1),
		"title":     "bifrost.maintainability.complexity title",
		"new":       true,
	}
	if findings := document["findings"].([]any); len(findings) != 3 || !reflect.DeepEqual(findings[2], wantFinding) {
		t.Errorf("findings = %v", document["findings"])
	}

	if err := json.Unmarshal([]byte(render(t, failed(), FormatJSON)), &document); err != nil {
		t.Fatalf("json: %v", err)
	}
	if document["status"] != "incomplete" || document["failure"] != "The analysis could not be completed." {
		t.Errorf("failed = %v", document)
	}
	if findings, ok := document["findings"].([]any); !ok || len(findings) != 0 {
		t.Errorf("failed findings = %v", document["findings"])
	}
}

func TestJSONSaysTheCertaintyTheCheckRanWith(t *testing.T) {
	var document map[string]any
	got := renderWith(t, response(service.StatusClean, "error", sampleFindings()), FormatJSON, Options{Certainty: "all"})
	if err := json.Unmarshal([]byte(got), &document); err != nil {
		t.Fatalf("json: %v", err)
	}
	if document["certainty"] != "all" {
		t.Errorf("certainty = %v", document["certainty"])
	}
}

// The GitHub Action reads the service from its own report with sed, which
// matches this exact line: a top-level key, indented two spaces.
func TestJSONSaysTheServiceOnItsOwnLine(t *testing.T) {
	got := renderWith(t, response(service.StatusClean, "error", sampleFindings()), FormatJSON, Options{Service: "https://staging.test/api"})
	if !strings.Contains(got, "\n  \"service\": \"https://staging.test/api\",\n") {
		t.Errorf("json = %s", got)
	}
	if got := render(t, response(service.StatusClean, "error", nil), FormatJSON); strings.Contains(got, "\"service\"") {
		t.Errorf("a report with no service names one: %s", got)
	}
}

func TestJSONListsNewFindingsAndCountsTheSplit(t *testing.T) {
	decode := func(options Options) (map[string]any, []any) {
		var document map[string]any
		if err := json.Unmarshal([]byte(renderWith(t, mixed(), FormatJSON, options)), &document); err != nil {
			t.Fatalf("json: %v", err)
		}
		return document, document["findings"].([]any)
	}
	document, findings := decode(Options{})
	summary := document["summary"].(map[string]any)
	if summary["findings"] != float64(4) || summary["newFindings"] != float64(1) || summary["existingFindings"] != float64(3) {
		t.Errorf("summary = %v", summary)
	}
	if len(findings) != 1 || findings[0].(map[string]any)["new"] != true {
		t.Errorf("default findings = %v", findings)
	}
	_, findings = decode(Options{ShowExisting: true})
	var marks []any
	for _, finding := range findings {
		marks = append(marks, finding.(map[string]any)["new"])
	}
	if !reflect.DeepEqual(marks, []any{true, false, false, false}) {
		t.Errorf("new findings first, then the existing ones: %v", marks)
	}
}

func TestPendingIsAParseableReport(t *testing.T) {
	pending := service.Pending{RetryAfter: 5, Message: "The check is still running.", Remedy: "Run the same check again."}
	write := func(format string) string {
		var out bytes.Buffer
		if err := WritePending(&out, pending, format, Options{}); err != nil {
			t.Fatalf("WritePending(%s): %v", format, err)
		}
		return out.String()
	}
	if got := write(FormatHuman); got != "" {
		t.Errorf("human pending writes stdout: %q", got)
	}
	var document map[string]any
	if err := json.Unmarshal([]byte(write(FormatJSON)), &document); err != nil {
		t.Fatalf("json: %v", err)
	}
	want := map[string]any{
		"status":     "pending",
		"approved":   false,
		"retryAfter": float64(5),
		"message":    "The check is still running.",
		"remedy":     "Run the same check again.",
	}
	if !reflect.DeepEqual(document, want) {
		t.Errorf("json = %v", document)
	}
	var log map[string]any
	if err := json.Unmarshal([]byte(write(FormatSARIF)), &log); err != nil {
		t.Fatalf("sarif: %v", err)
	}
	run := log["runs"].([]any)[0].(map[string]any)
	if run["properties"].(map[string]any)["slopcop.status"] != "pending" || len(run["results"].([]any)) != 0 {
		t.Errorf("run = %v", run)
	}
	invocation := run["invocations"].([]any)[0].(map[string]any)
	notification := invocation["toolExecutionNotifications"].([]any)[0].(map[string]any)
	if invocation["executionSuccessful"] != false ||
		notification["descriptor"].(map[string]any)["id"] != "slopcop.pending" ||
		notification["properties"].(map[string]any)["slopcop.retryAfter"] != float64(5) {
		t.Errorf("invocation = %v", invocation)
	}
	if err := WritePending(&bytes.Buffer{}, pending, "xml", Options{}); err == nil {
		t.Error("expected an error for an unknown format")
	}
}

func TestSkippedIsNeverMistakenForACleanCheck(t *testing.T) {
	skipped := Skipped{
		Code:       "repository_not_enabled",
		State:      "not_added",
		Repository: "Acme/widgets",
		Message:    "Acme/widgets is not enabled in your SlopCop workspace, so nothing was checked.",
	}
	write := func(format string) string {
		var out bytes.Buffer
		if err := WriteSkipped(&out, skipped, format, Options{}); err != nil {
			t.Fatalf("WriteSkipped(%s): %v", format, err)
		}
		return out.String()
	}
	if got := write(FormatHuman); got != "" {
		t.Errorf("human skip writes stdout: %q", got)
	}
	var document map[string]any
	if err := json.Unmarshal([]byte(write(FormatJSON)), &document); err != nil {
		t.Fatalf("json: %v", err)
	}
	want := map[string]any{
		"status":     "skipped",
		"approved":   false,
		"code":       "repository_not_enabled",
		"state":      "not_added",
		"repository": "Acme/widgets",
		"message":    skipped.Message,
	}
	if !reflect.DeepEqual(document, want) {
		t.Errorf("json = %v", document)
	}
	var log map[string]any
	if err := json.Unmarshal([]byte(write(FormatSARIF)), &log); err != nil {
		t.Fatalf("sarif: %v", err)
	}
	run := log["runs"].([]any)[0].(map[string]any)
	if run["properties"].(map[string]any)["slopcop.status"] != "skipped" || len(run["results"].([]any)) != 0 {
		t.Errorf("run = %v", run)
	}
	invocation := run["invocations"].([]any)[0].(map[string]any)
	notification := invocation["toolExecutionNotifications"].([]any)[0].(map[string]any)
	if invocation["executionSuccessful"] != false ||
		notification["descriptor"].(map[string]any)["id"] != "repository_not_enabled" ||
		notification["properties"].(map[string]any)["slopcop.state"] != "not_added" {
		t.Errorf("invocation = %v", invocation)
	}
}

func TestFailureIsAParseableReport(t *testing.T) {
	failure := &service.Error{StatusCode: 402, Body: service.ErrorBody{
		Code:     "insufficient_credits",
		Message:  "The workspace is out of credits.",
		Remedy:   "Add credits, then retry.",
		TopUpURL: "https://slopcop.com/credits",
	}}
	write := func(format string) string {
		var out bytes.Buffer
		if err := WriteFailure(&out, failure, format, Options{}); err != nil {
			t.Fatalf("WriteFailure(%s): %v", format, err)
		}
		return out.String()
	}
	if got := write(FormatHuman); got != "" {
		t.Errorf("human failure writes stdout: %q", got)
	}
	var document map[string]any
	if err := json.Unmarshal([]byte(write(FormatJSON)), &document); err != nil {
		t.Fatalf("json: %v", err)
	}
	want := map[string]any{
		"status":    "failed",
		"approved":  false,
		"code":      "insufficient_credits",
		"message":   "The workspace is out of credits.",
		"remedy":    "Add credits, then retry.",
		"retryable": false,
		"topUpUrl":  "https://slopcop.com/credits",
	}
	if !reflect.DeepEqual(document, want) {
		t.Errorf("json = %v", document)
	}
	var log map[string]any
	if err := json.Unmarshal([]byte(write(FormatSARIF)), &log); err != nil {
		t.Fatalf("sarif: %v", err)
	}
	run := log["runs"].([]any)[0].(map[string]any)
	if run["properties"].(map[string]any)["slopcop.status"] != "failed" || len(run["results"].([]any)) != 0 {
		t.Errorf("run = %v", run)
	}
	invocation := run["invocations"].([]any)[0].(map[string]any)
	notification := invocation["toolExecutionNotifications"].([]any)[0].(map[string]any)
	if invocation["executionSuccessful"] != false || notification["level"] != "error" ||
		notification["descriptor"].(map[string]any)["id"] != "insufficient_credits" {
		t.Errorf("invocation = %v", invocation)
	}
	if err := WriteFailure(&bytes.Buffer{}, failure, "xml", Options{}); err == nil {
		t.Error("expected an error for an unknown format")
	}
}

func TestOmittedFilesReachEveryReportShape(t *testing.T) {
	omitted := []OmittedFile{
		{Path: "large.py", Bytes: 7, Reason: "exceeds the upload limit"},
		{Path: "vendor/huge.json", Bytes: 5, Reason: "exceeds the local review limit"},
	}
	wantOmitted := []any{
		map[string]any{"path": "large.py", "bytes": float64(7), "reason": "exceeds the upload limit"},
		map[string]any{"path": "vendor/huge.json", "bytes": float64(5), "reason": "exceeds the local review limit"},
	}
	options := Options{OmittedFiles: omitted, Review: &review.Verdict{Status: review.StatusClean}}
	failure := &service.Error{StatusCode: 402, Body: service.ErrorBody{
		Code: "insufficient_credits", Message: "The workspace is out of credits.", Remedy: "Add credits, then retry.",
	}}
	writers := []struct {
		name   string
		status string
		write  func(io.Writer, string, Options) error
	}{
		{
			name:   "normal",
			status: service.StatusFindings,
			write: func(w io.Writer, format string, options Options) error {
				return Write(w, response(service.StatusFindings, "finding", sampleFindings()), format, options)
			},
		},
		{
			name:   "pending",
			status: service.StatusPending,
			write: func(w io.Writer, format string, options Options) error {
				return WritePending(w, service.Pending{RetryAfter: 5, Message: "Still running."}, format, options)
			},
		},
		{
			name:   "skipped",
			status: "skipped",
			write: func(w io.Writer, format string, options Options) error {
				return WriteSkipped(w, Skipped{Code: "repository_not_enabled", State: "not_added", Message: "Nothing was checked."}, format, options)
			},
		},
		{
			name:   "failure",
			status: service.StatusFailed,
			write: func(w io.Writer, format string, options Options) error {
				return WriteFailure(w, failure, format, options)
			},
		},
		{
			name:   "ai",
			status: "clean",
			write: func(w io.Writer, format string, options Options) error {
				return WriteAI(w, format, options)
			},
		},
	}

	for _, tc := range writers {
		t.Run(tc.name, func(t *testing.T) {
			var document map[string]any
			var out bytes.Buffer
			if err := tc.write(&out, FormatJSON, options); err != nil {
				t.Fatalf("json: %v", err)
			}
			if err := json.Unmarshal(out.Bytes(), &document); err != nil {
				t.Fatalf("json: %v", err)
			}
			if !reflect.DeepEqual(document["omittedFiles"], wantOmitted) {
				t.Errorf("json omittedFiles = %v", document["omittedFiles"])
			}
			if document["status"] != tc.status || document["approved"] != false {
				t.Errorf("omissions changed result status or approval: %v", document)
			}

			out.Reset()
			if err := tc.write(&out, FormatSARIF, options); err != nil {
				t.Fatalf("sarif: %v", err)
			}
			var log map[string]any
			if err := json.Unmarshal(out.Bytes(), &log); err != nil {
				t.Fatalf("sarif: %v", err)
			}
			runs := log["runs"].([]any)
			for index, rawRun := range runs {
				properties := rawRun.(map[string]any)["properties"].(map[string]any)
				if !reflect.DeepEqual(properties["slopcop.omittedFiles"], wantOmitted) {
					t.Errorf("sarif run %d omittedFiles = %v", index, properties["slopcop.omittedFiles"])
				}
				if index == 0 && properties["slopcop.status"] != tc.status {
					t.Errorf("omissions changed SARIF status: %v", properties)
				}
			}

			out.Reset()
			if err := tc.write(&out, FormatHuman, options); err != nil {
				t.Fatalf("human: %v", err)
			}
			for _, want := range []string{
				"Files omitted from both hosted upload and local review due to size: 2 file(s), 12 bytes total.",
				"Their contents were not analyzed.",
				"large.py (7 bytes): exceeds the upload limit",
				"vendor/huge.json (5 bytes): exceeds the local review limit",
			} {
				if !strings.Contains(out.String(), want) {
					t.Errorf("human report missing %q: %s", want, out.String())
				}
			}

			out.Reset()
			if err := tc.write(&out, FormatHuman, Options{OmittedFiles: omitted, Verbose: true}); err != nil {
				t.Fatalf("verbose human: %v", err)
			}
			for _, want := range []string{
				"large.py (7 bytes): exceeds the upload limit",
				"vendor/huge.json (5 bytes): exceeds the local review limit",
			} {
				if !strings.Contains(out.String(), want) {
					t.Errorf("verbose human report missing %q: %s", want, out.String())
				}
			}
		})
	}
}

func TestSARIFIsAValid210Log(t *testing.T) {
	findings := sampleFindings()
	unrated := finding("lib/util.py", 7, "unrated", "acme.custom")
	unrated.EndLine = nil
	unlocated := finding("lib/util.py", 1, "error", "acme.custom")
	unlocated.StartLine, unlocated.EndLine = nil, nil
	findings = append(findings, unrated, unlocated)

	var log map[string]any
	if err := json.Unmarshal([]byte(render(t, response(service.StatusClean, "never", findings), FormatSARIF)), &log); err != nil {
		t.Fatalf("sarif: %v", err)
	}
	if log["version"] != "2.1.0" || !strings.HasSuffix(log["$schema"].(string), "sarif-schema-2.1.0.json") {
		t.Fatalf("log = %v", log)
	}
	runs := log["runs"].([]any)
	if len(runs) != 1 {
		t.Fatalf("runs = %v", runs)
	}
	run := runs[0].(map[string]any)
	driver := run["tool"].(map[string]any)["driver"].(map[string]any)
	if driver["name"] != "SlopCop" {
		t.Errorf("driver = %v", driver)
	}
	var rules []string
	for _, rule := range driver["rules"].([]any) {
		rules = append(rules, rule.(map[string]any)["id"].(string))
	}
	wantRules := []string{
		"acme.custom",
		"bifrost.correctness.dynamic-evaluation",
		"bifrost.maintainability.complexity",
	}
	if !reflect.DeepEqual(rules, wantRules) {
		t.Errorf("rules = %v", rules)
	}

	results := run["results"].([]any)
	if len(results) != 5 {
		t.Fatalf("results = %d", len(results))
	}
	at := func(uri string, startLine float64) map[string]any {
		for _, raw := range results {
			result := raw.(map[string]any)
			physical := result["locations"].([]any)[0].(map[string]any)["physicalLocation"].(map[string]any)
			if physical["artifactLocation"].(map[string]any)["uri"] != uri {
				continue
			}
			region, _ := physical["region"].(map[string]any)
			if (region == nil && startLine == 0) || (region != nil && region["startLine"] == startLine) {
				return result
			}
		}
		t.Fatalf("no result at %s:%v", uri, startLine)
		return nil
	}
	for _, raw := range results {
		result := raw.(map[string]any)
		if rules[int(result["ruleIndex"].(float64))] != result["ruleId"] {
			t.Errorf("ruleIndex does not point at the rule: %v", result)
		}
		if result["baselineState"] != "new" {
			t.Errorf("every listed finding is new: %v", result)
		}
	}
	first := at("cli.py", 2)
	if first["ruleId"] != "bifrost.correctness.dynamic-evaluation" || first["level"] != "warning" {
		t.Errorf("first = %v", first)
	}
	wantPhysical := map[string]any{
		"artifactLocation": map[string]any{"uri": "cli.py", "uriBaseId": "SRCROOT"},
		"region":           map[string]any{"startLine": float64(2), "endLine": float64(2)},
	}
	if physical := first["locations"].([]any)[0].(map[string]any)["physicalLocation"]; !reflect.DeepEqual(physical, wantPhysical) {
		t.Errorf("physical = %v", physical)
	}
	if level := at("new%20file.py", 1)["level"]; level != "note" {
		t.Errorf("note level = %v", level)
	}
	unratedResult := at("lib/util.py", 7)
	region := unratedResult["locations"].([]any)[0].(map[string]any)["physicalLocation"].(map[string]any)["region"].(map[string]any)
	if unratedResult["level"] != "none" || region["endLine"] != nil {
		t.Errorf("unrated = %v", unratedResult)
	}
	if level := at("lib/util.py", 0)["level"]; level != "error" {
		t.Errorf("unlocated level = %v", level)
	}

	invocation := run["invocations"].([]any)[0].(map[string]any)
	if invocation["executionSuccessful"] != true || invocation["toolExecutionNotifications"] != nil {
		t.Errorf("invocation = %v", invocation)
	}
	properties := run["properties"].(map[string]any)
	if properties["slopcop.status"] != "clean" || properties["slopcop.failOn"] != "never" ||
		properties["slopcop.baseCommit"] != baseCommit ||
		properties["slopcop.newFindings"] != float64(5) || properties["slopcop.existingFindings"] != float64(0) {
		t.Errorf("properties = %v", properties)
	}
}

func TestSARIFMarksTheBaselineState(t *testing.T) {
	states := func(options Options) []any {
		var log map[string]any
		if err := json.Unmarshal([]byte(renderWith(t, mixed(), FormatSARIF, options)), &log); err != nil {
			t.Fatalf("sarif: %v", err)
		}
		var out []any
		for _, result := range log["runs"].([]any)[0].(map[string]any)["results"].([]any) {
			out = append(out, result.(map[string]any)["baselineState"])
		}
		return out
	}
	if got := states(Options{}); !reflect.DeepEqual(got, []any{"new"}) {
		t.Errorf("default = %v", got)
	}
	if got := states(Options{ShowExisting: true}); !reflect.DeepEqual(got, []any{"new", "unchanged", "unchanged", "unchanged"}) {
		t.Errorf("show existing = %v", got)
	}

	// New findings answer `findings` even when a check did not complete,
	// and the execution still reads as unsuccessful.
	partial := withIncomplete(mixed(), 1, service.IncompletePolicy{PolicyID: "acme.slow", Reason: "inconclusive"})
	partial.Status = service.StatusFindings
	var log map[string]any
	if err := json.Unmarshal([]byte(render(t, partial, FormatSARIF)), &log); err != nil {
		t.Fatalf("sarif: %v", err)
	}
	invocation := log["runs"].([]any)[0].(map[string]any)["invocations"].([]any)[0].(map[string]any)
	if invocation["executionSuccessful"] != false {
		t.Errorf("invocation = %v", invocation)
	}
}

func TestSARIFSaysWhatDidNotComplete(t *testing.T) {
	partial := withIncomplete(
		response(service.StatusClean, "finding", []service.Finding{}),
		1,
		service.IncompletePolicy{PolicyID: "acme.slow", Reason: "timed_out"},
	)
	unsupported := withIncomplete(
		response(service.StatusClean, "finding", []service.Finding{}),
		1,
		service.IncompletePolicy{PolicyID: "acme.taint", Reason: "unsupported", Detail: "type=taint_evaluation"},
	)
	cases := []struct {
		name     string
		response service.Response
		want     []any
	}{
		{"incomplete", partial, []any{
			map[string]any{
				"level":   "warning",
				"message": map[string]any{"text": "Analysis incomplete: 1 check(s) did not complete"},
			},
			map[string]any{
				"level":      "warning",
				"message":    map[string]any{"text": "acme.slow did not complete (timed_out)"},
				"descriptor": map[string]any{"id": "acme.slow"},
				"properties": map[string]any{"slopcop.reason": "timed_out"},
			},
		}},
		{"unsupported", unsupported, []any{
			map[string]any{
				"level":   "warning",
				"message": map[string]any{"text": "Analysis incomplete: 1 check(s) did not complete"},
			},
			map[string]any{
				"level":      "warning",
				"message":    map[string]any{"text": "acme.taint did not complete (unsupported: type=taint_evaluation)"},
				"descriptor": map[string]any{"id": "acme.taint"},
				"properties": map[string]any{"slopcop.reason": "unsupported", "slopcop.detail": "type=taint_evaluation"},
			},
		}},
		{"failed", failed(), []any{
			map[string]any{
				"level":   "error",
				"message": map[string]any{"text": "Analysis did not complete: The analysis could not be completed."},
			},
		}},
	}
	for _, tc := range cases {
		var log map[string]any
		if err := json.Unmarshal([]byte(render(t, tc.response, FormatSARIF)), &log); err != nil {
			t.Fatalf("%s: %v", tc.name, err)
		}
		run := log["runs"].([]any)[0].(map[string]any)
		invocation := run["invocations"].([]any)[0].(map[string]any)
		if invocation["executionSuccessful"] != false {
			t.Errorf("%s: invocation = %v", tc.name, invocation)
		}
		if !reflect.DeepEqual(invocation["toolExecutionNotifications"], tc.want) {
			t.Errorf("%s: notifications = %v", tc.name, invocation["toolExecutionNotifications"])
		}
		if results := run["results"].([]any); len(results) != 0 {
			t.Errorf("%s: results = %v", tc.name, results)
		}
		if rules := run["tool"].(map[string]any)["driver"].(map[string]any)["rules"].([]any); len(rules) != 0 {
			t.Errorf("%s: rules = %v", tc.name, rules)
		}
		if run["properties"].(map[string]any)["slopcop.status"] != "incomplete" {
			t.Errorf("%s: properties = %v", tc.name, run["properties"])
		}
	}
}

func unproven() service.Response {
	r := response(service.StatusClean, "finding", []service.Finding{})
	r.Summary.Inconclusive = 6
	r.Summary.InconclusiveElsewhere = 2
	r.Inconclusive = []service.IncompletePolicy{
		{PolicyID: "acme.a", Reason: "inconclusive"},
		{PolicyID: "acme.b", Reason: "inconclusive"},
		{PolicyID: "acme.c", Reason: "inconclusive"},
	}
	r.InconclusiveElsewhere = []service.IncompletePolicy{{PolicyID: "acme.b", Reason: "inconclusive"}}
	return r
}

func TestHumanCountsInconclusiveChecksAndVerboseNamesThem(t *testing.T) {
	want := "No new findings | Analysis complete\n" +
		"Inconclusive: 6 check(s), 2 only about files the change does not write; " +
		"they never fail the check. --verbose names them and says why.\n"
	if got := render(t, unproven(), FormatHuman); got != want {
		t.Errorf("human = %q, want %q", got, want)
	}

	want = "No new findings | Analysis complete\n" +
		"Inconclusive (never fail the check)\n" +
		"  acme.a (files not named, so it may concern the change)\n" +
		"  acme.b (only files the change does not write)\n" +
		"  acme.c (files not named, so it may concern the change)\n" +
		"  and 3 more\n" +
		inconclusiveAdvice + "\n"
	if got := renderWith(t, unproven(), FormatHuman, Options{Verbose: true}); got != want {
		t.Errorf("verbose human = %q, want %q", got, want)
	}

	// A service from before the lists only counts them.
	counted := response(service.StatusClean, "finding", []service.Finding{})
	counted.Summary.Inconclusive = 4
	want = "No new findings | Analysis complete\nInconclusive: 4 check(s); they never fail the check.\n"
	if got := render(t, counted, FormatHuman); got != want {
		t.Errorf("counted human = %q, want %q", got, want)
	}
	clean := response(service.StatusClean, "finding", []service.Finding{})
	if got := renderWith(t, clean, FormatHuman, Options{Verbose: true}); got != "No new findings | Analysis complete\n" {
		t.Errorf("clean verbose human = %q", got)
	}
}

func TestJSONNamesInconclusiveChecks(t *testing.T) {
	var document map[string]any
	if err := json.Unmarshal([]byte(render(t, unproven(), FormatJSON)), &document); err != nil {
		t.Fatalf("json: %v", err)
	}
	if document["status"] != "clean" || document["summary"].(map[string]any)["inconclusive"] != float64(6) {
		t.Errorf("json = %v", document)
	}
	want := []any{
		map[string]any{"policyId": "acme.a", "reason": "inconclusive", "elsewhere": false},
		map[string]any{"policyId": "acme.b", "reason": "inconclusive", "elsewhere": true},
		map[string]any{"policyId": "acme.c", "reason": "inconclusive", "elsewhere": false},
	}
	if !reflect.DeepEqual(document["inconclusive"], want) {
		t.Errorf("inconclusive = %v", document["inconclusive"])
	}

	// A service from before `inconclusive` sent only the elsewhere list.
	older := response(service.StatusClean, "finding", []service.Finding{})
	older.Summary.InconclusiveElsewhere = 1
	older.InconclusiveElsewhere = []service.IncompletePolicy{{PolicyID: "acme.b", Reason: "inconclusive"}}
	if err := json.Unmarshal([]byte(render(t, older, FormatJSON)), &document); err != nil {
		t.Fatalf("json: %v", err)
	}
	if !reflect.DeepEqual(document["inconclusive"], want[1:2]) {
		t.Errorf("older inconclusive = %v", document["inconclusive"])
	}
}

func TestSARIFNotesEachInconclusiveCheck(t *testing.T) {
	var log map[string]any
	if err := json.Unmarshal([]byte(render(t, unproven(), FormatSARIF)), &log); err != nil {
		t.Fatalf("sarif: %v", err)
	}
	run := log["runs"].([]any)[0].(map[string]any)
	invocation := run["invocations"].([]any)[0].(map[string]any)
	if invocation["executionSuccessful"] != true {
		t.Errorf("invocation = %v", invocation)
	}
	notifications := invocation["toolExecutionNotifications"].([]any)
	if len(notifications) != 3 {
		t.Fatalf("notifications = %v", notifications)
	}
	want := map[string]any{
		"level":      "note",
		"message":    map[string]any{"text": "acme.b could not prove there is nothing more to find (inconclusive)"},
		"descriptor": map[string]any{"id": "acme.b"},
		"properties": map[string]any{
			"slopcop.reason":       "inconclusive",
			"slopcop.inconclusive": true,
			"slopcop.elsewhere":    true,
		},
	}
	if !reflect.DeepEqual(notifications[1], want) {
		t.Errorf("notification = %v", notifications[1])
	}
	properties := run["properties"].(map[string]any)
	if properties["slopcop.inconclusive"] != float64(6) || properties["slopcop.inconclusiveElsewhere"] != float64(2) {
		t.Errorf("properties = %v", properties)
	}
}

func TestUnknownFormat(t *testing.T) {
	if err := Write(&bytes.Buffer{}, response(service.StatusClean, "finding", nil), "xml", Options{}); err == nil {
		t.Fatal("expected an error for an unknown format")
	}
}

func TestEveryFormatCarriesTheFindingID(t *testing.T) {
	const id = "0f8fad5b-d9cb-469f-a165-70867728950e"
	identified := finding("cli.py", 2, "warning", "acme.eval")
	identified.ID = id
	unidentified := finding("cli.py", 5, "warning", "acme.eval")
	check := response(service.StatusFindings, "finding", []service.Finding{identified, unidentified})

	want := "New findings\n" +
		"  [warning] acme.eval: acme.eval title\n" +
		"    Location: cli.py:2\n" +
		"    Certainty: definite\n" +
		"    ID: " + id + "\n" +
		"\n" +
		"  [warning] acme.eval: acme.eval title\n" +
		"    Location: cli.py:5\n" +
		"    Certainty: definite\n" +
		"\n" +
		"2 new findings across 1 file(s) | Analysis complete\n"
	if got := render(t, check, FormatHuman); got != want {
		t.Errorf("human = %q", got)
	}

	var document struct {
		Findings []map[string]any `json:"findings"`
	}
	if err := json.Unmarshal([]byte(render(t, check, FormatJSON)), &document); err != nil {
		t.Fatalf("json: %v", err)
	}
	if document.Findings[0]["id"] != id {
		t.Errorf("json id = %v", document.Findings[0]["id"])
	}
	if _, ok := document.Findings[1]["id"]; ok {
		t.Errorf("json invented an id: %v", document.Findings[1])
	}

	var log struct {
		Runs []struct {
			Results []map[string]any `json:"results"`
		} `json:"runs"`
	}
	if err := json.Unmarshal([]byte(render(t, check, FormatSARIF)), &log); err != nil {
		t.Fatalf("sarif: %v", err)
	}
	results := log.Runs[0].Results
	if properties, _ := results[0]["properties"].(map[string]any); properties["slopcop.findingId"] != id {
		t.Errorf("sarif properties = %v", results[0]["properties"])
	}
	if _, ok := results[1]["properties"]; ok {
		t.Errorf("sarif invented an id: %v", results[1])
	}
}

// remapped is a check where one new finding and one finding already in the
// code each match an ignore made before their code changed.
func remapped() service.Response {
	touched := finding("tests/test_inputs.py", 58, "warning", "acme.inheritance")
	touched.ID = "98a2d745-fa33-467b-8289-2a9f3d05a0c8"
	touched.PreviouslyIgnored = "f5a9bad1-80ab-4a38-9351-4131e05d1682"
	untouched := existing("tests/test_other.py", 9, "note", "acme.inheritance")
	untouched.ID = "1b4e28ba-2fa1-11d2-883f-0016d3cca427"
	untouched.PreviouslyIgnored = "6fa459ea-ee8a-3ca4-894e-db77e160355e"
	check := response(service.StatusFindings, "finding", []service.Finding{
		touched,
		untouched,
		existing("server/main.rs", 4, "note", "acme.length"),
	})
	check.Summary.RemappedIgnores = 2
	return check
}

func TestHumanSaysAFindingMatchesAnEarlierIgnore(t *testing.T) {
	want := "New findings\n" +
		"  [warning] acme.inheritance: acme.inheritance title\n" +
		"    Location: tests/test_inputs.py:58\n" +
		"    Certainty: definite\n" +
		"    ID: 98a2d745-fa33-467b-8289-2a9f3d05a0c8\n" +
		"    Matches ignored finding f5a9bad1-80ab-4a38-9351-4131e05d1682 (code changed); " +
		"`slopcop ignore 98a2d745-fa33-467b-8289-2a9f3d05a0c8` to keep ignoring it\n" +
		"\n" +
		"Previously ignored, code changed (never fail the check)\n" +
		"  [note] acme.inheritance: acme.inheritance title\n" +
		"    Location: tests/test_other.py:9\n" +
		"    Certainty: definite\n" +
		"    ID: 1b4e28ba-2fa1-11d2-883f-0016d3cca427\n" +
		"    Matches ignored finding 6fa459ea-ee8a-3ca4-894e-db77e160355e (code changed); " +
		"`slopcop ignore 1b4e28ba-2fa1-11d2-883f-0016d3cca427` to keep ignoring it\n" +
		"\n" +
		"1 new finding across 1 file(s); 2 already in the code; 2 match(es) an earlier ignore | Analysis complete\n"
	if got := render(t, remapped(), FormatHuman); got != want {
		t.Errorf("human = %q\nwant    %q", got, want)
	}

	// Without an id to ignore it by, the match is still said.
	anonymous := finding("cli.py", 2, "warning", "acme.eval")
	anonymous.PreviouslyIgnored = "f5a9bad1-80ab-4a38-9351-4131e05d1682"
	got := Findings([]service.Finding{anonymous})
	if !strings.Contains(got, "    Matches ignored finding f5a9bad1-80ab-4a38-9351-4131e05d1682 (code changed)\n") ||
		strings.Contains(got, "slopcop ignore") {
		t.Errorf("findings = %q", got)
	}

	// A service from before the summary count still has its matches counted.
	older := remapped()
	older.Summary.RemappedIgnores = 0
	if got := render(t, older, FormatHuman); !strings.Contains(got, "; 2 match(es) an earlier ignore |") {
		t.Errorf("older = %q", got)
	}
	if got := render(t, mixed(), FormatHuman); strings.Contains(got, "earlier ignore") {
		t.Errorf("unmatched = %q", got)
	}
}

func TestMachineReportsCarryTheEarlierIgnore(t *testing.T) {
	var document struct {
		Summary  map[string]any   `json:"summary"`
		Findings []map[string]any `json:"findings"`
	}
	if err := json.Unmarshal([]byte(render(t, remapped(), FormatJSON)), &document); err != nil {
		t.Fatalf("json: %v", err)
	}
	if document.Summary["remappedIgnores"] != float64(2) {
		t.Errorf("json summary = %v", document.Summary)
	}
	if len(document.Findings) != 2 ||
		document.Findings[0]["previouslyIgnored"] != "f5a9bad1-80ab-4a38-9351-4131e05d1682" ||
		document.Findings[1]["previouslyIgnored"] != "6fa459ea-ee8a-3ca4-894e-db77e160355e" {
		t.Errorf("json findings = %v", document.Findings)
	}
	document.Findings = nil
	if err := json.Unmarshal([]byte(render(t, mixed(), FormatJSON)), &document); err != nil {
		t.Fatalf("json: %v", err)
	}
	if _, ok := document.Findings[0]["previouslyIgnored"]; ok {
		t.Errorf("json invented a match: %v", document.Findings[0])
	}

	var log struct {
		Runs []struct {
			Results    []map[string]any `json:"results"`
			Properties map[string]any   `json:"properties"`
		} `json:"runs"`
	}
	if err := json.Unmarshal([]byte(render(t, remapped(), FormatSARIF)), &log); err != nil {
		t.Fatalf("sarif: %v", err)
	}
	run := log.Runs[0]
	if run.Properties["slopcop.remappedIgnores"] != float64(2) {
		t.Errorf("sarif run properties = %v", run.Properties)
	}
	if len(run.Results) != 2 {
		t.Fatalf("sarif results = %v", run.Results)
	}
	for index, want := range []struct{ id, previous, state string }{
		{"98a2d745-fa33-467b-8289-2a9f3d05a0c8", "f5a9bad1-80ab-4a38-9351-4131e05d1682", "new"},
		{"1b4e28ba-2fa1-11d2-883f-0016d3cca427", "6fa459ea-ee8a-3ca4-894e-db77e160355e", "unchanged"},
	} {
		result := run.Results[index]
		properties, _ := result["properties"].(map[string]any)
		if properties["slopcop.findingId"] != want.id || properties["slopcop.previouslyIgnored"] != want.previous ||
			result["baselineState"] != want.state {
			t.Errorf("sarif result %d = %v", index, result)
		}
	}
}

func TestEmptyChangeIsMarkedInMachineReports(t *testing.T) {
	r := response(service.StatusClean, "finding", nil)
	for _, format := range []string{FormatJSON, FormatSARIF} {
		marked := renderWith(t, r, format, Options{EmptyChange: true})
		if !strings.Contains(marked, "mptyChange\": true") {
			t.Errorf("%s report does not mark the empty change:\n%s", format, marked)
		}
		if strings.Contains(render(t, r, format), "mptyChange") {
			t.Errorf("%s report marks a non-empty change as empty", format)
		}
	}
}

// A run that wrote the skill says so in every machine report, the failed and
// the pending alike, so an agent that reads only stdout rereads it.
func TestSkillUpdateIsInEveryMachineReport(t *testing.T) {
	options := Options{SkillUpdated: []SkillUpdate{{
		Dir:     "/home/me/.claude/skills/slopcop",
		From:    "v0.0.9",
		To:      "v0.0.10",
		Changed: []string{"SKILL.md"},
		Backup:  "/home/me/.config/slopcop/skill-backups/claude-20261102T101500Z",
	}, {
		// A skill new in the release has no version it replaces.
		Dir:     "/home/me/.claude/skills/slopcop-build-or-adopt",
		To:      "v0.0.10",
		Changed: []string{"SKILL.md", "agents/openai.yaml"},
	}}}
	want := []any{map[string]any{
		"dir":     "/home/me/.claude/skills/slopcop",
		"from":    "v0.0.9",
		"to":      "v0.0.10",
		"changed": []any{"SKILL.md"},
		"backup":  "/home/me/.config/slopcop/skill-backups/claude-20261102T101500Z",
	}, map[string]any{
		"dir":     "/home/me/.claude/skills/slopcop-build-or-adopt",
		"to":      "v0.0.10",
		"changed": []any{"SKILL.md", "agents/openai.yaml"},
	}}
	writers := map[string]func(io.Writer, string, Options) error{
		"report": func(w io.Writer, format string, options Options) error {
			return Write(w, response(service.StatusClean, "finding", nil), format, options)
		},
		"pending": func(w io.Writer, format string, options Options) error {
			return WritePending(w, service.Pending{RetryAfter: 5}, format, options)
		},
		"failure": func(w io.Writer, format string, options Options) error {
			return WriteFailure(w, &service.Error{StatusCode: 409, Body: service.ErrorBody{Code: "repo_renamed"}}, format, options)
		},
	}
	for name, write := range writers {
		var out bytes.Buffer
		if err := write(&out, FormatJSON, options); err != nil {
			t.Fatalf("%s json: %v", name, err)
		}
		var document map[string]any
		if err := json.Unmarshal(out.Bytes(), &document); err != nil {
			t.Fatalf("%s json: %v", name, err)
		}
		if !reflect.DeepEqual(document["skillUpdated"], want) {
			t.Errorf("%s json skillUpdated = %v, want %v", name, document["skillUpdated"], want)
		}

		out.Reset()
		if err := write(&out, FormatSARIF, options); err != nil {
			t.Fatalf("%s sarif: %v", name, err)
		}
		var log map[string]any
		if err := json.Unmarshal(out.Bytes(), &log); err != nil {
			t.Fatalf("%s sarif: %v", name, err)
		}
		run := log["runs"].([]any)[0].(map[string]any)
		if got := run["properties"].(map[string]any)["slopcop.skillUpdated"]; !reflect.DeepEqual(got, want) {
			t.Errorf("%s sarif slopcop.skillUpdated = %v, want %v", name, got, want)
		}

		out.Reset()
		if err := write(&out, FormatJSON, Options{}); err != nil {
			t.Fatalf("%s json: %v", name, err)
		}
		if strings.Contains(out.String(), "skillUpdated") {
			t.Errorf("%s json names a skill update that did not happen: %s", name, out.String())
		}
	}
}

func TestCombinedReviewFormats(t *testing.T) {
	verdict := review.Verdict{Status: review.StatusFindings, Capture: review.Capture{BaseTree: "base", Tree: "tree"}, Reviewers: []review.Reviewer{{Name: "1-terra", Family: review.Terra, Model: "gpt-6.10-terra", Effort: "high", Status: review.StatusFindings, Text: "defect"}}}
	options := Options{Review: &verdict, Status: "findings", EmptyChange: false}
	for _, format := range []string{FormatHuman, FormatJSON, FormatSARIF} {
		var out bytes.Buffer
		if err := WriteAI(&out, format, options); err != nil {
			t.Fatal(err)
		}
		if !strings.Contains(out.String(), "defect") {
			t.Fatalf("%s missing review: %s", format, out.String())
		}
		if format == FormatJSON {
			var doc map[string]any
			if err := json.Unmarshal(out.Bytes(), &doc); err != nil {
				t.Fatal(err)
			}
			if doc["status"] != "findings" {
				t.Fatal(doc)
			}
		}
		if format == FormatSARIF {
			var doc map[string]any
			if err := json.Unmarshal(out.Bytes(), &doc); err != nil {
				t.Fatal(err)
			}
			if len(doc["runs"].([]any)) != 2 {
				t.Fatal(doc)
			}
		}
	}
}

func TestStaticJSONFieldOrderIsUnchanged(t *testing.T) {
	response := service.Response{Status: service.StatusClean, BaseCommit: "base"}
	var out bytes.Buffer
	if err := Write(&out, response, FormatJSON, Options{}); err != nil {
		t.Fatal(err)
	}
	want := `{\n  "status": "clean",\n  "approved": false,\n  "baseCommit": "base",\n  "summary":`
	if !strings.HasPrefix(out.String(), strings.ReplaceAll(want, `\n`, "\n")) {
		t.Fatalf("field order changed: %s", out.String())
	}
}

// TestJSONNamesTheOrgRulesTheCheckRan checks that the owner's shared rules
// the service names reach the JSON report as sent, and that a check that ran
// none leaves the field out.
func TestJSONNamesTheOrgRulesTheCheckRan(t *testing.T) {
	response := service.Response{Status: service.StatusClean, BaseCommit: "base", OrgRules: &service.OrgRules{
		Repository: "acme/.slopcop",
		Commit:     strings.Repeat("c", 40),
		Files:      []string{".slopcop/policies/sql/no-raw-query.rqlp"},
	}}
	var out bytes.Buffer
	if err := Write(&out, response, FormatJSON, Options{}); err != nil {
		t.Fatal(err)
	}
	var document map[string]any
	if err := json.Unmarshal(out.Bytes(), &document); err != nil {
		t.Fatalf("json: %v", err)
	}
	want := map[string]any{
		"repository": "acme/.slopcop",
		"commit":     strings.Repeat("c", 40),
		"files":      []any{".slopcop/policies/sql/no-raw-query.rqlp"},
	}
	if !reflect.DeepEqual(document["orgRules"], want) {
		t.Fatalf("orgRules = %v", document["orgRules"])
	}
	response.OrgRules = nil
	out.Reset()
	if err := Write(&out, response, FormatJSON, Options{}); err != nil {
		t.Fatal(err)
	}
	if strings.Contains(out.String(), "orgRules") {
		t.Fatalf("a check without org rules names them: %s", out.String())
	}
}

// TestReviewHumanNamesFailedReviewers checks that a clean review a reviewer
// did not finish says so, and shows the retried reviewer's first failure.
func TestReviewHumanNamesFailedReviewers(t *testing.T) {
	verdict := review.Verdict{Status: review.StatusClean, Reviewers: []review.Reviewer{
		{Name: "1-terra", Status: review.StatusClean, Text: review.CleanReply, FirstError: "incomplete turn: cancelled", FirstLog: "1-terra.jsonl"},
		{Name: "2-sol", Status: review.StatusFailed, Error: "still failing", FirstError: "incomplete turn: cancelled", FirstLog: "2-sol.jsonl"},
	}}
	var out bytes.Buffer
	writeReviewHuman(&out, verdict)
	for _, want := range []string{"    Retried after: incomplete turn: cancelled\n    First attempt log: 1-terra.jsonl\n", "    Error: still failing\n", "First attempt log: 2-sol.jsonl", "1 of 2 reviewers failed"} {
		if !strings.Contains(out.String(), want) {
			t.Fatalf("missing %q: %q", want, out.String())
		}
	}
	if strings.Count(out.String(), "Retried after") != 1 {
		t.Fatalf("failed reviewer repeats its first error: %q", out.String())
	}
}

// samePointTwice is a review whose two reviewers made one point in their
// own words, at overlapping lines.
func samePointTwice() *review.Verdict {
	return &review.Verdict{Status: review.StatusFindings, Reviewers: []review.Reviewer{
		{Name: "1-terra", Status: review.StatusFindings, Text: "- [P2] npm can publish a newer version than the latest GitHub release `setup.sh:40-42`\n" +
			"The setup script compares the installed npm package with the latest GitHub release, so when the npm job publishes before goreleaser creates the release, the check reports a newer version that does not exist yet."},
		{Name: "2-sol", Status: review.StatusFindings, Text: "- [P1] Check the installed package's channel for updates `setup.sh:41-45`\n" +
			"When the npm package is published before goreleaser finishes the GitHub release, the setup script sees a newer npm version than the latest release and reports an update that is not available yet."},
	}}
}

func TestReviewJSONListsTheReviewersOfAMergedFinding(t *testing.T) {
	v := samePointTwice()
	data, err := json.Marshal(struct {
		Summary summaryJSON `json:"summary"`
		Review  *reviewJSON `json:"review"`
	}{summaryValue(service.Summary{}, v), reviewValue(v)})
	if err != nil {
		t.Fatal(err)
	}
	var got struct {
		Summary struct {
			ReviewFindings int `json:"reviewFindings"`
		} `json:"summary"`
		Review struct {
			Findings []struct {
				ID        string   `json:"id"`
				Reviewer  string   `json:"reviewer"`
				Reviewers []string `json:"reviewers"`
				Priority  string   `json:"priority"`
				Also      []struct {
					Reviewer string `json:"reviewer"`
					Title    string `json:"title"`
					Message  string `json:"message"`
				} `json:"alsoReported"`
			} `json:"findings"`
		} `json:"review"`
	}
	if err = json.Unmarshal(data, &got); err != nil {
		t.Fatal(err)
	}
	findings := got.Review.Findings
	if got.Summary.ReviewFindings != 1 || len(findings) != 1 || findings[0].Reviewer != "1-terra" || !reflect.DeepEqual(findings[0].Reviewers, []string{"1-terra", "2-sol"}) || findings[0].Priority != "P1" || !review.IsFindingID(findings[0].ID) ||
		len(findings[0].Also) != 1 || findings[0].Also[0].Reviewer != "2-sol" || findings[0].Also[0].Title != "Check the installed package's channel for updates" ||
		!strings.HasPrefix(findings[0].Also[0].Message, "When the npm package is published") {
		t.Fatalf("%s", data)
	}
}

func TestReviewSARIFListsTheReviewersOfAMergedFinding(t *testing.T) {
	run := sarifLogWithReview(Options{Review: samePointTwice()}, sarifRun{}).Runs
	results := run[len(run)-1].Results
	if len(results) != 1 || results[0].RuleID != "1-terra" || results[0].Level != "error" ||
		!reflect.DeepEqual(results[0].Properties["slopcop.reviewers"], []string{"1-terra", "2-sol"}) ||
		!strings.Contains(results[0].Message.Text, "\n\nAlso reported by 2-sol: Check the installed package's channel for updates\nWhen the npm package") {
		t.Fatalf("%+v", results)
	}
}

func TestReviewHumanListsTheReviewersOfAMergedFinding(t *testing.T) {
	var out bytes.Buffer
	writeReviewHuman(&out, *samePointTwice())
	if !strings.Contains(out.String(), "  1 finding reported\n") || !strings.Contains(out.String(), "[P1] setup.sh:40-42 npm can publish a newer version than the latest GitHub release (1-terra, 2-sol)\n      also 2-sol: [P1] Check the installed package's channel for updates (rv-") {
		t.Fatalf("%q", out.String())
	}
}

// TestReviewSARIFMarksIncompleteReview checks that a review with findings,
// but fewer finished reviewers than required, is not a successful execution.
func TestReviewSARIFMarksIncompleteReview(t *testing.T) {
	v := &review.Verdict{Status: review.StatusFindings, Incomplete: true, Reviewers: []review.Reviewer{{Name: "1-terra", Status: review.StatusFindings, Text: "bug"}, {Name: "2-sol", Status: review.StatusFailed, Error: "down"}}}
	run := sarifLogWithReview(Options{Review: v}, sarifRun{}).Runs
	got := run[len(run)-1]
	if got.Invocations[0].ExecutionSuccessful || got.Properties["slopcop.incomplete"] != true || len(got.Results) != 1 {
		t.Fatalf("%+v", got)
	}
}

func TestReviewHumanKeepsLines(t *testing.T) {
	verdict := review.Verdict{Status: review.StatusFindings, Reviewers: []review.Reviewer{{Name: "1-terra", Status: review.StatusFindings, Text: "first\nsecond"}}}
	var out bytes.Buffer
	writeReviewHuman(&out, verdict)
	if !strings.Contains(out.String(), "    first\n    second\n") {
		t.Fatalf("review lines: %q", out.String())
	}
}

func TestReviewJSONHasNoUnavailableField(t *testing.T) {
	data, err := json.Marshal(reviewValue(&review.Verdict{Status: review.StatusFailed}))
	if err != nil {
		t.Fatal(err)
	}
	if strings.Contains(string(data), `"unavailable"`) {
		t.Fatal(string(data))
	}
}

// TestReviewJSONHasDurations checks that the report says how long the review
// and each reviewer ran, and leaves the times out of a reused review, which
// ran nothing in this check.
func TestReviewJSONHasDurations(t *testing.T) {
	verdict := review.Verdict{Status: review.StatusClean, DurationMs: 300000, DurationsMs: map[string]int64{"1-terra": 120000, "fallback1-opus": 200000},
		Reviewers: []review.Reviewer{{Name: "1-terra", Status: review.StatusClean}, {Name: "2-sol", Status: review.StatusFailed}, {Name: "fallback1-opus", Status: review.StatusClean}}}
	data, err := json.Marshal(reviewValue(&verdict))
	if err != nil {
		t.Fatal(err)
	}
	var got struct {
		DurationMs int64 `json:"durationMs"`
		Reviewers  []struct {
			Name       string `json:"name"`
			Status     string `json:"status"`
			DurationMs *int64 `json:"durationMs"`
		} `json:"reviewers"`
	}
	if err = json.Unmarshal(data, &got); err != nil {
		t.Fatal(err)
	}
	if got.DurationMs != 300000 || len(got.Reviewers) != 3 || got.Reviewers[0].Name != "1-terra" || got.Reviewers[0].Status != "clean" ||
		got.Reviewers[0].DurationMs == nil || *got.Reviewers[0].DurationMs != 120000 || got.Reviewers[1].DurationMs != nil ||
		got.Reviewers[2].DurationMs == nil || *got.Reviewers[2].DurationMs != 200000 {
		t.Fatalf("%s", data)
	}
	verdict.Reused = true
	if data, err = json.Marshal(reviewValue(&verdict)); err != nil || strings.Contains(string(data), "durationMs") {
		t.Fatalf("%s %v", data, err)
	}
}

// cut is a check whose incomplete list the service cut: it counted 10 and
// named 4, most of them for one reason.
func cut() service.Response {
	return withIncomplete(
		response(service.StatusClean, "finding", []service.Finding{}),
		10,
		service.IncompletePolicy{PolicyID: "acme.a", Reason: "unreliable"},
		service.IncompletePolicy{PolicyID: "acme.b", Reason: "unreliable"},
		service.IncompletePolicy{PolicyID: "acme.c", Reason: "timed_out"},
		service.IncompletePolicy{PolicyID: "acme.d", Reason: "unreliable"},
	)
}

func TestHumanSaysASharedIncompleteReasonOnce(t *testing.T) {
	want := "Incomplete (3 of 4 named: unreliable): acme.a, acme.b, acme.c (timed_out), acme.d, and 6 more\n"
	if got := render(t, cut(), FormatHuman); !strings.HasSuffix(got, want) {
		t.Errorf("most = %q", got)
	}

	all := withIncomplete(
		response(service.StatusClean, "finding", []service.Finding{}),
		2,
		service.IncompletePolicy{PolicyID: "acme.x", Reason: "unsupported", Detail: "type=taint\x1b[2J"},
		service.IncompletePolicy{PolicyID: "acme.y", Reason: "unsupported", Detail: "type=taint\x1b[2J"},
	)
	want = "Incomplete (all 2 named: unsupported: type=taint�[2J): acme.x, acme.y\n"
	if got := render(t, all, FormatHuman); !strings.HasSuffix(got, want) {
		t.Errorf("all = %q", got)
	}

	// The same reason with another detail is another reason, and half is not
	// most.
	split := withIncomplete(
		response(service.StatusClean, "finding", []service.Finding{}),
		4,
		service.IncompletePolicy{PolicyID: "acme.a", Reason: "unsupported", Detail: "type=a"},
		service.IncompletePolicy{PolicyID: "acme.b", Reason: "unsupported", Detail: "type=b"},
		service.IncompletePolicy{PolicyID: "acme.c", Reason: "timed_out"},
		service.IncompletePolicy{PolicyID: "acme.d", Reason: "timed_out"},
	)
	want = "Incomplete: acme.a (unsupported: type=a), acme.b (unsupported: type=b), acme.c (timed_out), acme.d (timed_out)\n"
	if got := render(t, split, FormatHuman); !strings.HasSuffix(got, want) {
		t.Errorf("split = %q", got)
	}
}

// A repository rule file that did not load says why, in the analyzer's
// words and at its place in the file, in every format; a catalog rule,
// which the service sends no diagnostic for, adds nothing.
func TestEveryFormatSaysWhyARuleFileDidNotLoad(t *testing.T) {
	line, column := 3, 14
	failed := withIncomplete(
		response(service.StatusIncomplete, "finding", []service.Finding{}),
		3,
		service.IncompletePolicy{
			PolicyID: "acme.ledger", Reason: "unreliable",
			Detail: "type=incomplete diagnostics=policy-validation-failed",
			Diagnostic: &service.PolicyFileDiagnostic{
				Message: "resolved-call :proof declared\x1b[2J requires a callable",
				Line:    &line, Column: &column,
			},
		},
		service.IncompletePolicy{
			PolicyID: "acme.probe", Reason: "other", Detail: "type=failed reasons=invalid_execution_plan",
			Diagnostic: &service.PolicyFileDiagnostic{Message: "match policies require a query selector"},
		},
		service.IncompletePolicy{PolicyID: "bifrost.catalog", Reason: "timed_out"},
	)

	human := render(t, failed, FormatHuman)
	for _, want := range []string{
		"\nRule acme.ledger (line 3, column 14): resolved-call :proof declared�[2J requires a callable\n",
		"\nRule acme.probe: match policies require a query selector\n",
	} {
		if !strings.Contains(human, want) {
			t.Errorf("human lacks %q:\n%s", want, human)
		}
	}
	if strings.Contains(human, "Rule bifrost.catalog") {
		t.Errorf("a catalog rule said a rule file line:\n%s", human)
	}

	var document map[string]any
	if err := json.Unmarshal([]byte(render(t, failed, FormatJSON)), &document); err != nil {
		t.Fatalf("json: %v", err)
	}
	incomplete := document["incomplete"].([]any)
	wantDiagnostic := map[string]any{
		"message": "resolved-call :proof declared\x1b[2J requires a callable",
		"line":    float64(3), "column": float64(14),
	}
	if got := incomplete[0].(map[string]any)["diagnostic"]; !reflect.DeepEqual(got, wantDiagnostic) {
		t.Errorf("json diagnostic = %v", got)
	}
	if _, ok := incomplete[2].(map[string]any)["diagnostic"]; ok {
		t.Errorf("a catalog rule carried a diagnostic: %v", incomplete[2])
	}

	var log map[string]any
	if err := json.Unmarshal([]byte(render(t, failed, FormatSARIF)), &log); err != nil {
		t.Fatalf("sarif: %v", err)
	}
	run := log["runs"].([]any)[0].(map[string]any)
	notifications := run["invocations"].([]any)[0].(map[string]any)["toolExecutionNotifications"].([]any)
	var ledger, probe map[string]any
	for _, notification := range notifications {
		note := notification.(map[string]any)
		descriptor, _ := note["descriptor"].(map[string]any)
		switch descriptor["id"] {
		case "acme.ledger":
			ledger = note
		case "acme.probe":
			probe = note
		}
	}
	if ledger == nil || probe == nil {
		t.Fatalf("notifications = %v", notifications)
	}
	properties := ledger["properties"].(map[string]any)
	if properties["slopcop.ruleMessage"] != "resolved-call :proof declared\x1b[2J requires a callable" ||
		properties["slopcop.ruleLine"] != float64(3) || properties["slopcop.ruleColumn"] != float64(14) {
		t.Errorf("sarif ledger properties = %v", properties)
	}
	wantText := "acme.ledger did not complete (unreliable: type=incomplete diagnostics=policy-validation-failed) " +
		"(line 3, column 14): resolved-call :proof declared\x1b[2J requires a callable"
	if ledger["message"].(map[string]any)["text"] != wantText {
		t.Errorf("sarif ledger text = %v", ledger["message"])
	}
	if _, ok := probe["properties"].(map[string]any)["slopcop.ruleLine"]; ok {
		t.Errorf("an unplaced diagnostic had a line: %v", probe)
	}
}

func TestJSONSaysTheIncompleteListWasCut(t *testing.T) {
	var document map[string]any
	if err := json.Unmarshal([]byte(render(t, cut(), FormatJSON)), &document); err != nil {
		t.Fatalf("json: %v", err)
	}
	if document["incompleteUnlisted"] != float64(6) {
		t.Errorf("incompleteUnlisted = %v", document["incompleteUnlisted"])
	}
	wantReasons := []any{
		map[string]any{"reason": "unreliable", "policies": float64(3)},
		map[string]any{"reason": "timed_out", "policies": float64(1)},
	}
	if !reflect.DeepEqual(document["incompleteReasons"], wantReasons) {
		t.Errorf("incompleteReasons = %v", document["incompleteReasons"])
	}

	whole := withIncomplete(
		response(service.StatusClean, "finding", []service.Finding{}),
		1,
		service.IncompletePolicy{PolicyID: "acme.x", Reason: "unsupported", Detail: "type=taint"},
	)
	document = map[string]any{}
	if err := json.Unmarshal([]byte(render(t, whole, FormatJSON)), &document); err != nil {
		t.Fatalf("json: %v", err)
	}
	if _, ok := document["incompleteUnlisted"]; ok {
		t.Errorf("a whole list said it was cut: %v", document)
	}
	wantReasons = []any{map[string]any{"reason": "unsupported", "detail": "type=taint", "policies": float64(1)}}
	if !reflect.DeepEqual(document["incompleteReasons"], wantReasons) {
		t.Errorf("whole incompleteReasons = %v", document["incompleteReasons"])
	}
}

func TestSARIFSaysTheIncompleteListWasCut(t *testing.T) {
	var log map[string]any
	if err := json.Unmarshal([]byte(render(t, cut(), FormatSARIF)), &log); err != nil {
		t.Fatalf("sarif: %v", err)
	}
	run := log["runs"].([]any)[0].(map[string]any)
	notifications := run["invocations"].([]any)[0].(map[string]any)["toolExecutionNotifications"].([]any)
	want := map[string]any{
		"level":      "warning",
		"message":    map[string]any{"text": "6 more check(s) did not complete and are not named"},
		"properties": map[string]any{"slopcop.unlisted": float64(6)},
	}
	// The overall notice, the four named checks, then the unnamed ones.
	if len(notifications) != 6 || !reflect.DeepEqual(notifications[5], want) {
		t.Errorf("notifications = %v", notifications)
	}
	properties := run["properties"].(map[string]any)
	if properties["slopcop.incompleteUnlisted"] != float64(6) {
		t.Errorf("properties = %v", properties)
	}
	wantReasons := []any{
		map[string]any{"reason": "unreliable", "policies": float64(3)},
		map[string]any{"reason": "timed_out", "policies": float64(1)},
	}
	if !reflect.DeepEqual(properties["slopcop.incompleteReasons"], wantReasons) {
		t.Errorf("incompleteReasons = %v", properties["slopcop.incompleteReasons"])
	}
}

func TestEveryFormatCarriesAnInconclusiveDetailAndTheCut(t *testing.T) {
	detailed := unproven()
	detailed.Inconclusive[0].Detail = "type=failed reasons=source_read_failed"

	if got := renderWith(t, detailed, FormatHuman, Options{Verbose: true}); !strings.Contains(got, "  acme.a (type=failed reasons=source_read_failed) (files not named, so it may concern the change)\n") {
		t.Errorf("verbose human = %q", got)
	}

	var document map[string]any
	if err := json.Unmarshal([]byte(render(t, detailed, FormatJSON)), &document); err != nil {
		t.Fatalf("json: %v", err)
	}
	if document["inconclusiveUnlisted"] != float64(3) {
		t.Errorf("inconclusiveUnlisted = %v", document["inconclusiveUnlisted"])
	}
	if first := document["inconclusive"].([]any)[0].(map[string]any); first["detail"] != "type=failed reasons=source_read_failed" {
		t.Errorf("inconclusive detail = %v", first)
	}

	var log map[string]any
	if err := json.Unmarshal([]byte(render(t, detailed, FormatSARIF)), &log); err != nil {
		t.Fatalf("sarif: %v", err)
	}
	run := log["runs"].([]any)[0].(map[string]any)
	first := run["invocations"].([]any)[0].(map[string]any)["toolExecutionNotifications"].([]any)[0].(map[string]any)
	if first["properties"].(map[string]any)["slopcop.detail"] != "type=failed reasons=source_read_failed" {
		t.Errorf("sarif note = %v", first)
	}
	if run["properties"].(map[string]any)["slopcop.inconclusiveUnlisted"] != float64(3) {
		t.Errorf("properties = %v", run["properties"])
	}
}

// BrokkAi/bifrost-service#2259: a rule its author ends inconclusive says why
// in every format, as data, and an entry without a reason has no field.
func TestEveryFormatCarriesARulesDeclaredReasons(t *testing.T) {
	declared := unproven()
	declared.Inconclusive[0].Detail = "type=inconclusive reasons=declared_inconclusive"
	declared.Inconclusive[0].DeclaredReasons = service.DeclaredReasons{"the build file sets it", "evil\x1b[2J"}

	got := renderWith(t, declared, FormatHuman, Options{Verbose: true})
	for _, want := range []string{
		"  acme.a (type=inconclusive reasons=declared_inconclusive) (files not named, so it may concern the change)\n" +
			"    The rule says: the build file sets it\n" +
			"    The rule says: evil\uFFFD[2J\n" +
			"  acme.b (only files the change does not write)\n",
		"  declared_inconclusive (1 of the named checks): the rule's author made it stop without a verdict in this case\n",
	} {
		if !strings.Contains(got, want) {
			t.Errorf("verbose human = %q, want %q", got, want)
		}
	}

	var document map[string]any
	if err := json.Unmarshal([]byte(render(t, declared, FormatJSON)), &document); err != nil {
		t.Fatalf("json: %v", err)
	}
	reasons := []any{"the build file sets it", "evil\x1b[2J"}
	checks := document["inconclusive"].([]any)
	if first := checks[0].(map[string]any); !reflect.DeepEqual(first["declaredReasons"], reasons) {
		t.Errorf("json declaredReasons = %v", first)
	}
	if _, ok := checks[1].(map[string]any)["declaredReasons"]; ok {
		t.Errorf("a check without declared reasons has the key: %v", checks[1])
	}
	if document["status"] != "clean" {
		t.Errorf("status = %v", document["status"])
	}

	var log map[string]any
	if err := json.Unmarshal([]byte(render(t, declared, FormatSARIF)), &log); err != nil {
		t.Fatalf("sarif: %v", err)
	}
	invocation := log["runs"].([]any)[0].(map[string]any)["invocations"].([]any)[0].(map[string]any)
	notes := invocation["toolExecutionNotifications"].([]any)
	first, second := notes[0].(map[string]any), notes[1].(map[string]any)
	if first["level"] != "note" || !reflect.DeepEqual(first["properties"].(map[string]any)["slopcop.declaredReasons"], reasons) {
		t.Errorf("sarif note = %v", first)
	}
	if text := first["message"].(map[string]any)["text"].(string); !strings.HasSuffix(text, ". The rule says: the build file sets it; evil\x1b[2J") {
		t.Errorf("sarif text = %q", text)
	}
	if _, ok := second["properties"].(map[string]any)["slopcop.declaredReasons"]; ok {
		t.Errorf("a check without declared reasons has the property: %v", second)
	}
	if invocation["executionSuccessful"] != true {
		t.Errorf("invocation = %v", invocation)
	}
}

// BrokkAi/slopcop#141: an inconclusive check that names its files says where
// in every format, and the human report bounds the list.
func TestEveryFormatNamesTheFilesAnInconclusiveCheckConcerns(t *testing.T) {
	placed := unproven()
	placed.Inconclusive[0].Files = []string{"src/a.rs", "src/b.rs"}
	placed.Inconclusive[1].Files = []string{"f1", "f2", "f3", "f4", "f5", "f6", "f7\x1b[2J"}

	got := renderWith(t, placed, FormatHuman, Options{Verbose: true})
	for _, want := range []string{
		"  acme.a in src/a.rs, src/b.rs\n",
		"  acme.b in f1, f2, f3, f4, f5, and 2 more file(s) (only files the change does not write)\n",
		"  acme.c (files not named, so it may concern the change)\n",
	} {
		if !strings.Contains(got, want) {
			t.Errorf("verbose human = %q, want %q", got, want)
		}
	}

	var document map[string]any
	if err := json.Unmarshal([]byte(render(t, placed, FormatJSON)), &document); err != nil {
		t.Fatalf("json: %v", err)
	}
	checks := document["inconclusive"].([]any)
	if files := checks[0].(map[string]any)["files"]; !reflect.DeepEqual(files, []any{"src/a.rs", "src/b.rs"}) {
		t.Errorf("json files = %v", files)
	}
	if _, ok := checks[2].(map[string]any)["files"]; ok {
		t.Errorf("a check without files has a files key: %v", checks[2])
	}

	var log map[string]any
	if err := json.Unmarshal([]byte(render(t, placed, FormatSARIF)), &log); err != nil {
		t.Fatalf("sarif: %v", err)
	}
	run := log["runs"].([]any)[0].(map[string]any)
	notes := run["invocations"].([]any)[0].(map[string]any)["toolExecutionNotifications"].([]any)
	locations := notes[0].(map[string]any)["locations"].([]any)
	if len(locations) != 2 {
		t.Fatalf("sarif locations = %v", locations)
	}
	artifact := locations[1].(map[string]any)["physicalLocation"].(map[string]any)["artifactLocation"].(map[string]any)
	if artifact["uri"] != "src/b.rs" || artifact["uriBaseId"] != "SRCROOT" {
		t.Errorf("sarif artifact = %v", artifact)
	}
	if _, ok := notes[2].(map[string]any)["locations"]; ok {
		t.Errorf("a check without files has locations: %v", notes[2])
	}
}

// crashed is a check whose analyzer run failed: the service counted 207
// incomplete checks, named 3, and named the run's cause once.
func crashed() service.Response {
	const detail = "type=incomplete reasons=analyzer_process_failed exit_code=137"
	r := withIncomplete(
		response(service.StatusClean, "finding", []service.Finding{}),
		207,
		service.IncompletePolicy{PolicyID: "acme.a", Reason: "unreliable", Detail: detail, Scope: service.ScopeRun},
		service.IncompletePolicy{PolicyID: "acme.b", Reason: "unreliable", Detail: detail, Scope: service.ScopeRun},
		service.IncompletePolicy{PolicyID: "acme.c", Reason: "timed_out"},
	)
	r.RunFailures = []service.RunFailure{{Reason: "unreliable", Detail: detail, Policies: 206}}
	return r
}

func TestHumanSaysEachRunFailureOnce(t *testing.T) {
	want := "| Analysis incomplete: 207 check(s) did not complete\n" +
		"Analyzer run failed (unreliable: type=incomplete reasons=analyzer_process_failed exit_code=137): 206 check(s) did not complete\n" +
		"Incomplete: acme.a, acme.b, acme.c (timed_out), and 204 more\n"
	if got := render(t, crashed(), FormatHuman); !strings.HasSuffix(got, want) {
		t.Errorf("human = %q, want suffix %q", got, want)
	}

	hostile := crashed()
	hostile.RunFailures[0].Detail = "evil\x1b[2J"
	if got := render(t, hostile, FormatHuman); !strings.Contains(got, "Analyzer run failed (unreliable: evil�[2J)") {
		t.Errorf("hostile = %q", got)
	}
}

func TestJSONPassesRunFailuresThrough(t *testing.T) {
	var document map[string]any
	if err := json.Unmarshal([]byte(render(t, crashed(), FormatJSON)), &document); err != nil {
		t.Fatalf("json: %v", err)
	}
	want := []any{map[string]any{
		"reason":   "unreliable",
		"detail":   "type=incomplete reasons=analyzer_process_failed exit_code=137",
		"policies": float64(206),
	}}
	if !reflect.DeepEqual(document["runFailures"], want) {
		t.Errorf("runFailures = %v", document["runFailures"])
	}
	if first := document["incomplete"].([]any)[0].(map[string]any); first["scope"] != "run" {
		t.Errorf("incomplete scope = %v", first)
	}
	// A service from before run failures renders as before.
	document = map[string]any{}
	if err := json.Unmarshal([]byte(render(t, cut(), FormatJSON)), &document); err != nil {
		t.Fatalf("json: %v", err)
	}
	if _, ok := document["runFailures"]; ok {
		t.Errorf("older response = %v", document)
	}
	if first := document["incomplete"].([]any)[0].(map[string]any); first["scope"] != nil {
		t.Errorf("older scope = %v", first)
	}
}

func TestSARIFNotesEachRunFailure(t *testing.T) {
	var log map[string]any
	if err := json.Unmarshal([]byte(render(t, crashed(), FormatSARIF)), &log); err != nil {
		t.Fatalf("sarif: %v", err)
	}
	run := log["runs"].([]any)[0].(map[string]any)
	notifications := run["invocations"].([]any)[0].(map[string]any)["toolExecutionNotifications"].([]any)
	want := map[string]any{
		"level": "warning",
		"message": map[string]any{"text": "Analyzer run failed (unreliable: type=incomplete " +
			"reasons=analyzer_process_failed exit_code=137): 206 check(s) did not complete"},
		"properties": map[string]any{
			"slopcop.runFailure": true,
			"slopcop.reason":     "unreliable",
			"slopcop.detail":     "type=incomplete reasons=analyzer_process_failed exit_code=137",
			"slopcop.policies":   float64(206),
		},
	}
	// The overall notice, then the run failure, then each named check.
	if len(notifications) < 3 || !reflect.DeepEqual(notifications[1], want) {
		t.Fatalf("notifications = %v", notifications)
	}
	if scope := notifications[2].(map[string]any)["properties"].(map[string]any)["slopcop.scope"]; scope != "run" {
		t.Errorf("named check scope = %v", scope)
	}
	if failures, ok := run["properties"].(map[string]any)["slopcop.runFailures"].([]any); !ok || len(failures) != 1 {
		t.Errorf("properties = %v", run["properties"])
	}
}

// inlineIgnored is a clean check where inline `slopcop: ignore` comments
// accepted two findings, one past the listed bound, and two comments ignore
// nothing (BrokkAi/bifrost-service#1089).
func inlineIgnored() service.Response {
	r := response("clean", "warning", nil)
	reason := "the input is a constant"
	r.InlineSuppressed = []service.InlineSuppressedFinding{{
		PolicyID:  "bifrost.security.sql-injection",
		Severity:  "error",
		Certainty: "definite",
		Path:      "app.py",
		StartLine: line(12),
		EndLine:   line(12),
		Title:     "Query built from input",
		New:       true,
		Directive: service.InlineDirective{
			Line:     line(11),
			Policies: []string{"bifrost.security.sql-injection"},
			Reason:   &reason,
		},
	}}
	r.DirectiveWarnings = []service.DirectiveWarning{
		{Kind: service.DirectiveMissingReason, Path: "app.py", Line: line(20), Policies: []string{}, New: true},
		{Kind: service.DirectiveUnused, Path: "lib.py", Line: line(3), Policies: []string{"p.wrong"}},
	}
	r.Summary.InlineSuppressed = 2
	r.Summary.DirectiveWarnings = 2
	return r
}

func TestHumanListsInlineIgnoresAndCommentsThatIgnoreNothing(t *testing.T) {
	got := render(t, inlineIgnored(), FormatHuman)
	for _, want := range []string{
		"Ignored inline by slopcop: ignore (never fail the check)\n" +
			"  [error] bifrost.security.sql-injection: Query built from input\n" +
			"    Location: app.py:12\n" +
			"    Ignored by: comment for bifrost.security.sql-injection on line 11 -- the input is a constant\n" +
			"    In this change\n",
		"  and 1 more\n",
		"slopcop: ignore comments that ignore nothing (never fail the check)\n" +
			"  app.py:20: a blanket ignore needs a reason after `--`; it ignores nothing until it has one\n" +
			"  lib.py:3: names p.wrong, which matches no finding;",
	} {
		if !strings.Contains(got, want) {
			t.Fatalf("human report lacks %q:\n%s", want, got)
		}
	}
	if strings.Contains(render(t, response("clean", "warning", nil), FormatHuman), "slopcop: ignore") {
		t.Fatal("a check without comments mentions them")
	}
}

func TestHumanKeepsHostileReasonsOffTheTerminal(t *testing.T) {
	r := inlineIgnored()
	reason := "fine\x1b[2J\u202e"
	r.InlineSuppressed[0].Directive.Reason = &reason
	got := render(t, r, FormatHuman)
	if strings.ContainsAny(got, "\x1b\u202e") {
		t.Fatalf("control characters reached the terminal: %q", got)
	}
}

func TestJSONCarriesInlineIgnoresAsSent(t *testing.T) {
	var got map[string]any
	if err := json.Unmarshal([]byte(render(t, inlineIgnored(), FormatJSON)), &got); err != nil {
		t.Fatal(err)
	}
	accepted := got["inlineSuppressed"].([]any)[0].(map[string]any)
	directive := accepted["directive"].(map[string]any)
	if directive["line"] != float64(11) || directive["reason"] != "the input is a constant" {
		t.Fatalf("directive = %v", directive)
	}
	if kind := got["directiveWarnings"].([]any)[0].(map[string]any)["kind"]; kind != "missing_reason" {
		t.Fatalf("first warning kind = %v", kind)
	}
	summary := got["summary"].(map[string]any)
	if summary["inlineSuppressed"] != float64(2) || summary["directiveWarnings"] != float64(2) {
		t.Fatalf("summary = %v", summary)
	}
	var clean map[string]any
	if err := json.Unmarshal([]byte(render(t, response("clean", "warning", nil), FormatJSON)), &clean); err != nil {
		t.Fatal(err)
	}
	for _, absent := range []string{"inlineSuppressed", "directiveWarnings"} {
		if _, ok := clean[absent]; ok {
			t.Fatalf("a check without comments carries %s", absent)
		}
	}
}

func TestSARIFSuppressesInlineIgnoresInSource(t *testing.T) {
	var log struct {
		Runs []struct {
			Results []struct {
				RuleID        string `json:"ruleId"`
				BaselineState string `json:"baselineState"`
				Suppressions  []struct {
					Kind          string `json:"kind"`
					Justification string `json:"justification"`
				} `json:"suppressions"`
			} `json:"results"`
			Invocations []struct {
				ExecutionSuccessful bool `json:"executionSuccessful"`
				Notifications       []struct {
					Level   string `json:"level"`
					Message struct {
						Text string `json:"text"`
					} `json:"message"`
				} `json:"toolExecutionNotifications"`
			} `json:"invocations"`
		} `json:"runs"`
	}
	if err := json.Unmarshal([]byte(render(t, inlineIgnored(), FormatSARIF)), &log); err != nil {
		t.Fatal(err)
	}
	run := log.Runs[0]
	if len(run.Results) != 1 {
		t.Fatalf("results = %+v", run.Results)
	}
	result := run.Results[0]
	if result.RuleID != "bifrost.security.sql-injection" || result.BaselineState != "new" ||
		len(result.Suppressions) != 1 || result.Suppressions[0].Kind != "inSource" ||
		result.Suppressions[0].Justification != "the input is a constant" {
		t.Fatalf("result = %+v", result)
	}
	if !run.Invocations[0].ExecutionSuccessful {
		t.Fatal("comments that ignore nothing failed the execution")
	}
	warnings := 0
	for _, notification := range run.Invocations[0].Notifications {
		if notification.Level == "warning" && strings.Contains(notification.Message.Text, "slopcop: ignore comment") {
			warnings++
		}
	}
	if warnings != 2 {
		t.Fatalf("directive warnings = %d, want 2", warnings)
	}
}

func TestInlineIgnoresNeverChangeTheExitCode(t *testing.T) {
	if code := inlineIgnored().ExitCode(); code != service.ExitClean {
		t.Fatalf("exit code = %d", code)
	}
}

func excluded(only bool) service.Response {
	r := response(service.StatusClean, "finding", []service.Finding{})
	r.Summary.ExcludedFiles = 1
	r.Summary.ExcludedPairs = 2
	r.Summary.OnlyExcluded = only
	r.Exclusions = &service.Exclusions{
		Config: ".slopcop/config.toml",
		Scopes: []service.ExclusionScope{
			{Paths: []string{"vendor/**"}, AllRules: true, Files: []string{"vendor/a.js"}, FileCount: 1},
			{
				Paths:        []string{"fixtures/**"},
				RulePatterns: []string{"bifrost.java.*", "bifrost.renamed.rule"},
				Rules:        []string{"bifrost.java.x"},
				RuleCount:    1,
				Reason:       "Pinned\x1b fixtures",
				Files:        []string{"fixtures/A.java", "fixtures/B.java"},
				FileCount:    3,
				Pairs:        3,
				NotRun:       []string{"bifrost.java.x"},
			},
		},
		Warnings:      []service.ExclusionWarning{{Kind: "unmatched_rule", Rule: "bifrost.renamed.rule"}},
		ExcludedFiles: 1,
		ExcludedPairs: 2,
		OnlyExcluded:  only,
	}
	return r
}

func TestHumanListsExclusionsAndNeverCallsAnExcludedChangeClean(t *testing.T) {
	got := render(t, excluded(true), FormatHuman)
	want := "Nothing checked: every changed file is excluded by .slopcop/config.toml | Analysis complete\n" +
		"Excluded by .slopcop/config.toml: 1 changed file(s) for every rule, 2 (file, rule) pair(s) for named rules\n" +
		"  vendor/** for every rule: 1 changed file(s)\n" +
		"  fixtures/** for bifrost.java.*, bifrost.renamed.rule: 3 changed file(s) (Pinned\uFFFD fixtures)\n" +
		"Warning: [check] rule bifrost.renamed.rule matches no selected policy, so it excludes nothing\n" +
		"  --verbose lists the files and rules each one resolved to.\n"
	if got != want {
		t.Errorf("only excluded = %q", got)
	}
	got = renderWith(t, excluded(false), FormatHuman, Options{Verbose: true})
	for _, want := range []string{
		"No new findings | Analysis complete\n",
		"  vendor/** for every rule: 1 changed file(s)\n    Files: vendor/a.js\n",
		"    Rules: bifrost.java.x\n",
		"    Not run (excluded on every changed file): bifrost.java.x\n",
		"    Files: fixtures/A.java, fixtures/B.java and 1 more\n",
	} {
		if !strings.Contains(got, want) {
			t.Errorf("verbose lacks %q:\n%s", want, got)
		}
	}
	if strings.Contains(got, "--verbose lists") {
		t.Errorf("verbose still points at --verbose:\n%s", got)
	}
	if clean := render(t, response(service.StatusClean, "finding", []service.Finding{}), FormatHuman); strings.Contains(clean, "Excluded") {
		t.Errorf("a tree without [check] says nothing of it: %q", clean)
	}
}

func TestJSONAndSARIFCarryTheExclusions(t *testing.T) {
	var document map[string]any
	if err := json.Unmarshal([]byte(render(t, excluded(true), FormatJSON)), &document); err != nil {
		t.Fatal(err)
	}
	summary := document["summary"].(map[string]any)
	if summary["onlyExcluded"] != true || summary["excludedFiles"] != float64(1) || summary["excludedPairs"] != float64(2) {
		t.Errorf("summary = %v", summary)
	}
	exclusions := document["exclusions"].(map[string]any)
	if scopes := exclusions["scopes"].([]any); len(scopes) != 2 || scopes[1].(map[string]any)["reason"] != "Pinned\x1b fixtures" {
		t.Errorf("exclusions = %v", exclusions)
	}

	var log map[string]any
	if err := json.Unmarshal([]byte(render(t, excluded(true), FormatSARIF)), &log); err != nil {
		t.Fatal(err)
	}
	run := log["runs"].([]any)[0].(map[string]any)
	properties := run["properties"].(map[string]any)
	if properties["slopcop.onlyExcluded"] != true || properties["slopcop.exclusions"] == nil {
		t.Errorf("properties = %v", properties)
	}
	notifications := run["invocations"].([]any)[0].(map[string]any)["toolExecutionNotifications"].([]any)
	var texts []string
	for _, notification := range notifications {
		texts = append(texts, notification.(map[string]any)["message"].(map[string]any)["text"].(string))
	}
	joined := strings.Join(texts, "\n")
	for _, want := range []string{
		"[check] rule bifrost.renamed.rule matches no selected policy",
		"Nothing checked: every changed file is excluded by .slopcop/config.toml",
	} {
		if !strings.Contains(joined, want) {
			t.Errorf("notifications lack %q: %s", want, joined)
		}
	}

	var plain map[string]any
	if err := json.Unmarshal([]byte(render(t, response(service.StatusClean, "finding", []service.Finding{}), FormatJSON)), &plain); err != nil {
		t.Fatal(err)
	}
	if _, ok := plain["exclusions"]; ok {
		t.Errorf("a tree without [check] carries no exclusions: %v", plain)
	}
}

func TestSimilarityCandidatesAndReadinessNotices(t *testing.T) {
	match := finding("new.go", 3, "info", "slopcop.similarity")
	match.Certainty = "heuristic"
	match.RelatedLocations = []service.RelatedLocation{{
		Path: "old file.go", StartLine: 8, EndLine: 10, Message: "P(combine) = 0.87",
	}}
	r := response(service.StatusClean, "finding", []service.Finding{match})
	r.Checks = []service.CheckNotice{{PolicyID: "slopcop.similarity", Status: "future_status", Message: "Readiness detail."}}

	humanReport := render(t, r, FormatHuman)
	for _, want := range []string{"Candidate: old file.go:8 — P(combine) = 0.87", "Note: slopcop.similarity (future_status): Readiness detail."} {
		if !strings.Contains(humanReport, want) {
			t.Errorf("human report missing %q: %s", want, humanReport)
		}
	}
	var document map[string]any
	if err := json.Unmarshal([]byte(render(t, r, FormatJSON)), &document); err != nil {
		t.Fatal(err)
	}
	findings := document["findings"].([]any)
	if len(findings) != 1 || findings[0].(map[string]any)["relatedLocations"].([]any)[0].(map[string]any)["message"] != "P(combine) = 0.87" {
		t.Fatalf("JSON omitted similarity candidate: %v", document)
	}
	checks := document["checks"].([]any)
	if len(checks) != 1 || checks[0].(map[string]any)["status"] != "future_status" {
		t.Fatalf("JSON omitted notice: %v", document)
	}

	if err := json.Unmarshal([]byte(render(t, r, FormatSARIF)), &document); err != nil {
		t.Fatal(err)
	}
	run := document["runs"].([]any)[0].(map[string]any)
	result := run["results"].([]any)[0].(map[string]any)
	if result["level"] != "note" || result["properties"].(map[string]any)["slopcop.severity"] != "info" {
		t.Fatalf("SARIF did not preserve info severity: %v", result)
	}
	related := result["relatedLocations"].([]any)[0].(map[string]any)
	physical := related["physicalLocation"].(map[string]any)
	if physical["artifactLocation"].(map[string]any)["uri"] != "old%20file.go" || related["message"].(map[string]any)["text"] != "P(combine) = 0.87" {
		t.Fatalf("SARIF candidate was malformed: %v", related)
	}
	notifications := run["invocations"].([]any)[0].(map[string]any)["toolExecutionNotifications"].([]any)
	foundNotice := false
	for _, value := range notifications {
		notice := value.(map[string]any)
		if notice["properties"].(map[string]any)["slopcop.checkStatus"] == "future_status" && notice["level"] == "note" {
			foundNotice = true
		}
	}
	if !foundNotice {
		t.Fatalf("SARIF notice missing: %v", notifications)
	}
}

func TestInfoOnlySummaryIsAdvisory(t *testing.T) {
	r := response(service.StatusClean, "finding", []service.Finding{finding("new.go", 3, "info", "slopcop.similarity")})
	r.Findings[0].Title = "Similar existing function"
	r.Findings[0].RelatedLocations = []service.RelatedLocation{{Path: "old.go", StartLine: 8, Message: "matching function"}}
	got := summaryLine(r)
	if strings.Contains(got, "1 new finding") || !strings.Contains(got, "No new findings; 1 note: Similar existing function") {
		t.Fatalf("summary = %q", got)
	}
	got = render(t, r, FormatHuman)
	if !strings.Contains(got, "Notes\n  [info] slopcop.similarity: Similar existing function\n") ||
		!strings.Contains(got, "Candidate: old.go:8 — matching function\n") || strings.Contains(got, "New findings\n") {
		t.Fatalf("human = %q", got)
	}
}

func TestPartialSimilarityNoticeRendersInAllFormats(t *testing.T) {
	r := response(service.StatusClean, "finding", nil)
	r.Checks = []service.CheckNotice{{PolicyID: "slopcop.similarity", Status: "partial", Message: "Compared 8 of 10 changed functions."}}
	if got := render(t, r, FormatHuman); !strings.Contains(got, "Note: slopcop.similarity (partial): Compared 8 of 10 changed functions.") || strings.Contains(got, "incomplete") {
		t.Fatalf("human = %q", got)
	}
	var document map[string]any
	if err := json.Unmarshal([]byte(render(t, r, FormatJSON)), &document); err != nil {
		t.Fatal(err)
	}
	checks := document["checks"].([]any)
	if checks[0].(map[string]any)["status"] != "partial" || document["status"] != service.StatusClean {
		t.Fatalf("JSON = %v", document)
	}
	if err := json.Unmarshal([]byte(render(t, r, FormatSARIF)), &document); err != nil {
		t.Fatal(err)
	}
	runs := document["runs"].([]any)
	notifications := runs[0].(map[string]any)["invocations"].([]any)[0].(map[string]any)["toolExecutionNotifications"].([]any)
	notice := notifications[0].(map[string]any)
	if notice["level"] != "note" || notice["message"].(map[string]any)["text"] != "Compared 8 of 10 changed functions." || notice["properties"].(map[string]any)["slopcop.checkStatus"] != "partial" {
		t.Fatalf("SARIF notice = %v", notice)
	}
}

// advisories is a check with a dependency advisory finding on an added
// direct dependency and one on a new transitive dependency without a fix.
func advisories() service.Response {
	direct := finding("package-lock.json", 12, "error", service.DependencyAdvisoryPolicy)
	direct.ID = "6b1f0c0e-0000-4000-8000-000000000003"
	direct.Title = "lodash 4.17.20 has a known vulnerability"
	direct.Dependency = &service.Dependency{
		Ecosystem: "npm", Package: "lodash", Version: "4.17.20", Direct: true,
		ManifestPath: "package.json", DependencyChain: []string{"lodash@4.17.20"},
		AdvisoryID: "GHSA-29mw-wpgm-hmr9", Aliases: []string{"CVE-2020-28500"},
		SourceURL:        "https://osv.dev/vulnerability/GHSA-29mw-wpgm-hmr9",
		FixedVersions:    []string{"4.17.21"},
		UpgradeCommand:   "npm install lodash@4.17.21 --save-exact",
		DatabaseModified: "2025-09-29T21:12:31.102523Z",
	}
	transitive := finding("web/package-lock.json", 40, "warning", service.DependencyAdvisoryPolicy)
	transitive.ID = "6b1f0c0e-0000-4000-8000-000000000004"
	transitive.Title = "qs 6.5.2 has a known vulnerability"
	transitive.Dependency = &service.Dependency{
		Ecosystem: "npm", Package: "qs", Version: "6.5.2",
		ManifestPath: "web/package.json", DependencyChain: []string{"express@4.16.0", "body-parser@1.18.2", "qs@6.5.2"},
		AdvisoryID: "GHSA-hrpp-h998-j3pp", Aliases: []string{"CVE-2022-24999"},
		SourceURL:        "https://osv.dev/vulnerability/GHSA-hrpp-h998-j3pp",
		FixedVersions:    []string{},
		DatabaseModified: "2025-01-10T08:00:00Z",
	}
	return response(service.StatusFindings, "finding", []service.Finding{direct, transitive})
}

func TestHumanSaysWhereToRunTheFix(t *testing.T) {
	nested := advisories().Findings[0]
	nested.Dependency.ManifestPath = "web/package.json"
	if got := Findings([]service.Finding{nested}); !strings.Contains(got, "    Fix: npm install lodash@4.17.21 --save-exact (run in web/ under the repository root)\n") {
		t.Errorf("human = %q", got)
	}
}

func TestHumanDoesNotGuessHowAPackageIsInstalled(t *testing.T) {
	unknown := advisories().Findings[1]
	unknown.Dependency.DependencyChain = []string{}
	got := Findings([]service.Finding{unknown})
	if !strings.Contains(got, "    Package: npm qs@6.5.2, from web/package.json\n") || strings.Contains(got, "Via:") {
		t.Errorf("human = %q", got)
	}
}

func TestHumanSaysThePackageTheAdvisoryAndTheFix(t *testing.T) {
	want := "New findings\n" +
		"  [error] slopcop.dependencies.known-vulnerability: lodash 4.17.20 has a known vulnerability\n" +
		"    Location: package-lock.json:12\n" +
		"    Certainty: definite\n" +
		"    ID: 6b1f0c0e-0000-4000-8000-000000000003\n" +
		"    Package: npm lodash@4.17.20, direct, from package.json\n" +
		"    Advisory: GHSA-29mw-wpgm-hmr9 (CVE-2020-28500) https://osv.dev/vulnerability/GHSA-29mw-wpgm-hmr9\n" +
		"    Fixed in: 4.17.21\n" +
		"    Fix: npm install lodash@4.17.21 --save-exact (run at the repository root)\n" +
		"\n" +
		"  [warning] slopcop.dependencies.known-vulnerability: qs 6.5.2 has a known vulnerability\n" +
		"    Location: web/package-lock.json:40\n" +
		"    Certainty: definite\n" +
		"    ID: 6b1f0c0e-0000-4000-8000-000000000004\n" +
		"    Package: npm qs@6.5.2, transitive, from web/package.json\n" +
		"    Advisory: GHSA-hrpp-h998-j3pp (CVE-2022-24999) https://osv.dev/vulnerability/GHSA-hrpp-h998-j3pp\n" +
		"    Via: express@4.16.0 → body-parser@1.18.2 → qs@6.5.2\n" +
		"    Fixed in: no fix listed for this version line\n" +
		"\n"
	if got := Findings(advisories().Findings); got != want {
		t.Errorf("human = %q", got)
	}
}

func TestMachineReportsCarryTheDependencyAsSent(t *testing.T) {
	check := advisories()
	want := []map[string]any{}
	for _, finding := range check.Findings {
		raw, err := json.Marshal(finding.Dependency)
		if err != nil {
			t.Fatal(err)
		}
		var fields map[string]any
		if err := json.Unmarshal(raw, &fields); err != nil {
			t.Fatal(err)
		}
		want = append(want, fields)
	}

	var document struct {
		Findings []map[string]any `json:"findings"`
	}
	if err := json.Unmarshal([]byte(render(t, check, FormatJSON)), &document); err != nil {
		t.Fatalf("json: %v", err)
	}
	for i, finding := range document.Findings {
		if !reflect.DeepEqual(finding["dependency"], want[i]) {
			t.Errorf("json dependency %d = %v", i, finding["dependency"])
		}
	}
	if _, ok := want[1]["upgradeCommand"]; ok {
		t.Errorf("an absent upgrade command was sent: %v", want[1])
	}

	var log struct {
		Runs []struct {
			Results []struct {
				BaselineState string         `json:"baselineState"`
				Properties    map[string]any `json:"properties"`
			} `json:"results"`
		} `json:"runs"`
	}
	if err := json.Unmarshal([]byte(render(t, check, FormatSARIF)), &log); err != nil {
		t.Fatalf("sarif: %v", err)
	}
	for i, result := range log.Runs[0].Results {
		if result.BaselineState != "new" || result.Properties["slopcop.findingId"] != check.Findings[i].ID {
			t.Errorf("sarif result %d = %+v", i, result)
		}
		if !reflect.DeepEqual(result.Properties["slopcop.dependency"], want[i]) {
			t.Errorf("sarif dependency %d = %v", i, result.Properties["slopcop.dependency"])
		}
	}
}

func TestAFindingWithoutADependencyKeepsItsShape(t *testing.T) {
	check := response(service.StatusFindings, "finding", []service.Finding{finding("cli.py", 2, "warning", "acme.eval")})
	if got := render(t, check, FormatHuman); strings.Contains(got, "Package:") || strings.Contains(got, "Advisory:") {
		t.Errorf("human = %q", got)
	}
	for _, format := range []string{FormatJSON, FormatSARIF} {
		if got := render(t, check, format); strings.Contains(got, "dependency") {
			t.Errorf("%s invented a dependency: %s", format, got)
		}
	}
}

func TestStaticOnlyReportSaysTheReviewWasSkipped(t *testing.T) {
	response := service.Response{Status: service.StatusClean, BaseCommit: "base"}
	options := Options{ReviewSkipped: ReviewSkippedNoReviewers}
	var out bytes.Buffer
	if err := Write(&out, response, FormatJSON, options); err != nil {
		t.Fatal(err)
	}
	var doc map[string]any
	if err := json.Unmarshal(out.Bytes(), &doc); err != nil {
		t.Fatal(err)
	}
	if doc["reviewSkipped"] != ReviewSkippedNoReviewers {
		t.Fatalf("json reviewSkipped = %v: %s", doc["reviewSkipped"], out.String())
	}
	out.Reset()
	if err := WriteFailure(&out, &service.Error{Body: service.ErrorBody{Message: "no"}}, FormatJSON, options); err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(out.String(), `"reviewSkipped": "noReviewers"`) {
		t.Fatalf("failure json: %s", out.String())
	}
	out.Reset()
	if err := Write(&out, response, FormatSARIF, options); err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(out.String(), `"slopcop.reviewSkipped": "noReviewers"`) {
		t.Fatalf("sarif: %s", out.String())
	}
	out.Reset()
	if err := Write(&out, response, FormatHuman, options); err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(out.String(), "Review: skipped (no reviewers are configured") {
		t.Fatalf("human: %q", out.String())
	}
}

func TestChosenStaticModeHasNoHumanReviewLine(t *testing.T) {
	response := service.Response{Status: service.StatusClean, BaseCommit: "base"}
	for _, reason := range []string{ReviewSkippedCI, ReviewSkippedStaticMode} {
		var out bytes.Buffer
		if err := Write(&out, response, FormatHuman, Options{ReviewSkipped: reason}); err != nil {
			t.Fatal(err)
		}
		if strings.Contains(out.String(), "Review:") {
			t.Fatalf("%s: human: %q", reason, out.String())
		}
	}
}

// TestReviewFindingsAreStructuredAndCounted checks that a reviewer's
// findings reach every format with their location, and that the static JSON
// summary counts them beside the service's own counts.
func TestReviewFindingsAreStructuredAndCounted(t *testing.T) {
	verdict := review.Verdict{Status: review.StatusFindings, Reviewers: []review.Reviewer{
		{Name: "1-terra", Status: review.StatusFindings, Text: "- [P1] Drops errors — internal/x.go:12-14. The error from Close is lost.\n- [P3] Slow loop in internal/y.go:3"},
		{Name: "2-sol", Status: review.StatusClean, Text: review.CleanReply},
	}}
	options := Options{Review: &verdict, Status: "findings"}

	var out bytes.Buffer
	if err := Write(&out, service.Response{Status: service.StatusClean}, FormatJSON, options); err != nil {
		t.Fatal(err)
	}
	var doc struct {
		Summary struct {
			NewFindings    int  `json:"newFindings"`
			ReviewFindings *int `json:"reviewFindings"`
		} `json:"summary"`
		Review struct {
			Findings []review.Finding `json:"findings"`
		} `json:"review"`
	}
	if err := json.Unmarshal(out.Bytes(), &doc); err != nil {
		t.Fatal(err)
	}
	if doc.Summary.ReviewFindings == nil || *doc.Summary.ReviewFindings != 2 || doc.Summary.NewFindings != 0 {
		t.Fatalf("summary: %s", out.String())
	}
	first := doc.Review.Findings[0]
	if len(doc.Review.Findings) != 2 || first.Reviewer != "1-terra" || first.Priority != "P1" || first.Path != "internal/x.go" ||
		*first.StartLine != 12 || *first.EndLine != 14 || first.Title != "Drops errors" || first.Message != "The error from Close is lost." {
		t.Fatalf("findings: %s", out.String())
	}

	run := sarifLogWithReview(options, sarifRun{}).Runs[1]
	if len(run.Results) != 2 {
		t.Fatalf("sarif results: %+v", run.Results)
	}
	result := run.Results[0]
	if result.Level != "error" || result.RuleID != "1-terra" || result.Properties["slopcop.priority"] != "P1" ||
		result.Locations[0].PhysicalLocation.ArtifactLocation.URI != "internal/x.go" ||
		result.Locations[0].PhysicalLocation.Region.StartLine != 12 || *result.Locations[0].PhysicalLocation.Region.EndLine != 14 {
		t.Fatalf("sarif result: %+v", result)
	}
	if run.Results[1].Level != "note" {
		t.Fatalf("P3 level: %+v", run.Results[1])
	}

	out.Reset()
	writeReviewHuman(&out, verdict)
	if !strings.Contains(out.String(), "Review: findings\n  2 findings reported\n") {
		t.Fatalf("human: %q", out.String())
	}
}

// TestReviewFindingsCarryIdsAndOverriddenOnesAreSetApart checks that every
// format gives each review finding the id `slopcop override <rv-id>` takes, and
// lists a finding that matched a finding override apart from the findings,
// uncounted.
func TestReviewFindingsCarryIdsAndOverriddenOnesAreSetApart(t *testing.T) {
	text := "- [P1] Drops errors `internal/x.go:12-14`\nThe error from Close is lost.\n- [P3] Slow loop `internal/y.go:3`"
	parsed := review.ParseFindings("1-terra", text, nil)
	kept, overridden := parsed[0], parsed[1]
	verdict := review.Verdict{Status: review.StatusFindings, Reviewers: []review.Reviewer{
		{Name: "1-terra", Status: review.StatusFindings, Text: text},
	}, Overridden: []review.OverriddenFinding{{Finding: overridden, OverrideID: "rv-0123456789ab", Match: review.MatchWords}}}
	options := Options{Review: &verdict, Status: "findings"}

	var out bytes.Buffer
	if err := Write(&out, service.Response{Status: service.StatusClean}, FormatJSON, options); err != nil {
		t.Fatal(err)
	}
	var doc struct {
		Summary struct {
			ReviewFindings *int `json:"reviewFindings"`
		} `json:"summary"`
		Review struct {
			Findings   []review.Finding           `json:"findings"`
			Overridden []review.OverriddenFinding `json:"overridden"`
		} `json:"review"`
	}
	if err := json.Unmarshal(out.Bytes(), &doc); err != nil {
		t.Fatal(err)
	}
	if *doc.Summary.ReviewFindings != 1 || len(doc.Review.Findings) != 1 || doc.Review.Findings[0].ID != kept.ID ||
		len(doc.Review.Overridden) != 1 || doc.Review.Overridden[0].ID != overridden.ID || doc.Review.Overridden[0].OverrideID != "rv-0123456789ab" {
		t.Fatalf("json: %s", out.String())
	}

	run := sarifLogWithReview(options, sarifRun{}).Runs[1]
	if len(run.Results) != 2 || run.Results[0].Properties["slopcop.findingId"] != kept.ID || run.Results[0].Suppressions != nil ||
		run.Results[1].Properties["slopcop.overrideId"] != "rv-0123456789ab" || run.Results[1].Suppressions[0].Kind != "external" {
		t.Fatalf("sarif: %+v", run.Results)
	}

	out.Reset()
	writeReviewHuman(&out, verdict)
	for _, want := range []string{
		"  1 finding reported\n    " + kept.ID + " [P1] internal/x.go:12-14 Drops errors (1-terra)\n",
		"  1 finding left out: it matches a finding you overrode (it does not fail the check)\n    " + overridden.ID + " [P3] internal/y.go:3 Slow loop (1-terra) (matches overridden rv-0123456789ab by similar words; read it, and if it is a different problem run `slopcop override --undo " + overridden.ID + "` and fix it)\n",
		"  Fix the real findings this change causes or makes worse. A real one outside its scope is a follow-up: raise it with the user, " +
			"and if they defer it, run `slopcop override <id> --reason \"real, out of scope; deferred to <issue>: ...\"`. " +
			"For one that is wrong, run `slopcop override <id> --reason \"why it does not hold\"`, then check again\n",
	} {
		if !strings.Contains(out.String(), want) {
			t.Errorf("human report missing %q:\n%s", want, out.String())
		}
	}
}

// TestOverridesShownToTheReviewersAreListed checks that a review whose
// reviewers were shown finding overrides says so, in json and human, even
// when they heeded them and nothing was left out.
func TestOverridesShownToTheReviewersAreListed(t *testing.T) {
	verdict := review.Verdict{Status: review.StatusClean, Reviewers: []review.Reviewer{
		{Name: "1-terra", Status: review.StatusClean, Text: "No findings."},
	}, PromptOverrides: []string{"rv-0123456789ab", "rv-ba9876543210"}}
	options := Options{Review: &verdict, Status: "clean"}

	var out bytes.Buffer
	if err := Write(&out, service.Response{Status: service.StatusClean}, FormatJSON, options); err != nil {
		t.Fatal(err)
	}
	var doc struct {
		Review map[string]json.RawMessage `json:"review"`
	}
	if err := json.Unmarshal(out.Bytes(), &doc); err != nil {
		t.Fatal(err)
	}
	var shown []string
	if err := json.Unmarshal(doc.Review["shownOverrides"], &shown); err != nil || !slices.Equal(shown, verdict.PromptOverrides) {
		t.Fatalf("shownOverrides %v (%v) in %s", shown, err, out.String())
	}
	if _, ok := doc.Review["overridden"]; ok {
		t.Fatalf("nothing was left out, yet overridden is set: %s", out.String())
	}

	out.Reset()
	writeReviewHuman(&out, verdict)
	if want := "  The reviewers were shown 2 findings you overrode and told not to raise them again\n"; !strings.Contains(out.String(), want) {
		t.Errorf("human report missing %q:\n%s", want, out.String())
	}

	// A review shown none says nothing about them.
	verdict.PromptOverrides = nil
	out.Reset()
	if err := Write(&out, service.Response{Status: service.StatusClean}, FormatJSON, options); err != nil {
		t.Fatal(err)
	}
	if strings.Contains(out.String(), "shownOverrides") {
		t.Fatalf("shownOverrides without any: %s", out.String())
	}
}

// TestARepeatOfAnAcceptedRoundNamesItsRound checks that a finding left out
// because an earlier round's override accepted it says which round, in every
// format, and is not offered an undo it does not have.
func TestARepeatOfAnAcceptedRoundNamesItsRound(t *testing.T) {
	text := "- [P2] Slow loop `internal/y.go:3`"
	repeat := review.ParseFindings("1-terra", text, nil)[0]
	verdict := review.Verdict{Status: review.StatusClean, Reviewers: []review.Reviewer{
		{Name: "1-terra", Status: review.StatusFindings, Text: text},
	}, Overridden: []review.OverriddenFinding{{Finding: repeat, OverrideID: "rv-0123456789ab", Match: review.MatchWords, Round: 2}}}
	options := Options{Review: &verdict, Status: "clean"}

	var out bytes.Buffer
	if err := Write(&out, service.Response{Status: service.StatusClean}, FormatJSON, options); err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(out.String(), `"round": 2`) {
		t.Fatalf("json: %s", out.String())
	}
	run := sarifLogWithReview(options, sarifRun{}).Runs[1]
	if len(run.Results) != 1 || run.Results[0].Properties["slopcop.overrideRound"] != 2 || !strings.Contains(run.Results[0].Suppressions[0].Justification, "review round 2") {
		t.Fatalf("sarif: %+v", run.Results)
	}
	out.Reset()
	writeReviewHuman(&out, verdict)
	want := repeat.ID + " [P2] internal/y.go:3 Slow loop (1-terra) (repeats rv-0123456789ab of round 2, which you accepted with `slopcop override --reason`, at lines unchanged since by similar words; read it, and if it is a different problem fix it)\n"
	if !strings.Contains(out.String(), want) || strings.Contains(out.String(), "--undo") {
		t.Errorf("human report missing %q:\n%s", want, out.String())
	}
}

// TestStaticSummaryOmitsReviewFindingsWithoutReview checks that a static-only
// report does not claim the review found nothing.
func TestStaticSummaryOmitsReviewFindingsWithoutReview(t *testing.T) {
	var out bytes.Buffer
	if err := Write(&out, service.Response{Status: service.StatusClean}, FormatJSON, Options{}); err != nil {
		t.Fatal(err)
	}
	if strings.Contains(out.String(), "reviewFindings") {
		t.Fatal(out.String())
	}
}

func TestHumanReportCountsExcludedFilesAndNamesOnlyAFew(t *testing.T) {
	omitted := []OmittedFile{{Path: "big.json", Bytes: 600000, Reason: "large-json"}}
	for i := range listedExcluded + 3 {
		omitted = append(omitted, OmittedFile{Path: fmt.Sprintf("records/%02d.json", i), Bytes: 2, Reason: gitx.OmittedExcluded})
	}
	got := omittedFilesHuman(Options{OmittedFiles: omitted})
	for _, want := range []string{
		"due to size: 1 file(s), 600000 bytes total.",
		"  big.json (600000 bytes): large-json\n",
		"[check] exclude keeps them out of checks: 13 file(s), 26 bytes total.",
		"  records/09.json (2 bytes)\n",
		"  ... and 3 more; --format json lists them all.\n",
	} {
		if !strings.Contains(got, want) {
			t.Errorf("human report missing %q:\n%s", want, got)
		}
	}
	if strings.Contains(got, "records/10.json") {
		t.Errorf("human report names more than %d excluded files:\n%s", listedExcluded, got)
	}
}

// An excluded file --include had the local review read is named apart from
// the excluded files nothing read, since only the hosted policies skipped it.
func TestHumanReportNamesExcludedFilesTheReviewRead(t *testing.T) {
	got := omittedFilesHuman(Options{OmittedFiles: []OmittedFile{
		{Path: "research/run.py", Bytes: 40, Reason: gitx.OmittedExcluded, Reviewed: true},
		{Path: "research/probe.py", Bytes: 9, Reason: gitx.OmittedExcluded},
	}})
	for _, want := range []string{
		"[check] exclude keeps them out of checks: 1 file(s), 9 bytes total.\n  research/probe.py (9 bytes)\n",
		"--include or [review] include had the local review read: 1 file(s), 40 bytes total. No hosted policy checked them.\n  research/run.py (40 bytes)\n",
	} {
		if !strings.Contains(got, want) {
			t.Errorf("human report missing %q:\n%s", want, got)
		}
	}
}

// Each scope an excluded file can be in is named apart in the human report,
// and a non-code file no review read is not listed with the ones one read.
// The machine formats carry the scope on each file.
func TestReportNamesEachExcludedFilesScope(t *testing.T) {
	options := Options{OmittedFiles: []OmittedFile{
		{Path: "docs/guide.md", Bytes: 40, Reason: gitx.OmittedExcluded, Scope: ScopeNonCode, Reviewed: true},
		{Path: "docs/big.md", Bytes: 70, Reason: gitx.OmittedExcluded, Scope: ScopeNonCode},
		{Path: "research/run.py", Bytes: 30, Reason: gitx.OmittedExcluded, Scope: ScopeReviewOnly, Reviewed: true},
		{Path: "data/run.csv", Bytes: 9, Reason: gitx.OmittedExcluded, Scope: ScopeIgnored},
		{Path: "big.json", Bytes: 600000, Reason: "large-json"},
	}}
	got := omittedFilesHuman(options)
	for _, want := range []string{
		"Non-code files the local review read as documentation because [review] non_code names them: 1 file(s), 40 bytes total. No hosted policy checked them.\n  docs/guide.md (40 bytes)\n",
		"Non-code files nothing read in this check: 1 file(s), 70 bytes total. [review] non_code names them for the local review, which this check did not run or which left them out as too large to read, and no hosted policy checks them.\n  docs/big.md (70 bytes)\n",
		"--include or [review] include had the local review read: 1 file(s), 30 bytes total. No hosted policy checked them.\n  research/run.py (30 bytes)\n",
		"[check] exclude keeps them out of checks: 1 file(s), 9 bytes total.\n  data/run.csv (9 bytes)\n",
		"due to size: 1 file(s), 600000 bytes total.",
	} {
		if !strings.Contains(got, want) {
			t.Errorf("human report missing %q:\n%s", want, got)
		}
	}
	for _, format := range []string{FormatJSON, FormatSARIF} {
		var out bytes.Buffer
		if err := WriteAI(&out, format, options); err != nil {
			t.Fatal(err)
		}
		for _, want := range []string{`"scope": "non-code"`, `"scope": "review-only"`, `"scope": "ignored"`} {
			if !strings.Contains(out.String(), want) {
				t.Errorf("%s report missing %s:\n%s", format, want, out.String())
			}
		}
		// A file the size filter left out is in no scope.
		if strings.Count(out.String(), `"scope"`) != 4 {
			t.Errorf("%s report gives a scope to a file the size filter left out:\n%s", format, out.String())
		}
	}
}

// TestReviewMarksUnparsedReply checks that a reply with no `- [Pn]` finding
// is reported as malformed in every format, not as a finding that only lacks
// a location (issue 177).
func TestReviewMarksUnparsedReply(t *testing.T) {
	verdict := review.Verdict{Status: review.StatusFindings, Reviewers: []review.Reviewer{
		{Name: "2-sol", Status: review.StatusFindings, Text: "cancellation contract in [AGENTS.md:155](AGENTS.md#L155)."},
	}}
	data, err := json.Marshal(reviewValue(&verdict))
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(string(data), `"malformed":true`) {
		t.Fatalf("json: %s", data)
	}
	run := sarifLogWithReview(Options{Review: &verdict}, sarifRun{}).Runs[1]
	if run.Results[0].Properties["slopcop.malformed"] != true {
		t.Fatalf("sarif: %+v", run.Results[0])
	}
	var out bytes.Buffer
	writeReviewHuman(&out, verdict)
	if !strings.Contains(out.String(), "    Not parsed: the reply has no `- [Pn]` finding") {
		t.Fatalf("human: %q", out.String())
	}
}

// BrokkAi/slopcop#141: when every inconclusive check concerns only files the
// change does not write, the reports say the change itself was covered.
func TestReportsSayTheChangeWasCoveredWhenEveryInconclusiveCheckIsElsewhere(t *testing.T) {
	covered := response(service.StatusClean, "finding", []service.Finding{})
	covered.Summary.Inconclusive = 2
	covered.Summary.InconclusiveElsewhere = 2
	elsewhere := []service.IncompletePolicy{
		{PolicyID: "acme.a", Reason: "inconclusive", Files: []string{"lib/other.rs"}},
		{PolicyID: "acme.b", Reason: "inconclusive", Files: []string{"lib/third.rs"}},
	}
	covered.Inconclusive = elsewhere
	covered.InconclusiveElsewhere = elsewhere

	want := "No new findings | Analysis complete\n" +
		"Inconclusive: 2 check(s), all only about files the change does not write, " +
		"so every check finished on the files the change writes; they never fail the check. --verbose names them and says why.\n"
	if got := render(t, covered, FormatHuman); got != want {
		t.Errorf("human = %q, want %q", got, want)
	}
	if got := renderWith(t, covered, FormatHuman, Options{Verbose: true}); !strings.HasSuffix(got, "Every check finished on the files the change writes.\n") {
		t.Errorf("verbose human = %q", got)
	}
	var document map[string]any
	if err := json.Unmarshal([]byte(render(t, covered, FormatJSON)), &document); err != nil {
		t.Fatalf("json: %v", err)
	}
	if document["changeCovered"] != true {
		t.Errorf("changeCovered = %v", document["changeCovered"])
	}

	// Anything that leaves the change in doubt says nothing of the kind.
	notCovered := map[string]service.Response{
		"one in the change": unproven(),
		"none inconclusive": response(service.StatusClean, "finding", []service.Finding{}),
		"a check incomplete": func() service.Response {
			r := covered
			r.Status = service.StatusIncomplete
			r.Summary.IncompletePolicies = 1
			r.Incomplete = []service.IncompletePolicy{{PolicyID: "acme.slow", Reason: "timed_out"}}
			return r
		}(),
		"more counted than listed": func() service.Response {
			r := covered
			r.Summary.Inconclusive = 3
			return r
		}(),
	}
	notCovered["a check notice"] = func() service.Response {
		r := covered
		r.Checks = []service.CheckNotice{{PolicyID: "acme.c", Status: "partial", Message: "ran on part"}}
		return r
	}()
	notCovered["a file excluded"] = func() service.Response {
		r := covered
		r.Summary.ExcludedFiles = 1
		return r
	}()
	notCovered["a rule excluded"] = func() service.Response {
		r := covered
		r.Exclusions = &service.Exclusions{ExcludedPairs: 1}
		return r
	}()
	for name, r := range notCovered {
		if got := render(t, r, FormatHuman); strings.Contains(got, "every check finished") {
			t.Errorf("%s: human = %q", name, got)
		}
		var document map[string]any
		if err := json.Unmarshal([]byte(render(t, r, FormatJSON)), &document); err != nil {
			t.Fatalf("%s: json: %v", name, err)
		}
		if _, ok := document["changeCovered"]; ok {
			t.Errorf("%s: changeCovered = %v", name, document["changeCovered"])
		}
	}

	// A file left out of the upload for its size was never checked.
	omitted := Options{OmittedFiles: []OmittedFile{{Path: "big.json", Bytes: 600000}}}
	if got := renderWith(t, covered, FormatHuman, omitted); strings.Contains(got, "every check finished") {
		t.Errorf("omitted human = %q", got)
	}
	var document2 map[string]any
	if err := json.Unmarshal([]byte(renderWith(t, covered, FormatJSON, omitted)), &document2); err != nil {
		t.Fatalf("omitted json: %v", err)
	}
	if _, ok := document2["changeCovered"]; ok {
		t.Errorf("omitted: changeCovered = %v", document2["changeCovered"])
	}
}

// BrokkAi/slopcop#141: the reports read the analyzer's reason codes from an
// inconclusive check's detail, explain each in plain words once, and say what
// a clean result is worth when a check may concern the change.
func TestReportsExplainInconclusiveReasonCodes(t *testing.T) {
	r := response(service.StatusClean, "finding", []service.Finding{})
	r.Summary.Inconclusive = 3
	r.Inconclusive = []service.IncompletePolicy{
		{PolicyID: "acme.a", Reason: "inconclusive", Detail: "type=inconclusive reasons=partial_discovery"},
		{PolicyID: "acme.b", Reason: "inconclusive", Detail: "type=inconclusive reasons=partial_discovery,capability_incomplete,partial_discovery"},
		{PolicyID: "acme.c", Reason: "inconclusive", Detail: "type=inconclusive reasons=fact_node_budget,brand_new_code"},
	}

	if got := render(t, r, FormatHuman); !strings.Contains(got, "; they never fail the check. --verbose names them and says why.\n") {
		t.Errorf("human = %q", got)
	}
	got := renderWith(t, r, FormatHuman, Options{Verbose: true})
	want := "Why they are inconclusive\n" +
		"  partial_discovery (2 of the named checks): " + reasonMeanings["partial_discovery"] + "\n" +
		"  brand_new_code (1 of the named checks)\n" +
		"  capability_incomplete (1 of the named checks): " + reasonMeanings["capability_incomplete"] + "\n" +
		"  fact_node_budget (1 of the named checks): the check reached an analysis size limit and stopped early\n" +
		inconclusiveAdvice + "\n"
	if !strings.HasSuffix(got, want) {
		t.Errorf("verbose human = %q, want suffix %q", got, want)
	}

	var document map[string]any
	if err := json.Unmarshal([]byte(render(t, r, FormatJSON)), &document); err != nil {
		t.Fatalf("json: %v", err)
	}
	checks := document["inconclusive"].([]any)
	if reasons := checks[1].(map[string]any)["reasons"]; !reflect.DeepEqual(reasons, []any{"partial_discovery", "capability_incomplete"}) {
		t.Errorf("json reasons = %v", reasons)
	}
	grouped := document["inconclusiveReasons"].([]any)
	if len(grouped) != 4 {
		t.Fatalf("inconclusiveReasons = %v", grouped)
	}
	if first := grouped[0].(map[string]any); first["reason"] != "partial_discovery" || first["checks"] != float64(2) || first["meaning"] != reasonMeanings["partial_discovery"] {
		t.Errorf("first reason = %v", first)
	}
	if unknown := grouped[1].(map[string]any); unknown["reason"] != "brand_new_code" || unknown["meaning"] != nil {
		t.Errorf("unknown reason = %v", unknown)
	}

	var log map[string]any
	if err := json.Unmarshal([]byte(render(t, r, FormatSARIF)), &log); err != nil {
		t.Fatalf("sarif: %v", err)
	}
	run := log["runs"].([]any)[0].(map[string]any)
	note := run["invocations"].([]any)[0].(map[string]any)["toolExecutionNotifications"].([]any)[0].(map[string]any)
	if reasons := note["properties"].(map[string]any)["slopcop.reasons"]; !reflect.DeepEqual(reasons, []any{"partial_discovery"}) {
		t.Errorf("sarif reasons = %v", reasons)
	}

	// A detail without codes adds no reasons, and checks that all concern
	// files the change does not write get no advice.
	if _, ok := document["inconclusiveUnlisted"]; ok {
		t.Errorf("inconclusiveUnlisted = %v", document["inconclusiveUnlisted"])
	}
	if got := renderWith(t, unproven(), FormatHuman, Options{Verbose: true}); strings.Contains(got, "Why they are inconclusive") {
		t.Errorf("verbose human without codes = %q", got)
	}
}

func TestReasonCodes(t *testing.T) {
	for detail, want := range map[string][]string{
		"":            nil,
		"type=failed": nil,
		"type=inconclusive reasons=partial_discovery": {"partial_discovery"},
		"reasons=a,,b,a exit_code=1":                  {"a", "b"},
	} {
		if got := reasonCodes(detail); !reflect.DeepEqual(got, want) {
			t.Errorf("reasonCodes(%q) = %v, want %v", detail, got, want)
		}
	}
}

// TestReviewConvergenceIsReported checks that the JSON and human formats
// give the review's round and what its findings repeat.
func TestReviewConvergenceIsReported(t *testing.T) {
	text := "- [P1] Drops errors `internal/x.go:12-14`\nThe error from Close is lost.\n- [P3] Slow loop `internal/y.go:3`\n- [P2] Leaks a file `internal/z.go:7`"
	parsed := review.ParseFindings("1-terra", text, nil)
	verdict := review.Verdict{Status: review.StatusFindings, Reviewers: []review.Reviewer{
		{Name: "1-terra", Status: review.StatusFindings, Text: text},
	}, Convergence: &review.Convergence{Round: 4, New: 1, StillOpen: 1, Reraised: 1, Repeats: []review.RepeatedFinding{
		{ID: parsed[0].ID, Reviewer: "1-terra", Round: 3, Of: "rv-0123456789ab", Fixed: true},
		{ID: parsed[1].ID, Reviewer: "1-terra", Round: 2, Of: "rv-ba9876543210"},
	}}}
	options := Options{Review: &verdict, Status: "findings"}

	var out bytes.Buffer
	if err := Write(&out, service.Response{Status: service.StatusClean}, FormatJSON, options); err != nil {
		t.Fatal(err)
	}
	var doc struct {
		Review struct {
			Convergence *review.Convergence `json:"convergence"`
		} `json:"review"`
	}
	if err := json.Unmarshal(out.Bytes(), &doc); err != nil {
		t.Fatal(err)
	}
	if c := doc.Review.Convergence; c == nil || c.Round != 4 || c.New != 1 || c.StillOpen != 1 || c.Reraised != 1 || len(c.Repeats) != 2 || !c.Repeats[0].Fixed {
		t.Fatalf("json: %s", out.String())
	}
	if !strings.Contains(out.String(), `"stillOpen": 1`) || !strings.Contains(out.String(), `"reraised": 1`) {
		t.Fatalf("json field names: %s", out.String())
	}

	out.Reset()
	writeReviewHuman(&out, verdict)
	for _, want := range []string{
		parsed[0].ID + " [P1] internal/x.go:12-14 Drops errors (1-terra) (raised again: rv-0123456789ab of round 3, at lines changed since)\n",
		parsed[1].ID + " [P3] internal/y.go:3 Slow loop (1-terra) (still open since round 2)\n",
		parsed[2].ID + " [P2] internal/z.go:7 Leaks a file (1-terra)\n",
		"  Round 4: 1 new, 1 still open, 1 raised again after a fix, 0 overridden\n",
	} {
		if !strings.Contains(out.String(), want) {
			t.Fatalf("human output lacks %q:\n%s", want, out.String())
		}
	}
}

// TestAMergedRepeatIsMarkedOnce checks that the same text two reviewers
// report, which has one id, is one finding naming both reviewers, marked a
// repeat once.
func TestAMergedRepeatIsMarkedOnce(t *testing.T) {
	text := "- [P2] Drops errors `internal/x.go:12-14`\nThe error from Close is lost."
	terra, sol := review.ParseFindings("1-terra", text, nil)[0], review.ParseFindings("2-sol", text, nil)[0]
	if terra.ID != sol.ID {
		t.Fatalf("ids differ: %s, %s", terra.ID, sol.ID)
	}
	verdict := review.Verdict{Status: review.StatusFindings, Reviewers: []review.Reviewer{
		{Name: "1-terra", Status: review.StatusFindings, Text: text},
		{Name: "2-sol", Status: review.StatusFindings, Text: text},
	}, Convergence: &review.Convergence{Round: 2, Reraised: 1, Repeats: []review.RepeatedFinding{
		{ID: terra.ID, Reviewer: "1-terra", Round: 1, Of: "rv-0123456789ab", Fixed: true},
	}}}
	var out bytes.Buffer
	writeReviewHuman(&out, verdict)
	if !strings.Contains(out.String(), "  1 finding reported\n") || strings.Count(out.String(), "Drops errors (1-terra, 2-sol) (raised again") != 1 {
		t.Fatalf("human: %s", out.String())
	}
}

// The excluded files a request's include brought back are named as checked.
// A tree with no [check] still answers an exclusions block for such a
// request, and then only the brought-back files get a line.
func TestWriteExclusionsNamesIncludedFiles(t *testing.T) {
	files := make([]string, 12)
	for i := range files {
		files[i] = fmt.Sprintf("research/%02d.py", i)
	}
	included := &service.IncludedFiles{Paths: []string{"research/*.py"}, Files: files, FileCount: 20}

	var out strings.Builder
	writeExclusions(&out, &service.Exclusions{Config: ".slopcop/config.toml", Scopes: []service.ExclusionScope{}, Included: included}, false)
	got := out.String()
	if strings.Contains(got, "Excluded by") {
		t.Errorf("no-[check] exclusions printed a scope header:\n%s", got)
	}
	if !strings.Contains(got, "Checked because --include brought them back: 20 changed file(s)") || !strings.Contains(got, "  research/09.py\n") ||
		strings.Contains(got, "research/10.py") || !strings.Contains(got, "... and 10 more") {
		t.Errorf("brief:\n%s", got)
	}

	out.Reset()
	writeExclusions(&out, &service.Exclusions{Config: ".slopcop/config.toml", ExcludedFiles: 1, Scopes: []service.ExclusionScope{{Paths: []string{"research/**"}, AllRules: true, FileCount: 1}}, Included: included}, true)
	got = out.String()
	if !strings.Contains(got, "Excluded by .slopcop/config.toml: 1 changed file(s)") || !strings.Contains(got, "  research/11.py\n") || !strings.Contains(got, "  ... and 8 more\n") {
		t.Errorf("verbose:\n%s", got)
	}

	out.Reset()
	writeExclusions(&out, &service.Exclusions{Config: ".slopcop/config.toml", Scopes: []service.ExclusionScope{}}, false)
	if !strings.Contains(out.String(), "Excluded by .slopcop/config.toml: 0") {
		t.Errorf("a [check] without include keeps its header:\n%s", out.String())
	}
}

// A rate-limited failure says how long the service asked to wait, in json
// and SARIF, so an agent can sleep for it instead of guessing.
func TestFailureCarriesTheServiceWait(t *testing.T) {
	failure := &service.Error{StatusCode: 429, RetryAfter: 90 * time.Second, Body: service.ErrorBody{
		Code: "rate_limited", Message: "This check was rate limited.", Remedy: "Wait and retry.", Retryable: true,
	}}
	var out bytes.Buffer
	if err := WriteFailure(&out, failure, FormatJSON, Options{}); err != nil {
		t.Fatal(err)
	}
	var document map[string]any
	if err := json.Unmarshal(out.Bytes(), &document); err != nil || document["retryAfterSeconds"] != float64(90) {
		t.Fatalf("json = %s (%v)", out.String(), err)
	}
	out.Reset()
	if err := WriteFailure(&out, failure, FormatSARIF, Options{}); err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(out.String(), `"slopcop.retryAfterSeconds": 90`) {
		t.Errorf("sarif = %s", out.String())
	}
}

// TestReviewReportsUsageAndCost checks that a review says what its reviewers
// used and what that comes to, and names a reviewer with no figure instead of
// counting it as free.
func TestReviewReportsUsageAndCost(t *testing.T) {
	reported := 0.188
	verdict := review.Verdict{Status: review.StatusClean, Reviewers: []review.Reviewer{
		{Name: "1-terra", Status: review.StatusClean, Billing: review.BillingMetered,
			Usage: &review.Usage{Prompts: 1, InputTokens: 130266, CachedReadTokens: 378752, OutputTokens: 1013},
			Cost:  &review.Cost{USD: 0.1543, Source: review.CostList, Price: "terra"}},
		{Name: "2-sonnet", Status: review.StatusClean, Billing: review.BillingSubscription,
			Usage: &review.Usage{Prompts: 1, InputTokens: 8, CachedWriteTokens: 40380, OutputTokens: 1033, ReportedUSD: &reported},
			Cost:  &review.Cost{USD: reported, Source: review.CostReported}},
		{Name: "3-kimi", Status: review.StatusClean, Usage: &review.Usage{Prompts: 2, Unreported: 1, InputTokens: 900, OutputTokens: 10}},
		{Name: "4-sol", Status: review.StatusFailed, Error: "not signed in"},
	}}
	var out bytes.Buffer
	writeReviewHuman(&out, verdict)
	for _, want := range []string{
		"    Usage: 130,266 input, 378,752 cached, 1,013 output tokens; about $0.1543 at list prices\n",
		"    Usage: 8 input, 40,380 cached, 1,033 output tokens; $0.1880 as the adapter reported it\n",
		"    Usage: 900 input, 10 output tokens; 1 of 2 prompts reported no tokens\n",
		"  Cost: about $0.3423 at API prices, with no figure for 3-kimi; a subscription bills its share differently\n",
	} {
		if !strings.Contains(out.String(), want) {
			t.Fatalf("missing %q: %q", want, out.String())
		}
	}
	if strings.Count(out.String(), "Usage:") != 3 {
		t.Fatalf("a reviewer that was never prompted has a usage line: %q", out.String())
	}
	data, err := json.Marshal(reviewValue(&verdict))
	if err != nil || !strings.Contains(string(data), `"cost":{"usd":0.3423,"priced":2,"unpriced":["3-kimi"]}`) {
		t.Fatalf("%s %v", data, err)
	}
	// With no figure for any reviewer there is no total to show: a reviewer
	// that was never prompted does not make the rest look priced.
	none := review.Verdict{Status: review.StatusFailed, Reviewers: verdict.Reviewers[2:]}
	out.Reset()
	writeReviewHuman(&out, none)
	if strings.Contains(out.String(), "Cost:") || !strings.Contains(out.String(), "Usage: 900 input") {
		t.Fatalf("%q", out.String())
	}
	if data, err = json.Marshal(reviewValue(&none)); err != nil || !strings.Contains(string(data), `"cost":{"usd":0,"priced":0,"unpriced":["3-kimi"]}`) {
		t.Fatalf("%s %v", data, err)
	}
	// A report that covers part of what a reviewer used says so.
	part := review.Verdict{Status: review.StatusClean, Reviewers: []review.Reviewer{{Name: "1-ollama", Status: review.StatusClean,
		Usage: &review.Usage{Prompts: 1, InputTokens: 5, OutputTokens: 1, Partial: true}}}}
	out.Reset()
	writeReviewHuman(&out, part)
	if !strings.Contains(out.String(), "the adapter reported only part of what it used") {
		t.Fatalf("%q", out.String())
	}
	// A review that prompted no model, as a reused one, has no cost at all.
	verdict = review.Verdict{Status: review.StatusClean, Reused: true, Reviewers: []review.Reviewer{{Name: "1-terra", Status: review.StatusClean}}}
	out.Reset()
	writeReviewHuman(&out, verdict)
	data, err = json.Marshal(reviewValue(&verdict))
	if err != nil || strings.Contains(out.String(), "Cost:") || strings.Contains(string(data), `"cost"`) {
		t.Fatalf("%q %s %v", out.String(), data, err)
	}
	if strings.Contains(out.String(), "Billing unknown") {
		t.Fatalf("a review with known billing asks for it: %q", out.String())
	}
	// A reviewer whose login may be a plan or an API key, with no
	// review.billing set, is named so the user can say which.
	unknown := review.Verdict{Status: review.StatusClean, Reviewers: []review.Reviewer{{Name: "1-sonnet", Adapter: "claude", Status: review.StatusClean,
		Usage: &review.Usage{Prompts: 1, InputTokens: 5, OutputTokens: 1}, Cost: &review.Cost{USD: 0.01, Source: review.CostList, Price: "sonnet"}}}}
	out.Reset()
	writeReviewHuman(&out, unknown)
	data, err = json.Marshal(reviewValue(&unknown))
	if err != nil || !strings.Contains(out.String(), "  Billing unknown for claude: set how each login pays, slopcop config set review.billing.<adapter> subscription or metered\n") || !strings.Contains(string(data), `"billingUnknown":["claude"]`) {
		t.Fatalf("%q %s %v", out.String(), data, err)
	}
	if got := usd(12.5) + " " + usd(0) + " " + thousands(1234567) + " " + thousands(999); got != "$12.50 $0.00 1,234,567 999" {
		t.Fatal(got)
	}
}

// TestReviewReportsCoverage checks that each reviewer says how much of the
// change it opened, and that one whose coverage is not known says nothing.
func TestReviewReportsCoverage(t *testing.T) {
	verdict := review.Verdict{Status: review.StatusClean, Reviewers: []review.Reviewer{
		{Name: "1-terra", Status: review.StatusClean, Coverage: &review.Coverage{Files: 8, Opened: 1, ChangedLines: 90, OpenedLines: 12, NotOpened: []string{"a.go", "b.go", "c.go", "d.go", "e.go", "f.go", "g.go"}}},
		{Name: "2-sol", Status: review.StatusClean, Coverage: &review.Coverage{Files: 8, Opened: 8, ChangedLines: 90, OpenedLines: 90}},
		{Name: "3-opus", Status: review.StatusClean, Coverage: &review.Coverage{Files: 1, Opened: 1, ChangedLines: 3, OpenedLines: 3}},
		{Name: "4-flash", Status: review.StatusClean},
	}}
	var out bytes.Buffer
	writeReviewHuman(&out, verdict)
	for _, want := range []string{
		"    Coverage: opened 1 of 8 changed files, with 12 of the 90 changed lines\n    Not opened: a.go, b.go, c.go, d.go, e.go and 2 more\n",
		"    Coverage: opened all 8 changed files\n",
		"    Coverage: opened the 1 changed file\n",
	} {
		if strings.Count(out.String(), want) != 1 {
			t.Fatalf("want %q once: %q", want, out.String())
		}
	}
	if strings.Count(out.String(), "Coverage:") != 3 {
		t.Fatalf("a reviewer without coverage has a line: %q", out.String())
	}
	data, err := json.Marshal(reviewValue(&verdict))
	if err != nil || strings.Count(string(data), `"coverage":`) != 3 || !strings.Contains(string(data), `"notOpened":["a.go","b.go","c.go","d.go","e.go","f.go","g.go"]`) {
		t.Fatalf("%s %v", data, err)
	}
}

// TestReviewReportsTheSecondPass checks that a reviewer that looked twice
// says what its second look added, and a reviewer that was asked once says
// nothing about it.
func TestReviewReportsTheSecondPass(t *testing.T) {
	more := "- [P2] one `a.go:3`\nBody.\n- [P3] two `a.go:9`\nBody."
	verdict := review.Verdict{Status: review.StatusFindings, Reviewers: []review.Reviewer{
		{Name: "1-terra", Status: review.StatusFindings, Text: more, SecondPass: &review.SecondPass{Text: more}},
		{Name: "2-sol", Status: review.StatusFindings, Text: "- [P1] zero `a.go:1`\nBody.", SecondPass: &review.SecondPass{Text: "Also:\n- [P2] one `a.go:3`\nBody."}},
		{Name: "3-opus", Status: review.StatusClean, Text: review.CleanReply, SecondPass: &review.SecondPass{Text: review.CleanReply}},
		{Name: "4-sonnet", Status: review.StatusClean, Text: review.CleanReply, SecondPass: &review.SecondPass{Error: "context deadline exceeded"}},
		{Name: "5-flash", Status: review.StatusClean, Text: review.CleanReply},
	}}
	var out bytes.Buffer
	writeReviewHuman(&out, verdict)
	for _, want := range []string{
		"    Second pass: added 2 findings\n",
		"    Second pass: added 1 finding\n",
		"    Second pass: nothing to add\n",
		"    Second pass did not finish, so the first reply stands: context deadline exceeded\n",
	} {
		if strings.Count(out.String(), want) != 1 {
			t.Fatalf("want %q once: %q", want, out.String())
		}
	}
	if strings.Count(out.String(), "Second pass") != 4 {
		t.Fatalf("a reviewer asked once has a second-pass line: %q", out.String())
	}
	data, err := json.Marshal(reviewValue(&verdict))
	if err != nil || !strings.Contains(string(data), `"secondPass":{"error":"context deadline exceeded"}`) || strings.Count(string(data), `"secondPass"`) != 4 {
		t.Fatalf("%s %v", data, err)
	}
}

// Under per-change pricing the changes block decides the line, whatever
// credits say; without it the credits line is as it was.
func TestLowBalanceLinePrefersChanges(t *testing.T) {
	credits := &service.Credits{ChecksLeft: 3, Low: true}
	if got := LowBalanceLine(credits, nil); got != LowCreditsLine(credits) || got == "" {
		t.Errorf("credits only: %q", got)
	}
	left, included := 30.0, 150.0
	plenty := &service.Changes{Plan: "team", Status: "active", ChangesIncluded: &included, ChangesLeft: &left}
	if got := LowBalanceLine(credits, plenty); got != "" {
		t.Errorf("changes not low: %q", got)
	}
	paused := &service.Changes{Plan: "team", Status: "paused", RunOut: true, PlanURL: "https://slopcop.test/credits"}
	if got := LowBalanceLine(nil, paused); got != "slopcop: this workspace's plan is paused, so the static check of a change is skipped (neutral, not failed); a workspace owner picks a plan at https://slopcop.test/credits" {
		t.Errorf("paused: %q", got)
	}
	runOut := &service.Changes{Plan: "free", Status: "active", RunOut: true}
	if got := LowBalanceLine(nil, runOut); got != "slopcop: this workspace has no changes left on its plan this period: the static check of a new change is skipped (neutral, not failed) until the next period; a workspace owner can move to a paid plan on the Credits page in SlopCop" {
		t.Errorf("run out: %q", got)
	}
	runOut.Plan = "team"
	if got := LowBalanceLine(nil, runOut); !strings.HasSuffix(got, "; a workspace owner can change the plan, or add change credits, raise the spend cap, or both, as the Credits page shows, on the Credits page in SlopCop") {
		t.Errorf("run out on a paid plan: %q", got)
	}
}
