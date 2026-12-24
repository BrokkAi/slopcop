package service

import (
	"context"
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"net/http/httptest"
	"reflect"
	"strconv"
	"strings"
	"testing"
	"time"
)

func TestCheckSendsTheContractRequest(t *testing.T) {
	var captured map[string]any
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Method != http.MethodPost || r.URL.Path != "/v1/check" {
			t.Errorf("request = %s %s", r.Method, r.URL.Path)
		}
		if got := r.Header.Get("Authorization"); got != "Bearer secret" {
			t.Errorf("Authorization = %q", got)
		}
		if got := r.Header.Get("Content-Type"); got != "application/json" {
			t.Errorf("Content-Type = %q", got)
		}
		if err := json.NewDecoder(r.Body).Decode(&captured); err != nil {
			t.Errorf("decode request: %v", err)
		}
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write([]byte(`{
			"status": "findings",
			"baseCommit": "0123456789abcdef0123456789abcdef01234567",
			"applied": true,
			"summary": {"files": 1, "findings": 1, "incompletePolicies": 0, "failOn": "warning"},
			"findings": [{"policyId": "a.b", "severity": "warning", "certainty": "definite", "path": "main.go", "startLine": 3, "endLine": 3, "title": "avoid"}],
			"incomplete": []
		}`))
	}))
	defer server.Close()

	client, err := New(server.URL, "secret", "slopcop/test", 0)
	if err != nil {
		t.Fatalf("New: %v", err)
	}
	response, err := client.Check(context.Background(), Request{
		RepoURL:    "https://github.com/BrokkAi/slopcop",
		BaseCommit: "0123456789abcdef0123456789abcdef01234567",
		Change:     "ZGlmZiAtLWdpdA==",
		Selection:  &Selection{Files: []string{".slopcop/policies/x.rqlp"}},
		FailOn:     "warning",
	})
	if err != nil {
		t.Fatalf("Check: %v", err)
	}
	if response.Status != StatusFindings || response.ExitCode() != 1 {
		t.Fatalf("status = %q, exit = %d", response.Status, response.ExitCode())
	}
	if len(response.Findings) != 1 || response.Findings[0].PolicyID != "a.b" {
		t.Fatalf("findings = %+v", response.Findings)
	}

	for _, key := range []string{"repoUrl", "baseCommit", "change", "selection", "failOn"} {
		if _, ok := captured[key]; !ok {
			t.Errorf("request is missing %q", key)
		}
	}
	if len(captured) != 5 {
		t.Errorf("request carries unexpected fields: %v", captured)
	}
}

func TestCheckDecodesAnIncompleteResponse(t *testing.T) {
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write([]byte(`{
			"status": "incomplete",
			"baseCommit": "0123456789abcdef0123456789abcdef01234567",
			"applied": true,
			"summary": {"files": 1, "findings": 0, "incompletePolicies": 2, "incompletePolicyIds": ["acme.slow"], "omittedFindings": 7, "failOn": "finding"},
			"findings": [],
			"incomplete": [{"policyId": "acme.slow", "reason": "timed_out"}],
			"failure": "The analysis could not be completed."
		}`))
	}))
	defer server.Close()

	client, err := New(server.URL, "secret", "", 0)
	if err != nil {
		t.Fatalf("New: %v", err)
	}
	response, err := client.Check(context.Background(), Request{})
	if err != nil {
		t.Fatalf("Check: %v", err)
	}
	if response.ExitCode() != 2 || response.Failure != "The analysis could not be completed." {
		t.Fatalf("response = %+v", response)
	}
	if !reflect.DeepEqual(response.Incomplete, []IncompletePolicy{{PolicyID: "acme.slow", Reason: "timed_out"}}) {
		t.Fatalf("incomplete = %+v", response.Incomplete)
	}
	summary := response.Summary
	if summary.IncompletePolicies != 2 || summary.OmittedFindings != 7 || len(summary.IncompletePolicyIDs) != 1 {
		t.Fatalf("summary = %+v", summary)
	}
}

func TestCheckDecodesRunFailures(t *testing.T) {
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write([]byte(`{
			"status": "incomplete",
			"baseCommit": "0123456789abcdef0123456789abcdef01234567",
			"applied": true,
			"summary": {"files": 1, "incompletePolicies": 207, "incompletePolicyIds": ["acme.a"], "failOn": "finding"},
			"findings": [],
			"incomplete": [{"policyId": "acme.a", "reason": "unreliable", "detail": "type=incomplete reasons=analyzer_process_failed exit_code=137", "scope": "run"}],
			"runFailures": [{"reason": "unreliable", "detail": "type=incomplete reasons=analyzer_process_failed exit_code=137", "policies": 207}]
		}`))
	}))
	defer server.Close()

	client, err := New(server.URL, "secret", "", 0)
	if err != nil {
		t.Fatalf("New: %v", err)
	}
	response, err := client.Check(context.Background(), Request{})
	if err != nil {
		t.Fatalf("Check: %v", err)
	}
	const detail = "type=incomplete reasons=analyzer_process_failed exit_code=137"
	if want := (IncompletePolicy{PolicyID: "acme.a", Reason: "unreliable", Detail: detail, Scope: ScopeRun}); !reflect.DeepEqual(response.Incomplete, []IncompletePolicy{want}) {
		t.Fatalf("incomplete = %+v", response.Incomplete)
	}
	if want := (RunFailure{Reason: "unreliable", Detail: detail, Policies: 207}); len(response.RunFailures) != 1 || response.RunFailures[0] != want {
		t.Fatalf("runFailures = %+v", response.RunFailures)
	}
}

func TestCheckBoundsDeclaredReasons(t *testing.T) {
	const detail = `"detail": "type=inconclusive reasons=declared_inconclusive"`
	longest := strings.Repeat("a", maxDeclaredReasonBytes)
	for name, tc := range map[string]struct {
		field string
		want  DeclaredReasons
	}{
		"absent":         {``, nil},
		"sent":           {`, "declaredReasons": ["first", "second"]`, DeclaredReasons{"first", "second"}},
		"null":           {`, "declaredReasons": null`, nil},
		"malformed":      {`, "declaredReasons": {"a": 1}`, nil},
		"not strings":    {`, "declaredReasons": ["a", 1]`, nil},
		"too many":       {`, "declaredReasons": ["1", "2", "3", "4", "5"]`, DeclaredReasons{"1", "2", "3", "4"}},
		"longest":        {`, "declaredReasons": ["` + longest + `"]`, DeclaredReasons{longest}},
		"too long":       {`, "declaredReasons": ["` + longest + `b", "kept"]`, DeclaredReasons{"kept"}},
		"too many bytes": {`, "declaredReasons": ["` + strings.Repeat("é", 257) + `"]`, nil},
		"more lines":     {`, "declaredReasons": ["a\nb", "a\u2028b", "", " ", "kept"]`, DeclaredReasons{"kept"}},
	} {
		t.Run(name, func(t *testing.T) {
			payload := `{"status": "clean", "summary": {"newFindings": 0, "inconclusive": 1}, "inconclusive": [{"policyId": "acme.a", "reason": "inconclusive", ` + detail + tc.field + `}]}`
			response, _, err := checkAnswer(http.StatusOK, http.Header{}, []byte(payload))
			if err != nil {
				t.Fatalf("checkAnswer: %v", err)
			}
			if response.Status != StatusClean || len(response.Inconclusive) != 1 || response.Inconclusive[0].PolicyID != "acme.a" {
				t.Fatalf("response = %+v", response)
			}
			if got := response.Inconclusive[0].DeclaredReasons; !reflect.DeepEqual(got, tc.want) {
				t.Errorf("declaredReasons = %q, want %q", got, tc.want)
			}
		})
	}
}

func TestCheckFillsMissingLists(t *testing.T) {
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write([]byte(`{"status": "clean", "baseCommit": "0123456789abcdef0123456789abcdef01234567", "summary": {}}`))
	}))
	defer server.Close()

	client, err := New(server.URL, "secret", "", 0)
	if err != nil {
		t.Fatalf("New: %v", err)
	}
	response, err := client.Check(context.Background(), Request{})
	if err != nil {
		t.Fatalf("Check: %v", err)
	}
	if response.Findings == nil || response.Incomplete == nil || response.Summary.IncompletePolicyIDs == nil {
		t.Fatalf("a report would print null lists: %+v", response)
	}
}

func TestCheckDecodesTheClosedErrorContract(t *testing.T) {
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		w.WriteHeader(http.StatusConflict)
		_, _ = w.Write([]byte(`{
			"code": "base_not_found",
			"message": "The service does not have the base commit this change was made against.",
			"remedy": "Push the base commit, or rebase onto the upstream branch and retry.",
			"retryable": false
		}`))
	}))
	defer server.Close()

	client, err := New(server.URL, "secret", "", 0)
	if err != nil {
		t.Fatalf("New: %v", err)
	}
	_, err = client.Check(context.Background(), Request{
		RepoURL:    "https://github.com/BrokkAi/slopcop",
		BaseCommit: "0123456789abcdef0123456789abcdef01234567",
		Change:     "ZGlmZiAtLWdpdA==",
	})
	var serviceError *Error
	if !errors.As(err, &serviceError) {
		t.Fatalf("expected *Error, got %v", err)
	}
	if serviceError.Body.Code != "base_not_found" || serviceError.StatusCode != 409 {
		t.Fatalf("error = %+v", serviceError)
	}
	text := serviceError.RemedyText()
	for _, want := range []string{
		"The service does not have the base commit",
		"Push the base commit",
	} {
		if !strings.Contains(text, want) {
			t.Errorf("RemedyText() = %q, want %q", text, want)
		}
	}
}

func TestCheckOutOfCreditsNamesWhereToAddThem(t *testing.T) {
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		w.WriteHeader(http.StatusPaymentRequired)
		_, _ = w.Write([]byte(`{
			"code": "insufficient_credits",
			"message": "Your workspace is out of credits.",
			"remedy": "Add credits on the Credits page in SlopCop, then retry.",
			"retryable": false,
			"topUpUrl": "https://slopcop.com/credits"
		}`))
	}))
	defer server.Close()

	client, err := New(server.URL, "secret", "", 0)
	if err != nil {
		t.Fatalf("New: %v", err)
	}
	_, err = client.Check(context.Background(), Request{
		RepoURL:    "https://github.com/BrokkAi/slopcop",
		BaseCommit: "0123456789abcdef0123456789abcdef01234567",
		Change:     "ZGlmZiAtLWdpdA==",
	})
	var serviceError *Error
	if !errors.As(err, &serviceError) {
		t.Fatalf("expected *Error, got %v", err)
	}
	if serviceError.Body.Code != "insufficient_credits" || serviceError.StatusCode != http.StatusPaymentRequired {
		t.Fatalf("error = %+v", serviceError)
	}
	want := "Your workspace is out of credits.\nAdd credits on the Credits page in SlopCop, then retry.\nhttps://slopcop.com/credits"
	if text := serviceError.RemedyText(); text != want {
		t.Errorf("RemedyText() = %q, want %q", text, want)
	}
}

func TestCheckUnexpectedResponse(t *testing.T) {
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		http.Error(w, "not found", http.StatusNotFound)
	}))
	defer server.Close()

	client, err := New(server.URL, "", "", 0)
	if err != nil {
		t.Fatalf("New: %v", err)
	}
	_, err = client.Check(context.Background(), Request{})
	var serviceError *Error
	if !errors.As(err, &serviceError) {
		t.Fatalf("expected *Error, got %v", err)
	}
	if serviceError.StatusCode != http.StatusNotFound {
		t.Fatalf("status = %d", serviceError.StatusCode)
	}
	if serviceError.Error() == "" {
		t.Fatal("expected a printable error")
	}
}

func TestCheckReadsTheNewFindingSplit(t *testing.T) {
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write([]byte(`{
			"status": "findings",
			"baseCommit": "0123456789abcdef0123456789abcdef01234567",
			"summary": {"files": 1, "findings": 2, "newFindings": 1, "existingFindings": 1, "failOn": "finding"},
			"findings": [
				{"policyId": "a", "severity": "warning", "certainty": "definite", "path": "x.go", "startLine": 1, "endLine": 1, "title": "t", "new": true},
				{"policyId": "b", "severity": "error", "certainty": "definite", "path": "x.go", "startLine": 9, "endLine": 9, "title": "u", "new": false}
			]
		}`))
	}))
	defer server.Close()

	client, err := New(server.URL, "secret", "", 0)
	if err != nil {
		t.Fatalf("New: %v", err)
	}
	response, err := client.Check(context.Background(), Request{})
	if err != nil {
		t.Fatalf("Check: %v", err)
	}
	if !response.Findings[0].New || response.Findings[1].New ||
		response.Summary.NewFindings != 1 || response.Summary.ExistingFindings != 1 {
		t.Fatalf("response = %+v", response)
	}
}

func TestCheckAsksAgainUntilTheCheckFinishes(t *testing.T) {
	requests := 0
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		requests++
		// A service from before checkId is asked with the same request.
		if r.Method != http.MethodPost || r.URL.Path != "/v1/check" {
			t.Errorf("request = %s %s", r.Method, r.URL.Path)
		}
		w.Header().Set("Content-Type", "application/json")
		if requests < 3 {
			w.Header().Set("Retry-After", "7")
			w.WriteHeader(http.StatusServiceUnavailable)
			_, _ = w.Write([]byte(`{"code": "check_running", "message": "Still running.", "remedy": "Wait.", "retryable": true}`))
			return
		}
		_, _ = w.Write([]byte(`{"status": "clean", "baseCommit": "0123456789abcdef0123456789abcdef01234567", "summary": {}}`))
	}))
	defer server.Close()

	client, err := New(server.URL, "secret", "", 0)
	if err != nil {
		t.Fatalf("New: %v", err)
	}
	var waits []time.Duration
	client.wait = func(_ context.Context, delay time.Duration) error {
		waits = append(waits, delay)
		return nil
	}
	response, err := client.Check(context.Background(), Request{})
	if err != nil || response.Status != StatusClean {
		t.Fatalf("Check = %+v, %v", response, err)
	}
	if requests != 3 || len(waits) != 2 || waits[0] != 7*time.Second {
		t.Fatalf("requests = %d, waits = %v", requests, waits)
	}

	// When the wait would pass the deadline, the check is pending.
	requests = 0
	ctx, cancel := context.WithTimeout(context.Background(), 3*time.Second)
	defer cancel()
	_, err = client.Check(ctx, Request{})
	var pending *Pending
	if !errors.As(err, &pending) {
		t.Fatalf("expected *Pending, got %v", err)
	}
	if pending.RetryAfter != 7 || pending.RemedyText() != "Still running.\nWait." || requests != 1 {
		t.Fatalf("pending = %+v, requests = %d", pending, requests)
	}
}

func TestCheckWaitsByIDWithoutSendingTheChangeAgain(t *testing.T) {
	const checkID = "6f1c2a7e-3b4d-4e5f-8a9b-0c1d2e3f4a5b"
	var seen []string
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		body, _ := io.ReadAll(r.Body)
		seen = append(seen, r.Method+" "+r.URL.RequestURI())
		if r.Method == http.MethodGet && len(body) != 0 {
			t.Errorf("a wait by id sent a body: %q", body)
		}
		w.Header().Set("Content-Type", "application/json")
		if len(seen) < 3 {
			w.Header().Set("Retry-After", "5")
			w.WriteHeader(http.StatusServiceUnavailable)
			_, _ = w.Write([]byte(`{"code": "check_running", "message": "Still running.", "remedy": "Wait.", "retryable": true, "checkId": "` + checkID + `"}`))
			return
		}
		_, _ = w.Write([]byte(`{"checkId": "` + checkID + `", "status": "clean", "baseCommit": "0123456789abcdef0123456789abcdef01234567", "summary": {}}`))
	}))
	defer server.Close()

	client, err := New(server.URL, "secret", "", 0)
	if err != nil {
		t.Fatalf("New: %v", err)
	}
	client.wait = func(context.Context, time.Duration) error { return nil }
	response, err := client.Check(context.Background(), Request{Change: "ZGlmZg==", FailOn: "error"})
	if err != nil || response.Status != StatusClean || response.CheckID != checkID {
		t.Fatalf("Check = %+v, %v", response, err)
	}
	want := []string{
		"POST /v1/check",
		"GET /v1/check/" + checkID + "?failOn=error",
		"GET /v1/check/" + checkID + "?failOn=error",
	}
	if strings.Join(seen, "\n") != strings.Join(want, "\n") {
		t.Fatalf("requests = %q", seen)
	}
}

func TestCheckSendsTheChangeAgainWhenTheServiceLosesTheID(t *testing.T) {
	const checkID = "6f1c2a7e-3b4d-4e5f-8a9b-0c1d2e3f4a5b"
	var seen []string
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		seen = append(seen, r.Method+" "+r.URL.Path)
		w.Header().Set("Content-Type", "application/json")
		switch {
		case r.Method == http.MethodGet:
			w.WriteHeader(http.StatusNotFound)
			_, _ = w.Write([]byte(`{"code": "check_not_found", "retryable": false}`))
		case len(seen) < 4:
			w.WriteHeader(http.StatusServiceUnavailable)
			_, _ = w.Write([]byte(`{"code": "check_running", "message": "Still running.", "remedy": "Wait.", "retryable": true, "checkId": "` + checkID + `"}`))
		default:
			_, _ = w.Write([]byte(`{"status": "clean", "baseCommit": "0123456789abcdef0123456789abcdef01234567", "summary": {}}`))
		}
	}))
	defer server.Close()

	client, err := New(server.URL, "secret", "", 0)
	if err != nil {
		t.Fatalf("New: %v", err)
	}
	client.wait = func(context.Context, time.Duration) error { return nil }
	response, err := client.Check(context.Background(), Request{})
	if err != nil || response.Status != StatusClean {
		t.Fatalf("Check = %+v, %v", response, err)
	}
	// The lost id sends the change at once, and the rest of the wait keeps
	// sending it.
	want := []string{"POST /v1/check", "GET /v1/check/" + checkID, "POST /v1/check", "POST /v1/check"}
	if strings.Join(seen, "\n") != strings.Join(want, "\n") {
		t.Fatalf("requests = %q", seen)
	}
}

func TestNewValidatesTheServiceURL(t *testing.T) {
	for _, raw := range []string{"", "ftp://example.com", "http://example.com", "not a url"} {
		if _, err := New(raw, "", "", 0); err == nil {
			t.Errorf("New(%q) accepted an unusable URL", raw)
		}
	}
	for _, raw := range []string{"https://example.com", "http://localhost:8080", "http://127.0.0.1:9"} {
		if _, err := New(raw, "", "", 0); err != nil {
			t.Errorf("New(%q): %v", raw, err)
		}
	}
}

func TestIgnoreFillsInAnUnexplainedFindingNotFound(t *testing.T) {
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != "/v1/ignore" {
			t.Errorf("path = %s", r.URL.Path)
		}
		w.WriteHeader(http.StatusNotFound)
		_, _ = w.Write([]byte(`{"code": "finding_not_found", "retryable": false}`))
	}))
	defer server.Close()

	client, err := New(server.URL, "secret", "", 0)
	if err != nil {
		t.Fatalf("New: %v", err)
	}
	_, err = client.Ignore(context.Background(), "0f8fad5b-d9cb-469f-a165-70867728950e")
	var serviceError *Error
	if !errors.As(err, &serviceError) {
		t.Fatalf("expected *Error, got %v", err)
	}
	want := "SlopCop has no such finding for this login.\nUse a finding id from a check you ran with this login."
	if serviceError.Body.Code != "finding_not_found" || serviceError.RemedyText() != want {
		t.Errorf("error = %+v", serviceError)
	}
}

func TestUnignoreFillsInAnUnexplainedFindingNotFound(t *testing.T) {
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Method != http.MethodPost || r.URL.Path != "/v1/unignore" {
			t.Errorf("request = %s %s", r.Method, r.URL.Path)
		}
		w.WriteHeader(http.StatusNotFound)
		_, _ = w.Write([]byte(`{"code": "finding_not_found", "retryable": false}`))
	}))
	defer server.Close()

	client, err := New(server.URL, "secret", "", 0)
	if err != nil {
		t.Fatalf("New: %v", err)
	}
	_, err = client.Unignore(context.Background(), "0f8fad5b-d9cb-469f-a165-70867728950e")
	var serviceError *Error
	if !errors.As(err, &serviceError) {
		t.Fatalf("expected *Error, got %v", err)
	}
	want := "SlopCop has no such finding for this login.\nUse a finding id from a check you ran with this login."
	if serviceError.Body.Code != "finding_not_found" || serviceError.RemedyText() != want {
		t.Errorf("error = %+v", serviceError)
	}
}

func TestUnignoreFillsInAnOmittedFindingID(t *testing.T) {
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		_, _ = w.Write([]byte(`{"status": "unignored"}`))
	}))
	defer server.Close()

	client, err := New(server.URL, "secret", "", 0)
	if err != nil {
		t.Fatalf("New: %v", err)
	}
	response, err := client.Unignore(context.Background(), "0f8fad5b-d9cb-469f-a165-70867728950e")
	if err != nil {
		t.Fatalf("Unignore: %v", err)
	}
	if response.FindingID != "0f8fad5b-d9cb-469f-a165-70867728950e" || response.Status != "unignored" {
		t.Errorf("response = %+v", response)
	}
}

func TestCheckReadsTheFindingID(t *testing.T) {
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		_, _ = w.Write([]byte(`{
			"status": "findings",
			"summary": {"newFindings": 2},
			"findings": [
				{"id": "0f8fad5b-d9cb-469f-a165-70867728950e", "policyId": "a", "new": true},
				{"policyId": "b", "new": true}
			]
		}`))
	}))
	defer server.Close()

	client, err := New(server.URL, "", "", 0)
	if err != nil {
		t.Fatalf("New: %v", err)
	}
	response, err := client.Check(context.Background(), Request{})
	if err != nil {
		t.Fatalf("Check: %v", err)
	}
	if response.Findings[0].ID != "0f8fad5b-d9cb-469f-a165-70867728950e" || response.Findings[1].ID != "" {
		t.Errorf("findings = %+v", response.Findings)
	}
}

func TestCheckReadsAMatchToAnEarlierIgnore(t *testing.T) {
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		_, _ = w.Write([]byte(`{
			"status": "findings",
			"summary": {"newFindings": 2, "remappedIgnores": 1},
			"findings": [
				{"id": "98a2d745-fa33-467b-8289-2a9f3d05a0c8", "policyId": "a", "new": true, "previouslyIgnored": "f5a9bad1-80ab-4a38-9351-4131e05d1682"},
				{"id": "0f8fad5b-d9cb-469f-a165-70867728950e", "policyId": "b", "new": true}
			]
		}`))
	}))
	defer server.Close()

	client, err := New(server.URL, "", "", 0)
	if err != nil {
		t.Fatalf("New: %v", err)
	}
	response, err := client.Check(context.Background(), Request{})
	if err != nil {
		t.Fatalf("Check: %v", err)
	}
	if response.Summary.RemappedIgnores != 1 ||
		response.Findings[0].PreviouslyIgnored != "f5a9bad1-80ab-4a38-9351-4131e05d1682" ||
		response.Findings[1].PreviouslyIgnored != "" {
		t.Errorf("response = %+v", response)
	}
}

func TestOnlyPersonCodesNeedAPerson(t *testing.T) {
	for code, want := range map[string]bool{
		"repository_add_unconfirmed": true,
		"repository_not_allowed":     true,
		"insufficient_credits":       true,
		"auth_expired":               true,
		"bitbucket_not_added":        true,
		"bitbucket_not_connected":    true,
		"gitlab_not_connected":       true,
		"gitlab_login_required":      true,
		"base_not_found":             false,
		"payload_too_large":          false,
		"service_unavailable":        false,
		"":                           false,
	} {
		failure := &Error{Body: ErrorBody{Code: code}}
		if got := failure.NeedsPerson(); got != want {
			t.Errorf("NeedsPerson(%q) = %v, want %v", code, got, want)
		}
	}
}

func TestEveryResponseReportsTheLatestVersion(t *testing.T) {
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		w.Header().Set("SlopCop-Latest-Version", " v0.0.9 ")
		w.WriteHeader(http.StatusUpgradeRequired)
		_, _ = w.Write([]byte(`{"code": "client_outdated", "retryable": false}`))
	}))
	defer server.Close()

	client, err := New(server.URL, "secret", "", 0)
	if err != nil {
		t.Fatalf("New: %v", err)
	}
	var reported []string
	client.LatestVersion = func(latest string) { reported = append(reported, latest) }
	_, err = client.Ignore(context.Background(), "0f8fad5b-d9cb-469f-a165-70867728950e")
	if len(reported) != 1 || reported[0] != "v0.0.9" {
		t.Errorf("reported = %q", reported)
	}
	var serviceError *Error
	if !errors.As(err, &serviceError) {
		t.Fatalf("expected *Error, got %v", err)
	}
	want := "This version of slopcop is older than the check service accepts.\n" +
		"Upgrade slopcop to the latest release, then retry: https://github.com/BrokkAi/slopcop#install"
	if serviceError.RemedyText() != want || serviceError.NeedsPerson() {
		t.Errorf("error = %+v", serviceError)
	}
}

func TestARedirectToAnotherOriginIsRefused(t *testing.T) {
	var elsewhereHits int
	elsewhere := httptest.NewServer(http.HandlerFunc(func(http.ResponseWriter, *http.Request) {
		elsewhereHits++
	}))
	defer elsewhere.Close()
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/v1/whoami":
			// Kept: the same origin under another path.
			http.Redirect(w, r, "/moved", http.StatusTemporaryRedirect)
		case "/moved":
			if r.Header.Get("Authorization") != "Bearer secret" {
				t.Errorf("authorization = %q", r.Header.Get("Authorization"))
			}
			w.Header().Set("Content-Type", "application/json")
			_, _ = w.Write([]byte(`{"plan": "free"}`))
		default:
			http.Redirect(w, r, elsewhere.URL+r.URL.Path, http.StatusTemporaryRedirect)
		}
	}))
	defer server.Close()

	client, err := New(server.URL, "secret", "slopcop/test", time.Second)
	if err != nil {
		t.Fatal(err)
	}
	if whoami, err := client.Whoami(context.Background()); err != nil || whoami.Plan != "free" {
		t.Fatalf("same-origin redirect: plan = %q, err = %v", whoami.Plan, err)
	}
	_, err = client.Repositories(context.Background())
	if !errors.Is(err, errRedirectedAway) || !strings.Contains(err.Error(), elsewhere.URL) {
		t.Fatalf("err = %v", err)
	}
	if elsewhereHits != 0 {
		t.Fatalf("the request followed the redirect %d times", elsewhereHits)
	}
}

func TestCheckNamesAnUploadAProxyRefusedAsTooLarge(t *testing.T) {
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		w.WriteHeader(http.StatusRequestEntityTooLarge)
		_, _ = w.Write([]byte("<html><center><h1>413 Payload Too Large</h1></center></html>"))
	}))
	defer server.Close()

	client, err := New(server.URL, "secret", "", 0)
	if err != nil {
		t.Fatalf("New: %v", err)
	}
	request := Request{Change: strings.Repeat("A", 1000)}
	_, err = client.Check(context.Background(), request)
	var failure *Error
	if !errors.As(err, &failure) {
		t.Fatalf("Check error = %v; want *Error", err)
	}
	sent, _ := json.Marshal(request)
	body := failure.Body
	if body.Code != "payload_too_large" || body.Retryable ||
		!strings.Contains(body.Message, strconv.Itoa(len(sent))+" bytes") ||
		!strings.Contains(body.Remedy, "[check] exclude") || strings.Contains(body.Remedy, "<html>") {
		t.Fatalf("413 failure = %+v", body)
	}
}

func TestCheckKeepsTheServicesOwnTooLargeAnswer(t *testing.T) {
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		w.WriteHeader(http.StatusRequestEntityTooLarge)
		_, _ = w.Write([]byte(`{"code":"payload_too_large","message":"The change touches too many files.","remedy":"Check a smaller change.","retryable":false}`))
	}))
	defer server.Close()

	client, err := New(server.URL, "secret", "", 0)
	if err != nil {
		t.Fatalf("New: %v", err)
	}
	_, err = client.Check(context.Background(), Request{})
	var failure *Error
	if !errors.As(err, &failure) || failure.Body.Message != "The change touches too many files." {
		t.Fatalf("Check error = %v; want the service's own answer", err)
	}
}

func TestUnreachableServiceIsRetryable(t *testing.T) {
	server := httptest.NewServer(http.HandlerFunc(func(http.ResponseWriter, *http.Request) {}))
	baseURL := server.URL
	server.Close()
	waits := 0
	client := &Client{BaseURL: baseURL, wait: func(context.Context, time.Duration) error { waits++; return nil }}
	_, err := client.Check(context.Background(), Request{})
	// It asks again a bounded number of times, then gives up.
	if waits != maxDroppedAsks {
		t.Fatalf("waits = %d, want %d", waits, maxDroppedAsks)
	}
	var serviceError *Error
	if !errors.As(err, &serviceError) {
		t.Fatalf("err = %#v, want *Error", err)
	}
	body := serviceError.Body
	if body.Code != ServiceUnreachable || !body.Retryable || body.Remedy == "" || !strings.Contains(body.Message, baseURL) || serviceError.NeedsPerson() {
		t.Fatalf("body = %+v", body)
	}
	if serviceError.Unwrap() == nil {
		t.Fatal("transport error not kept")
	}
}

func TestCanceledRequestIsNotUnreachable(t *testing.T) {
	server := httptest.NewServer(http.HandlerFunc(func(http.ResponseWriter, *http.Request) {}))
	defer server.Close()
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	_, err := (&Client{BaseURL: server.URL}).Check(ctx, Request{})
	var serviceError *Error
	if errors.As(err, &serviceError) {
		t.Fatalf("canceled request reported as %+v", serviceError.Body)
	}
}

func TestRefusedRedirectIsNotUnreachable(t *testing.T) {
	away := httptest.NewServer(http.HandlerFunc(func(http.ResponseWriter, *http.Request) {}))
	defer away.Close()
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		http.Redirect(w, r, away.URL+r.URL.Path, http.StatusTemporaryRedirect)
	}))
	defer server.Close()
	_, err := (&Client{BaseURL: server.URL}).Check(context.Background(), Request{})
	var serviceError *Error
	if err == nil || errors.As(err, &serviceError) || !errors.Is(err, errRedirectedAway) {
		t.Fatalf("err = %v", err)
	}
}

func TestDroppedResponseBodyIsUnreachable(t *testing.T) {
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		w.Header().Set("Content-Length", "100")
		w.WriteHeader(http.StatusOK)
		_, _ = w.Write([]byte(`{"status"`))
		conn, _, err := http.NewResponseController(w).Hijack()
		if err == nil {
			conn.Close()
		}
	}))
	defer server.Close()
	client := &Client{BaseURL: server.URL, wait: func(context.Context, time.Duration) error { return nil }}
	_, err := client.Check(context.Background(), Request{})
	var serviceError *Error
	if !errors.As(err, &serviceError) || serviceError.Body.Code != ServiceUnreachable {
		t.Fatalf("err = %v", err)
	}
}

// A refusal keeps the wait its Retry-After names, in seconds or as a date,
// unbounded, and says it in the remedy text.
func TestErrorKeepsTheNamedRetryAfter(t *testing.T) {
	now := time.Date(2026, 12, 1, 12, 0, 0, 0, time.UTC)
	for _, tc := range []struct {
		header string
		want   time.Duration
	}{
		{"", 0},
		{"900", 15 * time.Minute},
		{"-3", 0},
		{"soon", 0},
		{now.Add(2 * time.Minute).Format(http.TimeFormat), 2 * time.Minute},
		{now.Add(-time.Minute).Format(http.TimeFormat), 0},
	} {
		header := http.Header{}
		if tc.header != "" {
			header.Set("Retry-After", tc.header)
		}
		if got := namedRetryAfter(header, now); got != tc.want {
			t.Errorf("Retry-After %q = %v, want %v", tc.header, got, tc.want)
		}
	}
	header := http.Header{"Retry-After": {"45"}}
	failure := decodeError(http.StatusTooManyRequests, header,
		[]byte(`{"code":"rate_limited","message":"This check was rate limited.","remedy":"Wait and retry.","retryable":true}`))
	if failure.RetryAfterSeconds() != 45 {
		t.Errorf("RetryAfterSeconds = %d", failure.RetryAfterSeconds())
	}
	if want := "This check was rate limited.\nWait and retry.\nThe service asks to wait 45 seconds before trying again."; failure.RemedyText() != want {
		t.Errorf("RemedyText = %q", failure.RemedyText())
	}
}

// A check the service accepted is still running when asking for it is
// rate-limited: the service may yet report findings, so it is pending, with
// the wait the service named, not a refusal an override could accept.
func TestRateLimitedPollOfAnAcceptedCheckIsPending(t *testing.T) {
	const checkID = "6f1c2a7e-3b4d-4e5f-8a9b-0c1d2e3f4a5b"
	asked := 0
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		asked++
		w.Header().Set("Content-Type", "application/json")
		if asked == 1 {
			w.Header().Set("Retry-After", "5")
			w.WriteHeader(http.StatusServiceUnavailable)
			_, _ = w.Write([]byte(`{"code": "check_running", "message": "Still running.", "remedy": "Wait.", "retryable": true, "checkId": "` + checkID + `"}`))
			return
		}
		w.Header().Set("Retry-After", "40")
		w.WriteHeader(http.StatusTooManyRequests)
		_, _ = w.Write([]byte(`{"code": "rate_limited", "message": "Too many requests.", "remedy": "Wait and retry.", "retryable": true}`))
	}))
	defer server.Close()
	client, err := New(server.URL, "secret", "", 0)
	if err != nil {
		t.Fatalf("New: %v", err)
	}
	client.wait = func(context.Context, time.Duration) error { return nil }
	_, err = client.Check(context.Background(), Request{Change: "ZGlmZg=="})
	var pending *Pending
	if !errors.As(err, &pending) || pending.RetryAfter != 40 {
		t.Fatalf("Check error = %#v, want pending after 40 seconds", err)
	}
	if asked != 2 {
		t.Errorf("asked %d times", asked)
	}
}

// dropConnection closes the connection without an answer, as a server does
// when a deploy stops it mid-wait.
func dropConnection(t *testing.T, w http.ResponseWriter) {
	t.Helper()
	conn, _, err := http.NewResponseController(w).Hijack()
	if err != nil {
		t.Fatalf("hijack: %v", err)
	}
	conn.Close()
}

const cleanCheck = `{"status": "clean", "baseCommit": "0123456789abcdef0123456789abcdef01234567", "summary": {}}`

func TestCheckAsksAgainWhenADeployDropsTheConnection(t *testing.T) {
	requests := 0
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		requests++
		if requests == 1 {
			dropConnection(t, w)
			return
		}
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write([]byte(cleanCheck))
	}))
	defer server.Close()

	var waits []time.Duration
	client := &Client{BaseURL: server.URL, wait: func(_ context.Context, delay time.Duration) error {
		waits = append(waits, delay)
		return nil
	}}
	response, err := client.Check(context.Background(), Request{})
	if err != nil || response.Status != StatusClean {
		t.Fatalf("Check = %+v, %v", response, err)
	}
	if requests != 2 || len(waits) != 1 || waits[0] != defaultRetryAfter {
		t.Fatalf("requests = %d, waits = %v", requests, waits)
	}
}

func TestCheckRidesOutAGatewayErrorBetweenRunningAnswers(t *testing.T) {
	const checkID = "6f1c2a7e-3b4d-4e5f-8a9b-0c1d2e3f4a5b"
	var seen []string
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		seen = append(seen, r.Method+" "+r.URL.Path)
		switch len(seen) {
		case 1:
			w.Header().Set("Content-Type", "application/json")
			w.WriteHeader(http.StatusServiceUnavailable)
			_, _ = w.Write([]byte(`{"code": "check_running", "message": "Still running.", "retryable": true, "checkId": "` + checkID + `"}`))
		case 2:
			// The gateway's own answer while the server behind it restarts.
			w.Header().Set("Retry-After", "2")
			w.WriteHeader(http.StatusBadGateway)
			_, _ = w.Write([]byte("upstream connect error or disconnect/reset before headers"))
		case 3:
			// A gateway with no server ready behind it yet.
			w.WriteHeader(http.StatusServiceUnavailable)
			_, _ = w.Write([]byte("no healthy upstream"))
		default:
			w.Header().Set("Content-Type", "application/json")
			_, _ = w.Write([]byte(cleanCheck))
		}
	}))
	defer server.Close()

	var waits []time.Duration
	client := &Client{BaseURL: server.URL, wait: func(_ context.Context, delay time.Duration) error {
		waits = append(waits, delay)
		return nil
	}}
	response, err := client.Check(context.Background(), Request{Change: "ZGlmZg=="})
	if err != nil || response.Status != StatusClean {
		t.Fatalf("Check = %+v, %v", response, err)
	}
	// Every ask after the first is by id: the change is never sent again.
	want := []string{"POST /v1/check", "GET /v1/check/" + checkID, "GET /v1/check/" + checkID, "GET /v1/check/" + checkID}
	if strings.Join(seen, "\n") != strings.Join(want, "\n") {
		t.Fatalf("requests = %q", seen)
	}
	if len(waits) != 3 || waits[1] != 2*time.Second || waits[2] != defaultRetryAfter {
		t.Fatalf("waits = %v", waits)
	}
}

func TestCheckGivesUpAfterTooManyDroppedAsksInARow(t *testing.T) {
	requests := 0
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		requests++
		w.WriteHeader(http.StatusGatewayTimeout)
	}))
	defer server.Close()

	client := &Client{BaseURL: server.URL, wait: func(context.Context, time.Duration) error { return nil }}
	_, err := client.Check(context.Background(), Request{})
	var serviceError *Error
	if !errors.As(err, &serviceError) || serviceError.StatusCode != http.StatusGatewayTimeout {
		t.Fatalf("err = %v", err)
	}
	if requests != maxDroppedAsks+1 {
		t.Fatalf("requests = %d, want %d", requests, maxDroppedAsks+1)
	}
}

func TestCheckDoesNotRetryTheServicesOwnRefusal(t *testing.T) {
	requests := 0
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		requests++
		w.Header().Set("Content-Type", "application/json")
		w.WriteHeader(http.StatusServiceUnavailable)
		_, _ = w.Write([]byte(`{"code": "analysis_unavailable", "message": "Not now.", "remedy": "Later."}`))
	}))
	defer server.Close()

	client := &Client{BaseURL: server.URL, wait: func(context.Context, time.Duration) error {
		t.Fatal("waited on the service's own refusal")
		return nil
	}}
	_, err := client.Check(context.Background(), Request{})
	var serviceError *Error
	if !errors.As(err, &serviceError) || serviceError.Body.Code != "analysis_unavailable" || requests != 1 {
		t.Fatalf("err = %v, requests = %d", err, requests)
	}
}

func TestCheckDroppedAfterAcceptanceAtTheDeadlineIsPending(t *testing.T) {
	requests := 0
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		requests++
		if requests == 1 {
			w.Header().Set("Content-Type", "application/json")
			w.Header().Set("Retry-After", "1")
			w.WriteHeader(http.StatusServiceUnavailable)
			_, _ = w.Write([]byte(`{"code": "check_running", "message": "Still running.", "retryable": true}`))
			return
		}
		dropConnection(t, w)
	}))
	defer server.Close()

	ctx, cancel := context.WithTimeout(context.Background(), 3*time.Second)
	defer cancel()
	client := &Client{BaseURL: server.URL, wait: func(context.Context, time.Duration) error { return nil }}
	_, err := client.Check(ctx, Request{})
	var pending *Pending
	if !errors.As(err, &pending) {
		t.Fatalf("err = %v, want *Pending: the service has the check", err)
	}
}

// freePacer lets every request go at once.
type freePacer struct{ limited []time.Duration }

func (*freePacer) Wait(context.Context) error   { return nil }
func (p *freePacer) Limited(wait time.Duration) { p.limited = append(p.limited, wait) }

// A send of the change that got no answer may have started the check, so a
// rate limit that then outlasts the wait leaves it pending, not "not started".
func TestPacedCheckAfterADroppedSendIsNotCalledUnstarted(t *testing.T) {
	asked := 0
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		asked++
		if asked == 1 {
			dropConnection(t, w)
			return
		}
		w.Header().Set("Content-Type", "application/json")
		w.Header().Set("Retry-After", "300")
		w.WriteHeader(http.StatusTooManyRequests)
		_, _ = w.Write([]byte(`{"code":"rate_limited","message":"Too many requests.","remedy":"Wait.","retryable":true}`))
	}))
	defer server.Close()
	client, err := New(server.URL, "secret", "", 0)
	if err != nil {
		t.Fatal(err)
	}
	client.wait = func(context.Context, time.Duration) error { return nil }
	pacer := &freePacer{}
	client.Pacer = pacer
	ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
	defer cancel()
	_, err = client.Check(ctx, Request{Change: "ZGlmZg=="})
	var pending *Pending
	if !errors.As(err, &pending) || pending.NotStarted {
		t.Fatalf("Check error = %#v, want pending that may have started", err)
	}
	if asked != 2 || len(pacer.limited) != 1 || pacer.limited[0] != 300*time.Second {
		t.Errorf("asked %d times, pacer told %v", asked, pacer.limited)
	}
}

// Without a dropped send, a rate limit that outlasts the wait means the
// check never started.
func TestPacedCheckStillRateLimitedAtTheDeadlineNeverStarted(t *testing.T) {
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		w.Header().Set("Retry-After", "300")
		w.WriteHeader(http.StatusTooManyRequests)
		_, _ = w.Write([]byte(`{"code":"rate_limited","message":"Too many requests.","remedy":"Wait.","retryable":true}`))
	}))
	defer server.Close()
	client, err := New(server.URL, "secret", "", 0)
	if err != nil {
		t.Fatal(err)
	}
	client.Pacer = &freePacer{}
	ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
	defer cancel()
	_, err = client.Check(ctx, Request{Change: "ZGlmZg=="})
	var pending *Pending
	if !errors.As(err, &pending) || !pending.NotStarted || pending.RetryAfter != 300 {
		t.Fatalf("Check error = %#v, want a check that never started", err)
	}
}

// Dropped asks separated by rate_limited answers are not in a row, so they
// never use up maxDroppedAsks.
func TestPacedCheckCountsOnlyDroppedAsksInARow(t *testing.T) {
	asked := 0
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		asked++
		w.Header().Set("Content-Type", "application/json")
		switch {
		case asked > 2*(maxDroppedAsks+1):
			_, _ = w.Write([]byte(`{"status":"clean","applied":true,"summary":{"newFindings":0},"findings":[],"incomplete":[]}`))
		case asked%2 == 1:
			dropConnection(t, w)
		default:
			w.Header().Set("Retry-After", "1")
			w.WriteHeader(http.StatusTooManyRequests)
			_, _ = w.Write([]byte(`{"code":"rate_limited","message":"Too many requests.","remedy":"Wait.","retryable":true}`))
		}
	}))
	defer server.Close()
	client, err := New(server.URL, "secret", "", 0)
	if err != nil {
		t.Fatal(err)
	}
	client.wait = func(context.Context, time.Duration) error { return nil }
	client.Pacer = &freePacer{}
	response, err := client.Check(context.Background(), Request{Change: "ZGlmZg=="})
	if err != nil || response.Status != "clean" {
		t.Fatalf("Check = %+v, %v after %d asks", response, err, asked)
	}
}
