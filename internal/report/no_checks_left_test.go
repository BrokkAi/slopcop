package report

import (
	"bytes"
	"encoding/json"
	"strings"
	"testing"

	"github.com/BrokkAi/slopcop/internal/review"
)

func noChecksLeftSkip() Skipped {
	return Skipped{
		Code: NoChecksLeftCode, State: "out-of-checks", Repository: "https://github.com/Acme/widgets",
		Message:  "Your SlopCop workspace has no checks left, so the static check was skipped. The local review still ran, and its result is this check's result.",
		Remedy:   "Add checks or upgrade at https://slopcop.test/credits",
		TopUpURL: "https://slopcop.test/credits",
	}
}

// The JSON report of a static check skipped for a workspace out of checks
// carries its own code, the remedy and the link, beside the review.
func TestNoChecksLeftSkipJSON(t *testing.T) {
	var out bytes.Buffer
	options := Options{Status: "skipped", Approved: true, Review: &review.Verdict{Status: review.StatusClean}}
	if err := WriteSkipped(&out, noChecksLeftSkip(), FormatJSON, options); err != nil {
		t.Fatal(err)
	}
	var doc map[string]any
	if err := json.Unmarshal(out.Bytes(), &doc); err != nil {
		t.Fatalf("%v: %s", err, out.String())
	}
	for key, want := range map[string]any{
		"status": "skipped", "approved": true, "code": "no_checks_left", "state": "out-of-checks",
		"remedy": "Add checks or upgrade at https://slopcop.test/credits", "topUpUrl": "https://slopcop.test/credits",
	} {
		if doc[key] != want {
			t.Errorf("%s = %v, want %v", key, doc[key], want)
		}
	}
	if _, has := doc["review"]; !has {
		t.Errorf("no review beside the skip: %s", out.String())
	}

	// Another skip keeps its shape: no remedy and no link.
	out.Reset()
	if err := WriteSkipped(&out, Skipped{Code: "repository_not_enabled", State: "disabled", Message: "Skipped."}, FormatJSON, Options{}); err != nil {
		t.Fatal(err)
	}
	if strings.Contains(out.String(), "remedy") || strings.Contains(out.String(), "topUpUrl") {
		t.Errorf("a skip with no remedy prints one: %s", out.String())
	}
}

// The text report says the static check was skipped, why, and where to add
// checks; the other skips still print nothing of their own.
func TestNoChecksLeftSkipText(t *testing.T) {
	var out bytes.Buffer
	if err := WriteSkipped(&out, noChecksLeftSkip(), FormatHuman, Options{}); err != nil {
		t.Fatal(err)
	}
	want := "Static check: skipped\n" +
		"Your SlopCop workspace has no checks left, so the static check was skipped. The local review still ran, and its result is this check's result. " +
		"Add checks or upgrade at https://slopcop.test/credits\n"
	if out.String() != want {
		t.Errorf("text = %q, want %q", out.String(), want)
	}
	out.Reset()
	if err := WriteSkipped(&out, Skipped{Code: "repository_not_enabled", Message: "Skipped."}, FormatHuman, Options{}); err != nil {
		t.Fatal(err)
	}
	if out.String() != "" {
		t.Errorf("another skip prints %q", out.String())
	}
}

// The SARIF run of the skip names the code and the link.
func TestNoChecksLeftSkipSARIF(t *testing.T) {
	var out bytes.Buffer
	if err := WriteSkipped(&out, noChecksLeftSkip(), FormatSARIF, Options{}); err != nil {
		t.Fatal(err)
	}
	for _, want := range []string{`"id": "no_checks_left"`, `"slopcop.topUpUrl": "https://slopcop.test/credits"`, `"slopcop.status": "skipped"`, "Add checks or upgrade at"} {
		if !strings.Contains(out.String(), want) {
			t.Errorf("sarif lacks %s: %s", want, out.String())
		}
	}
}
