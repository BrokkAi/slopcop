package attribution

import (
	"database/sql"
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"testing"

	"github.com/BrokkAi/slopcop/internal/service"
)

const testOpenCodeSession = "ses_0a1b2c3d4e5fRootSessionAAAA"

// installOpenCodeDatabase builds a database at path from the synthesized
// fixture, with {{repo}} replaced by repo, then runs extra statements.
func installOpenCodeDatabase(t *testing.T, path, repo string, extra ...string) {
	t.Helper()
	data, err := os.ReadFile(filepath.Join("testdata", "opencode-session.sql"))
	if err != nil {
		t.Fatal(err)
	}
	if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
		t.Fatal(err)
	}
	db, err := sql.Open("sqlite", path)
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	for _, statement := range append([]string{strings.ReplaceAll(string(data), "{{repo}}", filepath.ToSlash(repo))}, extra...) {
		if _, err := db.Exec(statement); err != nil {
			t.Fatal(err)
		}
	}
}

func TestOpenCodeAttributesEachCompletedEditToItsStepsModel(t *testing.T) {
	data, repo := t.TempDir(), t.TempDir()
	installOpenCodeDatabase(t, filepath.Join(data, "opencode", "opencode.db"), repo)

	got := detect(environment(map[string]string{
		"OPENCODE_SESSION_ID": testOpenCodeSession,
		"XDG_DATA_HOME":       data,
	}), repo)

	want := &service.Attribution{
		Harness:        "opencode",
		HarnessVersion: "2.2.5",
		SessionID:      testOpenCodeSession,
		Models: []service.AttributedModel{
			// The subagent's session is read too, with its own model.
			{Model: "claude-haiku-5-5", Source: SourceTranscript, Files: []string{"a.go"}},
			// b.go's edit failed, d.go's never finished and the read names
			// no author; /elsewhere is outside the repository and z.go is
			// another session's.
			{Model: "claude-sonnet-5-5", Effort: "high", Source: SourceTranscript, Files: []string{"a.go", "pkg/c.go"}},
			// A patch from part rows: a move writes its destination, a
			// delete writes nothing, and the failed patch is not
			// attributed. The default variant names no effort.
			{Model: "gpt-6-luna", Source: SourceTranscript, Files: []string{"e.go", "pkg/moved.go"}},
		},
	}
	if !reflect.DeepEqual(got, want) {
		t.Fatalf("attribution =\n%+v\nwant\n%+v", got, want)
	}
}

func TestOpenCodeReadsADatabaseWithoutPartRows(t *testing.T) {
	data, repo := t.TempDir(), t.TempDir()
	// OpenCode 2.1.2 keeps every part inline and has no session_part table.
	installOpenCodeDatabase(t, filepath.Join(data, "elsewhere.db"), repo, "DROP TABLE session_part")

	got := detect(environment(map[string]string{
		"OPENCODE_SESSION_ID": testOpenCodeSession,
		"OPENCODE_DB":         filepath.Join(data, "elsewhere.db"),
	}), repo)
	if got == nil || len(got.Models) != 2 || got.Models[0].Model != "claude-haiku-5-5" || got.Models[1].Model != "claude-sonnet-5-5" {
		t.Fatalf("attribution = %+v", got)
	}
}

func TestOpenCodeFindsTheSessionInAChannelDatabase(t *testing.T) {
	data, repo := t.TempDir(), t.TempDir()
	installOpenCodeDatabase(t, filepath.Join(data, "opencode", "opencode.db"), repo, "DELETE FROM session_v2")
	installOpenCodeDatabase(t, filepath.Join(data, "opencode", "opencode-beta-2.db"), repo)

	got := detect(environment(map[string]string{
		"OPENCODE_SESSION_ID": testOpenCodeSession,
		"XDG_DATA_HOME":       data,
	}), repo)
	if got == nil || got.HarnessVersion != "2.2.5" || len(got.Models) != 3 {
		t.Fatalf("attribution = %+v", got)
	}
}

func TestOpenCodeWithoutTheSessionSendsTheSessionOnly(t *testing.T) {
	data := t.TempDir()
	installOpenCodeDatabase(t, filepath.Join(data, "opencode", "opencode.db"), t.TempDir())
	for _, env := range []map[string]string{
		{"OPENCODE_SESSION_ID": "ses_unknown", "XDG_DATA_HOME": data},
		{"OPENCODE_SESSION_ID": "ses_unknown", "XDG_DATA_HOME": t.TempDir()},
		{"OPENCODE_SESSION_ID": "ses_unknown", "OPENCODE_DB": ":memory:"},
	} {
		got := detect(environment(env), t.TempDir())
		want := &service.Attribution{Harness: "opencode", SessionID: "ses_unknown"}
		if !reflect.DeepEqual(got, want) {
			t.Errorf("env %v: attribution = %+v, want %+v", env, got, want)
		}
	}
}

func TestOpenCodeLeavesTheDatabaseUnchanged(t *testing.T) {
	data, repo := t.TempDir(), t.TempDir()
	path := filepath.Join(data, "opencode", "opencode.db")
	installOpenCodeDatabase(t, path, repo)
	before, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	detect(environment(map[string]string{"OPENCODE_SESSION_ID": testOpenCodeSession, "XDG_DATA_HOME": data}), repo)
	after, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	if string(before) != string(after) {
		t.Fatal("reading the session changed the database")
	}
	// A missing database is not created.
	missing := filepath.Join(t.TempDir(), "opencode.db")
	detect(environment(map[string]string{"OPENCODE_SESSION_ID": testOpenCodeSession, "OPENCODE_DB": missing}), repo)
	if _, err := os.Stat(missing); !os.IsNotExist(err) {
		t.Fatalf("stat missing database: %v", err)
	}
}

const testOpenCodeV1Session = "ses_1a2b3c4d5e6fV1RootSessionAA"

// installOpenCodeV1Database builds an OpenCode 1 database at path from the
// synthesized fixture, with {{repo}} replaced by repo.
func installOpenCodeV1Database(t *testing.T, path, repo string) {
	t.Helper()
	installOpenCodeFixture(t, "opencode-v1-session.sql", path, repo)
}

// installOpenCodeFixture builds a database at path from a fixture in
// testdata, with {{repo}} replaced by repo.
func installOpenCodeFixture(t *testing.T, fixture, path, repo string) {
	t.Helper()
	data, err := os.ReadFile(filepath.Join("testdata", fixture))
	if err != nil {
		t.Fatal(err)
	}
	if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
		t.Fatal(err)
	}
	db, err := sql.Open("sqlite", path)
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	if _, err := db.Exec(strings.ReplaceAll(string(data), "{{repo}}", filepath.ToSlash(repo))); err != nil {
		t.Fatal(err)
	}
}

func TestOpenCodeV1AttributesEachCompletedEditToItsMessagesModel(t *testing.T) {
	data, repo := t.TempDir(), t.TempDir()
	installOpenCodeV1Database(t, filepath.Join(data, "opencode", "opencode.db"), repo)

	got := detect(environment(map[string]string{
		"OPENCODE_SESSION_ID": testOpenCodeV1Session,
		"XDG_DATA_HOME":       data,
	}), repo)

	want := &service.Attribution{
		Harness:        "opencode",
		HarnessVersion: "1.18.26",
		SessionID:      testOpenCodeV1Session,
		Models: []service.AttributedModel{
			// The subagent's session is read too, with its own model.
			{Model: "claude-haiku-5-5", Source: SourceTranscript, Files: []string{"a.go"}},
			// b.go's edit failed, d.go's never finished and the read names
			// no author; /elsewhere is outside the repository and z.go is
			// another session's.
			{Model: "claude-sonnet-5-5", Effort: "high", Source: SourceTranscript, Files: []string{"a.go", "pkg/c.go"}},
			// apply_patch: a move writes its destination, a delete writes
			// nothing, and the failed patch is not attributed. The default
			// variant names no effort.
			{Model: "gpt-6-luna", Source: SourceTranscript, Files: []string{"e.go", "pkg/moved.go"}},
		},
	}
	if !reflect.DeepEqual(got, want) {
		t.Fatalf("attribution =\n%+v\nwant\n%+v", got, want)
	}
}

func TestOpenCodeSubagentReadsTheParentSession(t *testing.T) {
	data, repo := t.TempDir(), t.TempDir()
	installOpenCodeV1Database(t, filepath.Join(data, "opencode", "opencode.db"), repo)
	installOpenCodeDatabase(t, filepath.Join(data, "opencode", "opencode-beta.db"), repo)
	t.Setenv("XDG_DATA_HOME", data)
	t.Setenv("OPENCODE_DB", "")
	for id, want := range map[string]bool{
		testOpenCodeV1Session:             false,
		"ses_1a2b3c4d5e6fV1ChildSessionA": true,
		testOpenCodeSession:               false,
		"ses_unknown":                     false,
		"not a session id":                false,
	} {
		if got := OpenCodeSubagent(id); got != want {
			t.Errorf("OpenCodeSubagent(%q) = %v, want %v", id, got, want)
		}
	}
	// The OpenCode 2 fixture's subagent session.
	var child string
	db, err := sql.Open("sqlite", filepath.Join(data, "opencode", "opencode-beta.db"))
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	if err := db.QueryRow(`SELECT id FROM session_v2 WHERE parent_id IS NOT NULL LIMIT 1`).Scan(&child); err != nil {
		t.Fatal(err)
	}
	if !OpenCodeSubagent(child) {
		t.Errorf("OpenCodeSubagent(%q) = false for an OpenCode 2 subagent", child)
	}
}

// The sessions captured live from OpenCode 1.18.26: one that wrote two files
// with apply_patch, and one whose general subagent wrote two more.
const (
	capturedOpenCodeSession  = "ses_dc9d56417ffedZvXwnJ04zqr7m"
	capturedOpenCodeParent   = "ses_dc9d3b855ffedy3Jy54X88QVj1"
	capturedOpenCodeSubagent = "ses_dc9d3ac4effee2HGDV30logufi"
)

func TestOpenCodeReadsACapturedOpenCode1Session(t *testing.T) {
	data, repo := t.TempDir(), t.TempDir()
	installOpenCodeFixture(t, "opencode-1.18.26-session.sql", filepath.Join(data, "opencode", "opencode.db"), repo)
	env := func(session string) func(string) string {
		return environment(map[string]string{"OPENCODE_SESSION_ID": session, "XDG_DATA_HOME": data})
	}
	model := func(files ...string) []service.AttributedModel {
		return []service.AttributedModel{{Model: "gpt-5.6-terra-fast", Effort: "high", Source: SourceTranscript, Files: files}}
	}
	for session, want := range map[string]*service.Attribution{
		capturedOpenCodeSession: {Harness: "opencode", HarnessVersion: "1.18.26", SessionID: capturedOpenCodeSession, Models: model("hello.go", "notes.txt")},
		// The parent's attribution holds its subagent's edits.
		capturedOpenCodeParent: {Harness: "opencode", HarnessVersion: "1.18.26", SessionID: capturedOpenCodeParent, Models: model("hello.go", "sub.txt")},
	} {
		if got := detect(env(session), repo); !reflect.DeepEqual(got, want) {
			t.Errorf("%s: attribution =\n%+v\nwant\n%+v", session, got, want)
		}
	}
	t.Setenv("XDG_DATA_HOME", data)
	t.Setenv("OPENCODE_DB", "")
	if OpenCodeSubagent(capturedOpenCodeParent) || !OpenCodeSubagent(capturedOpenCodeSubagent) {
		t.Error("OpenCodeSubagent does not tell the captured subagent from its parent")
	}
}
