package review

import (
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"testing"

	"github.com/BrokkAi/slopcop/internal/gitx"
)

// overrideFails sets up a review with findings, lets breakOverride arrange for
// a step of the override to fail, then checks that the override failed and
// left neither an approval nor its reason on the round: a reason on the round
// would show later reviewers an override that never took effect, and hide
// repeats of its findings.
func overrideFails(t *testing.T, breakOverride func(t *testing.T, root string, store *Store, r *Record), wantErr string) (root string, store *Store) {
	t.Helper()
	root, store, commit := roundsRepo(t)
	capture := commit("one\ntwo\nthree\n")
	r := findingsRecord(capture, "- [P2] Pack provenance should certify `code.go:1-1` first point.\n- [P2] Arity is unscoped `code.go:3-3` second point.")
	if err := store.Save(r); err != nil {
		t.Fatal(err)
	}
	breakOverride(t, root, store, &r)
	err := store.Override("the findings are wrong", capture.Tree)
	if err == nil || !strings.Contains(err.Error(), wantErr) {
		t.Fatalf("override = %v, want an error with %q", err, wantErr)
	}
	if approved, err := Reviewed(root, capture.Tree); err != nil || approved {
		t.Fatalf("failed override left an approval: %v", err)
	}
	return root, store
}

// noReason fails when any round holds an override reason.
func noReason(t *testing.T, store *Store) {
	t.Helper()
	rounds, err := store.Rounds()
	if err != nil || len(rounds) != 1 {
		t.Fatalf("rounds = %+v, %v", rounds, err)
	}
	if rounds[0].Override != "" {
		t.Fatalf("a failed override left its reason on the round: %q", rounds[0].Override)
	}
}

// refHook runs script whenever a ref transaction in root commits, as the
// approval and its withdrawal do.
func refHook(t *testing.T, root, script string) {
	t.Helper()
	hooks := t.TempDir()
	body := "#!/bin/sh\n[ \"$1\" = committed ] || exit 0\n" + script + "\n"
	if err := os.WriteFile(filepath.Join(hooks, "reference-transaction"), []byte(body), 0700); err != nil {
		t.Fatal(err)
	}
	// A local setting, so a global core.hooksPath does not hide the hook.
	if _, err := gitx.Run(root, "config", "core.hooksPath", filepath.ToSlash(hooks)); err != nil {
		t.Fatal(err)
	}
}

func TestOverrideKeepsNoReasonWhenTheRecordCannotBeWritten(t *testing.T) {
	if runtime.GOOS == "windows" || os.Geteuid() == 0 {
		t.Skip("needs a directory its owner cannot write to")
	}
	_, store := overrideFails(t, func(t *testing.T, _ string, store *Store, _ *Record) {
		// The override log exists, so only new files in the store fail.
		if err := os.WriteFile(filepath.Join(store.dir, overrideLog), nil, 0600); err != nil {
			t.Fatal(err)
		}
		if err := os.Chmod(store.dir, 0500); err != nil {
			t.Fatal(err)
		}
		t.Cleanup(func() { _ = os.Chmod(store.dir, 0700) })
	}, "permission denied")
	if err := os.Chmod(store.dir, 0700); err != nil {
		t.Fatal(err)
	}
	noReason(t, store)
}

func TestOverrideKeepsNoReasonWhenTheApprovalFails(t *testing.T) {
	_, store := overrideFails(t, func(t *testing.T, root string, _ *Store, r *Record) {
		// A ref below the approval's name keeps git from creating it.
		if _, err := gitx.Run(root, "update-ref", approvalRef(r.Capture.Tree)+"/blocker", r.Capture.Tree); err != nil {
			t.Fatal(err)
		}
	}, "reviewed/")
	noReason(t, store)
}

func TestOverrideKeepsNoReasonWhenAFindingOverrideIsUndoneMeanwhile(t *testing.T) {
	_, store := overrideFails(t, func(t *testing.T, root string, store *Store, r *Record) {
		// The review relied on a finding override of the tree.
		rounds, err := store.Rounds()
		if err != nil || len(rounds) != 1 {
			t.Fatalf("rounds = %+v, %v", rounds, err)
		}
		id := rounds[0].Findings[0].ID
		if _, _, err := OverrideFinding(root, id, "by design", ""); err != nil {
			t.Fatal(err)
		}
		r.Verdict.PromptOverrides = []string{id}
		r.Verdict.settleOverrides(root)
		if r.Verdict.Status != StatusFindings {
			t.Fatalf("%+v", r.Verdict)
		}
		if err := store.write("last.json", *r); err != nil {
			t.Fatal(err)
		}
		// It is undone as the approval is recorded.
		dir, err := overridesDir(root)
		if err != nil {
			t.Fatal(err)
		}
		refHook(t, root, "rm -f '"+filepath.ToSlash(filepath.Join(dir, overridesFile))+"'")
	}, "undone while overriding")
	noReason(t, store)
}

func TestOverrideWithdrawsTheApprovalWhenTheRoundCannotTakeTheReason(t *testing.T) {
	overrideFails(t, func(t *testing.T, root string, store *Store, _ *Record) {
		refHook(t, root, "printf '{' > '"+filepath.ToSlash(filepath.Join(store.dir, roundsFile))+"'")
	}, "unexpected end of JSON input")
}
