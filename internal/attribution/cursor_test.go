package attribution

import (
	"encoding/json"
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"testing"
	"time"

	"github.com/BrokkAi/slopcop/internal/service"
)

// cursorConversation is the conversation_id of the cursor-*.json fixtures.
const cursorConversation = "6f1c2b9e-3d4a-4e8f-9a10-2b3c4d5e6f70"

// isolateCursorCache points os.UserCacheDir at a new directory.
func isolateCursorCache(t *testing.T) {
	t.Helper()
	dir := t.TempDir()
	t.Setenv("HOME", dir)
	t.Setenv("XDG_CACHE_HOME", filepath.Join(dir, "cache"))
	t.Setenv("LocalAppData", filepath.Join(dir, "AppData", "Local"))
}

// cursorFixture reads testdata/name with {{REPO}} replaced by repo. The
// fixtures follow the payloads Cursor's hooks documentation gives.
func cursorFixture(t *testing.T, name, repo string) CursorEdit {
	t.Helper()
	data, err := os.ReadFile(filepath.Join("testdata", name))
	if err != nil {
		t.Fatal(err)
	}
	quoted, _ := json.Marshal(repo)
	text := strings.ReplaceAll(string(data), "{{REPO}}", string(quoted[1:len(quoted)-1]))
	var edit CursorEdit
	if err := json.Unmarshal([]byte(text), &edit); err != nil {
		t.Fatal(err)
	}
	return edit
}

func TestCursorAttributesTheEditsItsHookRecorded(t *testing.T) {
	isolateCursorCache(t)
	repo := t.TempDir()
	edit := cursorFixture(t, "cursor-afterFileEdit-docs.json", repo)
	if err := RecordCursorEdit(edit); err != nil {
		t.Fatal(err)
	}
	// A later generation on another model, without effort, and an edit
	// outside the repository.
	other := edit
	other.ModelID, other.Model, other.ModelParams = "", "composer-2.5", nil
	other.FilePath = filepath.Join(repo, "pkg", "main.go")
	outside := edit
	outside.FilePath = filepath.Join(t.TempDir(), "elsewhere.py")
	for _, e := range []CursorEdit{other, outside} {
		if err := RecordCursorEdit(e); err != nil {
			t.Fatal(err)
		}
	}

	got := DetectHook(CursorHarness, repo, cursorConversation, "")
	want := &service.Attribution{
		Harness: CursorHarness, SessionID: cursorConversation, HarnessVersion: "2026.08.25",
		Models: []service.AttributedModel{
			{Model: "claude-opus-4-7", Effort: "max", Source: SourceTranscript, Files: []string{"calc.py"}},
			{Model: "composer-2.5", Source: SourceTranscript, Files: []string{"pkg/main.go"}},
		},
	}
	if !reflect.DeepEqual(got, want) {
		t.Fatalf("got %+v\nwant %+v", got, want)
	}
	if other := DetectHook(CursorHarness, repo, "another-conversation", ""); other == nil || len(other.Models) != 0 {
		t.Fatalf("another conversation = %+v", other)
	}
}

func TestCursorKeepsNoEditWithoutAModelOrAnAbsolutePath(t *testing.T) {
	isolateCursorCache(t)
	repo := t.TempDir()
	edit := cursorFixture(t, "cursor-afterFileEdit-docs.json", repo)
	noModel := edit
	noModel.Model, noModel.ModelID = "", ""
	relative := edit
	relative.FilePath = "calc.py"
	badID := edit
	badID.ConversationID = "../escape"
	for _, e := range []CursorEdit{noModel, relative, badID} {
		if err := RecordCursorEdit(e); err != nil {
			t.Fatal(err)
		}
	}
	if got := DetectHook(CursorHarness, repo, cursorConversation, ""); got == nil || len(got.Models) != 0 {
		t.Fatalf("got %+v", got)
	}
	if entries, _ := os.ReadDir(cursorLedgerDir()); len(entries) != 0 {
		t.Fatalf("ledgers written: %v", entries)
	}
}

func TestCursorPrunesLedgersNoHookWroteForAMonth(t *testing.T) {
	isolateCursorCache(t)
	dir := cursorLedgerDir()
	if err := os.MkdirAll(dir, 0o700); err != nil {
		t.Fatal(err)
	}
	old, recent := filepath.Join(dir, "old.jsonl"), filepath.Join(dir, "recent.jsonl")
	for _, path := range []string{old, recent} {
		if err := os.WriteFile(path, []byte("{}\n"), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	past := time.Now().Add(-cursorLedgerAge - time.Hour)
	if err := os.Chtimes(old, past, past); err != nil {
		t.Fatal(err)
	}
	if err := RecordCursorEdit(cursorFixture(t, "cursor-afterFileEdit-docs.json", t.TempDir())); err != nil {
		t.Fatal(err)
	}
	if _, err := os.Stat(old); !os.IsNotExist(err) {
		t.Errorf("old ledger: %v", err)
	}
	if _, err := os.Stat(recent); err != nil {
		t.Errorf("recent ledger: %v", err)
	}
}

func TestCursorSelectedEffort(t *testing.T) {
	for _, tc := range []struct{ model, selected, want string }{
		{"grok-4.7", "grok-4.7-medium", "medium"},
		{"grok-4.7", "grok-4.7-high-fast", "high"},
		{"claude-opus-5", "claude-opus-5-thinking-xhigh", "xhigh"},
		{"grok-4.7", "grok-4.7", ""},
		{"grok-4.7", "grok-4.70-high", ""},
		{"composer-2.5", "grok-4.7-medium", ""},
		{"gpt-5.3-codex", "gpt-5.3-codex-fast", ""},
	} {
		if got := cursorSelectedEffort(tc.model, tc.selected); got != tc.want {
			t.Errorf("cursorSelectedEffort(%q, %q) = %q, want %q", tc.model, tc.selected, got, tc.want)
		}
	}
}

// Cursor Agent CLI names only the model's family in afterFileEdit and the
// model as selected in stop, so each turn's edits take their effort from
// the stop that ends the turn.
func TestCursorTakesEachTurnsEffortFromItsStop(t *testing.T) {
	isolateCursorCache(t)
	repo := t.TempDir()
	edit := func(model, file string) {
		t.Helper()
		e := CursorEdit{ConversationID: cursorConversation, Model: model, FilePath: filepath.Join(repo, file), CursorVersion: "2026.12.02-5c6ebdc"}
		if err := RecordCursorEdit(e); err != nil {
			t.Fatal(err)
		}
	}
	stop := func(selected string) {
		t.Helper()
		if err := RecordCursorStop(cursorConversation, selected); err != nil {
			t.Fatal(err)
		}
	}
	edit("grok-4.7", "a.py")
	stop("grok-4.7-medium")
	edit("grok-4.7", "b.py")
	edit("composer-2.5", "c.py")
	stop("grok-4.7-high")

	got := DetectHook(CursorHarness, repo, cursorConversation, "")
	want := []service.AttributedModel{
		{Model: "composer-2.5", Source: SourceTranscript, Files: []string{"c.py"}},
		{Model: "grok-4.7", Effort: "high", Source: SourceTranscript, Files: []string{"b.py"}},
		{Model: "grok-4.7", Effort: "medium", Source: SourceTranscript, Files: []string{"a.py"}},
	}
	if got == nil || !reflect.DeepEqual(got.Models, want) {
		t.Fatalf("models = %+v\nwant %+v", got, want)
	}
}

func TestCursorStopStartsNoLedger(t *testing.T) {
	isolateCursorCache(t)
	if err := RecordCursorStop(cursorConversation, "grok-4.7-medium"); err != nil {
		t.Fatal(err)
	}
	if entries, _ := os.ReadDir(cursorLedgerDir()); len(entries) != 0 {
		t.Fatalf("ledgers written: %v", entries)
	}
}
