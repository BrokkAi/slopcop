package review

import (
	"crypto/sha256"
	"encoding/hex"
	"fmt"
	"reflect"
	"testing"
)

func lines(start, end int) (*int, *int) { return &start, &end }

// TestParseFindings checks the shapes reviewers write the rubric's format
// in: dashes or backticks around the location, the explanation on the same
// line or the next, a bold or numbered item, and a rule citation after the
// location that must not be taken for it.
func TestParseFindings(t *testing.T) {
	s1, e1 := lines(198, 199)
	s2, e2 := lines(13, 13)
	s3, e3 := lines(1843, 1847)
	s4, e4 := lines(7, 9)
	tests := []struct {
		name    string
		text    string
		changed map[string]bool
		want    []Finding
	}{
		{
			name: "dash and same-line explanation",
			text: "- [P2] Validate skill frontmatter — internal/cli/doctor.go:198-199. If a skill file is malformed, doctor reports ready.",
			want: []Finding{{Reviewer: "1-terra", Priority: "P2", Path: "internal/cli/doctor.go", StartLine: s1, EndLine: e1, Title: "Validate skill frontmatter", Message: "If a skill file is malformed, doctor reports ready."}},
		},
		{
			name: "backticked location, explanation on the next lines",
			text: "- [P1] Keep the rules release independent — `release-config.rules.json:13`  \n  The rules release now waits\n  for the model release.\n",
			want: []Finding{{Reviewer: "1-terra", Priority: "P1", Path: "release-config.rules.json", StartLine: s2, EndLine: e2, Title: "Keep the rules release independent", Message: "The rules release now waits for the model release."}},
		},
		{
			name: "rule citation after the location",
			text: "1. **[P1] Propagate verdicts** (`crates/flow/witness.rs:1843-1847`): consumers ignore it, see [AGENTS.md:153](AGENTS.md#L153).",
			want: []Finding{{Reviewer: "1-terra", Priority: "P1", Path: "crates/flow/witness.rs", StartLine: s3, EndLine: e3, Title: "Propagate verdicts", Message: "consumers ignore it, see [AGENTS.md:153](AGENTS.md#L153)."}},
		},
		{
			name: "two findings and a preamble",
			text: "Two problems:\n\n- [P0] Crash on empty input in ./a.go:7-9\n- [P3] No location given\n",
			want: []Finding{
				{Reviewer: "1-terra", Priority: "P0", Path: "a.go", StartLine: s4, EndLine: e4, Title: "Crash on empty input"},
				{Reviewer: "1-terra", Priority: "P3", Title: "No location given"},
			},
		},
		{
			name: "extensionless file, citation later",
			text: "- [P2] Wrong target in Makefile:7-9. Contradicts [AGENTS.md:13](AGENTS.md#L13).",
			want: []Finding{{Reviewer: "1-terra", Priority: "P2", Path: "Makefile", StartLine: s4, EndLine: e4, Title: "Wrong target", Message: "Contradicts [AGENTS.md:13](AGENTS.md#L13)."}},
		},
		{
			name: "brackets in a bare path",
			text: "- [P1] Leaks the id — src/app/[id]/page.tsx:13. Body.",
			want: []Finding{{Reviewer: "1-terra", Priority: "P1", Path: "src/app/[id]/page.tsx", StartLine: s2, EndLine: e2, Title: "Leaks the id", Message: "Body."}},
		},
		{
			name: "spaces in a quoted path, time before it",
			text: "- [P2] Runs at 10:30 — `src/My File.go:7-9`",
			want: []Finding{{Reviewer: "1-terra", Priority: "P2", Path: "src/My File.go", StartLine: s4, EndLine: e4, Title: "Runs at 10:30"}},
		},
		{
			name:    "spaces in a bare changed path",
			text:    "- [P2] Bug in src/My File.go:7-9",
			changed: ChangedPaths("1\t2\tsrc/My File.go\n3\t0\told.go => new.go\n"),
			want:    []Finding{{Reviewer: "1-terra", Priority: "P2", Path: "src/My File.go", StartLine: s4, EndLine: e4, Title: "Bug"}},
		},
		{
			name:    "full changed path over a changed suffix",
			text:    "- [P2] Bug in src/My File.go:7-9",
			changed: ChangedPaths("1\t2\tsrc/My File.go\n1\t2\tFile.go\n"),
			want:    []Finding{{Reviewer: "1-terra", Priority: "P2", Path: "src/My File.go", StartLine: s4, EndLine: e4, Title: "Bug"}},
		},
		{
			name: "parentheses in a bare path",
			text: "- [P2] Bug in (src/app/(admin)/page.tsx:13)",
			want: []Finding{{Reviewer: "1-terra", Priority: "P2", Path: "src/app/(admin)/page.tsx", StartLine: s2, EndLine: e2, Title: "Bug"}},
		},
		{
			name: "non-ASCII bare path",
			text: "- [P3] Bug in src/café.go:7-9",
			want: []Finding{{Reviewer: "1-terra", Priority: "P3", Path: "src/café.go", StartLine: s4, EndLine: e4, Title: "Bug"}},
		},
		{
			name: "untagged reply is one malformed finding",
			text: "The change drops errors.\nSee run.go.",
			want: []Finding{{Reviewer: "1-terra", Title: "The change drops errors.", Message: "See run.go.", Malformed: true}},
		},
		{name: "empty reply", text: " \n", want: nil},
	}
	for _, test := range tests {
		t.Run(test.name, func(t *testing.T) {
			got := ParseFindings("1-terra", test.text, test.changed)
			for i := range got {
				// The id is tested on its own; here it would only repeat the hash.
				if !IsFindingID(got[i].ID) {
					t.Fatalf("id %q", got[i].ID)
				}
				got[i].ID = ""
			}
			if !reflect.DeepEqual(got, test.want) {
				t.Fatalf("got  %s\nwant %s", describe(got), describe(test.want))
			}
		})
	}
}

// TestVerdictFindingsSkipsCleanAndFailedReviewers checks that only
// reviewers that reported findings contribute, each under its own name.
func TestVerdictFindingsSkipsCleanAndFailedReviewers(t *testing.T) {
	v := Verdict{Reviewers: []Reviewer{
		{Name: "1-terra", Status: StatusClean, Text: CleanReply},
		{Name: "2-sol", Status: StatusFindings, Text: "- [P2] One in x.go:1\n- [P2] Two in y.go:2"},
		{Name: "3-haiku", Status: StatusFailed, Error: "down"},
		{Name: "4-flash", Status: StatusFindings, Text: "- [P1] Three in z.go:3"},
	}}
	got := v.Findings()
	if len(got) != 3 || got[0].Reviewer != "2-sol" || got[2].Reviewer != "4-flash" || got[2].Path != "z.go" {
		t.Fatal(describe(got))
	}
	if empty := (Verdict{}).Findings(); empty == nil || len(empty) != 0 {
		t.Fatalf("no reviewers: %#v", empty)
	}
}

func describe(findings []Finding) string {
	out := ""
	for _, f := range findings {
		start, end := 0, 0
		if f.StartLine != nil {
			start, end = *f.StartLine, *f.EndLine
		}
		out += fmt.Sprintf("{%s %s:%d-%d title=%q message=%q} ", f.Priority, f.Path, start, end, f.Title, f.Message)
	}
	return out
}

func TestChangedPaths(t *testing.T) {
	got := ChangedPaths("1\t2\ta b.go\n-\t-\timg.png\n3\t0\told.go => new.go\n1\t1\tsrc/{a => b}/x.go\n1\t1\tsrc/{Old => }/y.go\n4\t1\t\"caf\\303\\251.go\"\n")
	want := map[string]bool{"a b.go": true, "img.png": true, "new.go": true, "src/b/x.go": true, "src/y.go": true, "café.go": true}
	if !reflect.DeepEqual(got, want) {
		t.Fatalf("%v", got)
	}
}

func TestTitleKeepsBalancedBackticks(t *testing.T) {
	for reply, want := range map[string]string{
		"- [P1] `port` panics on any input that is not a valid `u16` `src/a.rs:3`\nBody.":  "`port` panics on any input that is not a valid `u16`",
		"- [P2] `contains_index` accepts an index equal to the length `src/a.rs:9`\nBody.": "`contains_index` accepts an index equal to the length",
		"- [P2] **Stray tick`** `src/a.rs:9`\nBody.":                                       "Stray tick",
	} {
		f := ParseFindings("r", reply, nil)[0]
		if f.Title != want {
			t.Errorf("title = %q, want %q", f.Title, want)
		}
		// The id is the one releases that trimmed every end backtick gave.
		legacy := f
		legacy.Title = legacyTitle(want)
		if f.ID != findingID(legacy, 0) {
			t.Errorf("id of %q changed", want)
		}
	}
}

func TestMalformedFindingKeepsItsID(t *testing.T) {
	reply := "Looks mostly fine, maybe check the loop.\nSecond line."
	f := ParseFindings("r", reply, nil)[0]
	key := "\x00" + "looks mostly fine, maybe check the loop." + "\x00" + "second line."
	sum := sha256.Sum256([]byte(key))
	if want := FindingIDPrefix + hex.EncodeToString(sum[:6]); !f.Malformed || f.ID != want {
		t.Fatalf("id = %s, want %s", f.ID, want)
	}
}

// TestTagLineShapes checks the shapes reviewers write the closing tag line
// in: the rubric's plain form, bold, code, a list item, commas, colons, the
// fields swapped, and the fields on lines of their own. Each tagged reply
// keeps the message and id of the same finding without tags.
func TestTagLineShapes(t *testing.T) {
	const head = "- [P1] Title `a.go:1`\nBody text.\n"
	want := ParseFindings("r", head, nil)[0]
	for _, tc := range []struct{ tags, category, api string }{
		{"Tags: category=security api=net/http", "security", "net/http"},
		{"Tags: category=correctness", "correctness", ""},
		{"Tags: api=os.File", "", "os.File"},
		{"**Tags:** category=security api=net/http", "security", "net/http"},
		{"**Tags**: category=security, api=net/http", "security", "net/http"},
		{"`Tags: category=security api=net/http`", "security", "net/http"},
		{"- Tags: category=security; api=net/http", "security", "net/http"},
		{"Tags: category: security, api: net/http", "security", "net/http"},
		{"Tags: api=net/http category=Security", "security", "net/http"},
		{"Tags: api=net/http, category=security", "security", "net/http"},
		{"Tags: api=net/http; category=security", "security", "net/http"},
		{"Tags: category=api-misuse api=std::map<K, V>", "api-misuse", "std::map<K, V>"},
		{"Tags: category=resource-leak api=`os.File`", "resource-leak", "`os.File`"},
		{"Tags: category=vibes api=net/http", "", "net/http"},
		{"**Tags: category=security api=net/http**", "security", "net/http"},
		{"Tags: category=api-misuse api=builtins.object.__init__", "api-misuse", "builtins.object.__init__"},
		{"Tags: category=correctness api=std::unique_ptr::operator*", "correctness", "std::unique_ptr::operator*"},
		{"Tags: category=correctness api=Integer#**", "correctness", "Integer#**"},
		{"Tags: category=correctness api=MyIterator::operator,", "correctness", "MyIterator::operator,"},
		{"Tags: api=MyIterator::operator,", "", "MyIterator::operator,"},
		{"**Tags:** category=correctness api=Integer#**", "correctness", "Integer#**"},
		{"`Tags: category=correctness api=Integer#**`", "correctness", "Integer#**"},
		{"**Category: security**\n**API: net/http**", "security", "net/http"},
		{"API: builtins.object.__init__\nCategory: api-misuse", "api-misuse", "builtins.object.__init__"},
		{"Category: security", "security", ""},
		{"**Category:** security\n**API:** net/http", "security", "net/http"},
		{"API: net/http\nCategory: security", "security", "net/http"},
	} {
		got := ParseFindings("r", head+tc.tags+"\n", nil)[0]
		if got.Category != tc.category || got.API != tc.api || got.Message != want.Message || got.ID != want.ID {
			t.Errorf("%q: category %q api %q message %q, want %q %q %q", tc.tags, got.Category, got.API, got.Message, tc.category, tc.api, want.Message)
		}
	}
}

// TestTagLikeProseStaysInTheMessage checks that a closing line that only
// looks like tags is still the reviewer's prose.
func TestTagLikeProseStaysInTheMessage(t *testing.T) {
	const head = "- [P1] Title `a.go:1`\nBody text.\n"
	for _, tail := range []string{
		"Tags: this is a sentence about tags",
		"Tags: category=security and also see the handler",
		"API: the handler never checks the token.",
		"Category: mostly a correctness problem",
	} {
		got := ParseFindings("r", head+tail+"\n", nil)[0]
		if got.Category != "" || got.API != "" || got.Message != "Body text. "+tail {
			t.Errorf("%q: category %q api %q message %q", tail, got.Category, got.API, got.Message)
		}
	}
}
