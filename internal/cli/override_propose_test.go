package cli

import (
	"bytes"
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/BrokkAi/slopcop/internal/review"
)

// gateHook runs the Claude Code gate hook on a shell command run in dir,
// and returns its stderr when it blocked the command.
func gateHook(t *testing.T, dir, command string) (bool, string) {
	t.Helper()
	cmd := newGateCommand()
	payload, _ := json.Marshal(map[string]any{"cwd": dir, "tool_name": "Bash", "tool_input": map[string]string{"command": command}})
	cmd.SetIn(bytes.NewReader(payload))
	cmd.SetArgs([]string{"--hook", "claude"})
	var errOut bytes.Buffer
	cmd.SetErr(&errOut)
	return cmd.Execute() != nil, errOut.String()
}

func TestProposeThenAcceptAnOverride(t *testing.T) {
	isolateUserConfig(t)
	repo, id := reviewedRepo(t)
	tree := runGit(t, repo, "rev-parse", "HEAD^{tree}")
	top := runGit(t, repo, "rev-parse", "--show-toplevel")

	if code, _, stderr := runCLI(t, "override", "--root", repo, "--propose"); code == 0 || !strings.Contains(stderr, "--reason is required") {
		t.Fatalf("propose without a reason: exit = %d, stderr = %q", code, stderr)
	}
	if code, _, stderr := runCLI(t, "override", "--root", repo, "--propose", "--reason", "an older proposal"); code != 0 {
		t.Fatalf("first propose: %s", stderr)
	}
	code, stdout, stderr := runCLI(t, "override", "--root", repo, "--propose", "--reason", "the npm job needs goreleaser")
	if code != 0 || !strings.Contains(stdout, "nothing is approved until a person accepts it") ||
		!strings.Contains(stdout, "ask the user to accept it by running `slopcop override --accept --root ") {
		t.Fatalf("propose: exit = %d, stdout = %q, stderr = %q", code, stdout, stderr)
	}
	if ok, _ := review.ReviewedWithoutStatic(repo, tree); ok {
		t.Fatal("a proposal approved the tree")
	}

	// The gate names the proposal and refuses the agent's own acceptance.
	blocked, reason := gateHook(t, repo, "git push")
	if !blocked || !strings.Contains(reason, "waits for the user (reason: the npm job needs goreleaser)") ||
		!strings.Contains(reason, "(in Claude Code: `! "+acceptCommandFor(top)+"`; never put `cd ... &&` after the !") {
		t.Fatalf("gate on push: blocked = %v, reason = %q", blocked, reason)
	}
	// A proposal approves nothing, so it does not let a push after it through.
	if blocked, _ := gateHook(t, repo, `slopcop override --propose --reason "wrong" && git push`); !blocked {
		t.Error("a push after a proposal was let through")
	}
	for _, command := range []string{
		"slopcop override --accept",
		"cd sub && slopcop override --root . --accept",
		"slopcop override --accept=true && git push",
		"slopcop override '--accept'",
		`slopcop override --acc"ept"`,
		"slopcop override \\\n  --accept",
		"slopcop --accept=true override",
		"./bin/slopcop override --root . --accept",
		"slopcop override --acc\\\nept",
		`slopcop override --root "/tmp/repo;copy" --accept`,
		"slopcop override --root '/tmp/repo (copy)' --accept",
		"slopcop.exe override --accept",
		"slopcop override --accept; git push",
		"slopcop override --accept&& git push",
		"(slopcop override --accept)",
		"bash -lc 'slopcop override --accept'",
		"slopcop $'override' $'--accept'",
		"python -m brokk_slopcop override --accept",
	} {
		if blocked, reason := gateHook(t, repo, command); !blocked || !strings.Contains(reason, "only the user accepts a proposed override") {
			t.Errorf("%s: blocked = %v, reason = %q", command, blocked, reason)
		}
	}
	for _, command := range []string{
		`slopcop override --propose --reason "wrong"`,
		`slopcop override --propose --reason "the --accept flag is unrelated"`,
		`slopcop override --propose --reason "--accept=true is only in a fixture"`,
		"slopcop override --pending",
		`git commit -m "slopcop override --accept-all is not a flag"`,
	} {
		if blocked, reason := gateHook(t, repo, command); blocked {
			t.Errorf("%s was blocked: %q", command, reason)
		}
	}

	code, stdout, _ = runCLI(t, "override", "--root", repo, "--pending")
	if code != 0 || !strings.Contains(stdout, "for tree "+tree+" (proposed ") || !strings.Contains(stdout, "1 findings)\n  Reason: the npm job needs goreleaser\n") ||
		!strings.Contains(stdout, "slopcop: accept the latest with `slopcop override --accept --root ") {
		t.Fatalf("pending: exit = %d, stdout = %q", code, stdout)
	}
	code, stdout, _ = runCLI(t, "override", "--root", repo, "--pending", "--format", "json")
	var doc struct {
		Pending []review.Proposal `json:"pending"`
	}
	if err := json.Unmarshal([]byte(stdout), &doc); code != 0 || err != nil || len(doc.Pending) != 2 ||
		doc.Pending[0].Tree != tree || len(doc.Pending[0].Findings) != 1 || doc.Pending[0].Findings[0] != id {
		t.Fatalf("pending json: %v\n%s", err, stdout)
	}

	if code, _, stderr = runCLI(t, "override", "--root", repo, "--accept", "--reason", "mine"); code == 0 || !strings.Contains(stderr, "--accept takes the proposal's reason") {
		t.Fatalf("accept with a reason: exit = %d, stderr = %q", code, stderr)
	}
	code, stdout, stderr = runCLI(t, "override", "--root", repo, "--accept")
	if code != 0 || !strings.Contains(stdout, "slopcop: accepted proposed override "+doc.Pending[0].ID) ||
		!strings.Contains(stdout, "accepted the review's findings for tree "+tree) ||
		stderr != "slopcop: override "+doc.Pending[0].ID+" accepted: tree "+tree+" in "+top+" is approved for push; HEAD has this tree, so a push from there is allowed now\n" {
		t.Fatalf("accept: exit = %d, stdout = %q, stderr = %q", code, stdout, stderr)
	}
	if ok, _ := review.ReviewedWithoutStatic(repo, tree); !ok {
		t.Fatal("accepting the proposal did not approve the tree")
	}
	if blocked, reason := gateHook(t, repo, "git push"); blocked {
		t.Fatalf("push after accept was blocked: %q", reason)
	}
	store, err := review.OpenStore(repo)
	if err != nil {
		t.Fatal(err)
	}
	last, err := store.Last()
	store.Close()
	if err != nil || last.Accepted == nil || last.Accepted.Reason != "the npm job needs goreleaser" ||
		last.Accepted.Proposal == nil || last.Accepted.Proposal.ID != doc.Pending[0].ID {
		t.Fatalf("last.json does not record the accepted proposal: %+v, %v", last, err)
	}

	if code, stdout, _ = runCLI(t, "override", "--root", repo, "--pending"); code != 0 || stdout != "slopcop: no proposed override waits for a person in this checkout\n" {
		t.Fatalf("pending after accept: exit = %d, stdout = %q", code, stdout)
	}
	// A second accept says the tree is already accepted, with its own exit code.
	if code, _, stderr = runCLI(t, "override", "--root", repo, "--accept"); code != exitAcceptAlreadyAccepted ||
		stderr != "slopcop: "+review.ErrAlreadyAccepted.Error()+"\n" {
		t.Fatalf("second accept: exit = %d, stderr = %q", code, stderr)
	}
}

// An older proposal for an earlier review stays open after a newer one is
// accepted. Accepting again says the tree is already accepted, not that the
// old proposal is stale.
func TestAcceptAgainWithAnOlderProposalOpen(t *testing.T) {
	isolateUserConfig(t)
	repo, _ := reviewedRepo(t)
	if code, _, stderr := runCLI(t, "override", "--root", repo, "--propose", "--reason", "for the first review"); code != 0 {
		t.Fatalf("first propose: %s", stderr)
	}
	// A later check of the same tree replaces the review.
	store, err := review.OpenStore(repo)
	if err != nil {
		t.Fatal(err)
	}
	last, err := store.Last()
	if err == nil {
		last.Time = last.Time.Add(time.Minute)
		err = store.Save(*last)
	}
	store.Close()
	if err != nil {
		t.Fatal(err)
	}
	if code, _, stderr := runCLI(t, "override", "--root", repo, "--propose", "--reason", "for the second review"); code != 0 {
		t.Fatalf("second propose: %s", stderr)
	}
	if code, _, stderr := runCLI(t, "override", "--root", repo, "--accept"); code != 0 {
		t.Fatalf("accept: exit = %d, stderr = %q", code, stderr)
	}
	code, _, stderr := runCLI(t, "override", "--root", repo, "--accept")
	if code != exitAcceptAlreadyAccepted || stderr != "slopcop: "+review.ErrAlreadyAccepted.Error()+"\n" {
		t.Fatalf("accept again: exit = %d, stderr = %q", code, stderr)
	}
}

func TestAcceptAfterTheTreeChangedIsRefused(t *testing.T) {
	isolateUserConfig(t)
	repo, _ := reviewedRepo(t)
	if code, _, stderr := runCLI(t, "override", "--root", repo, "--propose", "--reason", "wrong"); code != 0 {
		t.Fatalf("propose: %s", stderr)
	}
	if err := os.WriteFile(filepath.Join(repo, "later.txt"), []byte("changed after the proposal\n"), 0644); err != nil {
		t.Fatal(err)
	}
	code, _, stderr := runCLI(t, "override", "--root", repo, "--accept")
	if code != exitAcceptTreeChanged || !strings.Contains(stderr, "the working tree changed since and is now") {
		t.Fatalf("accept on a changed tree: exit = %d, stderr = %q", code, stderr)
	}
	tree := runGit(t, repo, "rev-parse", "HEAD^{tree}")
	if ok, _ := review.ReviewedWithoutStatic(repo, tree); ok {
		t.Fatal("a stale proposal approved the tree")
	}
}

func TestProposeRefusesWhatAnOverrideCannotAccept(t *testing.T) {
	isolateUserConfig(t)
	repo, _ := reviewedRepo(t)
	store, err := review.OpenStore(repo)
	if err != nil {
		t.Fatal(err)
	}
	last, err := store.Last()
	if err != nil {
		t.Fatal(err)
	}
	exit := 1
	last.Mode, last.StaticExit, last.StaticBlocksPush, last.StaticStatus = "both", &exit, true, "findings"
	err = store.Save(*last)
	store.Close()
	if err != nil {
		t.Fatal(err)
	}
	code, _, stderr := runCLI(t, "override", "--root", repo, "--propose", "--reason", "wrong")
	if code == 0 || !strings.Contains(stderr, "static finding at or above the push block level does not allow override") {
		t.Fatalf("propose over a blocking static finding: exit = %d, stderr = %q", code, stderr)
	}
	if code, stdout, _ := runCLI(t, "override", "--root", repo, "--pending"); code != 0 || !strings.Contains(stdout, "no proposed override") {
		t.Fatalf("pending: exit = %d, stdout = %q", code, stdout)
	}
	// A tree changed since the latest check is not proposed unchecked: an
	// earlier check of it may have found what no override accepts.
	if err := os.WriteFile(filepath.Join(repo, "later.txt"), []byte("not reviewed\n"), 0644); err != nil {
		t.Fatal(err)
	}
	code, _, stderr = runCLI(t, "override", "--root", repo, "--propose", "--reason", "wrong")
	if code == 0 || !strings.Contains(stderr, "not the current working tree") {
		t.Fatalf("propose on a changed tree: exit = %d, stderr = %q", code, stderr)
	}
}

// With no check of the working tree, as in a fresh worktree on a release
// commit, an override has nothing to accept. It says what to do next, and an
// agent may propose the tree unchecked, which only a person accepts and the
// override log records as unchecked.
func TestProposeAndAcceptAnUncheckedTree(t *testing.T) {
	isolateUserConfig(t)
	repo, tree := overrideGateRepo(t)

	code, _, stderr := runCLI(t, "override", "--root", repo, "--reason", "release tag")
	if code == 0 || !strings.Contains(stderr, "no slopcop check has run in this checkout") ||
		!strings.Contains(stderr, "slopcop override --propose --reason") {
		t.Fatalf("override with no check: exit = %d, stderr = %q", code, stderr)
	}
	code, stdout, stderr := runCLI(t, "override", "--root", repo, "--propose", "--reason", "release tag of a merged commit")
	if code != 0 || !strings.Contains(stdout, "which no slopcop check has reviewed") ||
		!strings.Contains(stdout, "nothing is approved until a person accepts it") {
		t.Fatalf("propose with no check: exit = %d, stdout = %q, stderr = %q", code, stdout, stderr)
	}
	if code, stdout, _ := runCLI(t, "override", "--root", repo, "--pending"); code != 0 || !strings.Contains(stdout, "no check ran") {
		t.Fatalf("pending: exit = %d, stdout = %q", code, stdout)
	}
	if blocked, reason := gateHook(t, repo, "git push"); !blocked || !strings.Contains(reason, "waits for the user (reason: release tag of a merged commit)") {
		t.Fatalf("gate before acceptance: blocked = %v, reason = %q", blocked, reason)
	}

	code, stdout, stderr = runCLI(t, "override", "--root", repo, "--accept")
	if code != 0 || !strings.Contains(stdout, "approved tree "+tree+" with no slopcop check") {
		t.Fatalf("accept: exit = %d, stdout = %q, stderr = %q", code, stdout, stderr)
	}
	if blocked, reason := gateHook(t, repo, "git push"); blocked {
		t.Fatalf("gate after acceptance: %s", reason)
	}
	logged, err := os.ReadFile(filepath.Join(repo, ".git", "slopcop", "overrides.jsonl"))
	if err != nil {
		t.Fatal(err)
	}
	var entry struct {
		Reason    string `json:"reason"`
		Tree      string `json:"tree"`
		Unchecked bool   `json:"unchecked"`
		Proposal  *struct {
			ID string `json:"id"`
		} `json:"proposal"`
	}
	lines := strings.Split(strings.TrimSpace(string(logged)), "\n")
	if err := json.Unmarshal([]byte(lines[len(lines)-1]), &entry); err != nil {
		t.Fatal(err)
	}
	if !entry.Unchecked || entry.Tree != tree || entry.Reason != "release tag of a merged commit" || entry.Proposal == nil || entry.Proposal.ID == "" {
		t.Fatalf("override log entry: %+v", entry)
	}
	if code, _, stderr := runCLI(t, "override", "--root", repo, "--accept"); code == 0 || !strings.Contains(stderr, "no override is proposed") {
		t.Fatalf("second accept: exit = %d, stderr = %q", code, stderr)
	}
}

// A check that runs after an unchecked proposal governs instead: the
// proposal is no longer pending and cannot be accepted.
// A static-only check keeps no review record, but it is a check: it retires
// an unchecked proposal, and after it none is made.
func TestAStaticCheckRetiresAndRefusesUncheckedProposals(t *testing.T) {
	isolateUserConfig(t)
	repo, tree := overrideGateRepo(t)
	if code, _, stderr := runCLI(t, "override", "--root", repo, "--propose", "--reason", "no check yet"); code != 0 {
		t.Fatalf("propose: %s", stderr)
	}
	if err := review.NoteChecked(repo, tree); err != nil {
		t.Fatal(err)
	}
	if code, stdout, _ := runCLI(t, "override", "--root", repo, "--pending"); code != 0 || !strings.Contains(stdout, "no proposed override") {
		t.Fatalf("pending after a static check: exit = %d, stdout = %q", code, stdout)
	}
	if code, _, stderr := runCLI(t, "override", "--root", repo, "--accept"); code != exitAcceptReviewChanged || !strings.Contains(stderr, "a check has run since, so nothing was accepted") {
		t.Fatalf("accept after a static check: exit = %d, stderr = %q", code, stderr)
	}
	code, _, stderr := runCLI(t, "override", "--root", repo, "--propose", "--reason", "again")
	if code == 0 || !strings.Contains(stderr, "ran only the static half") {
		t.Fatalf("propose after a static check: exit = %d, stderr = %q", code, stderr)
	}
}

func TestACheckRetiresAnUncheckedProposal(t *testing.T) {
	isolateUserConfig(t)
	repo, tree := overrideGateRepo(t)
	if code, _, stderr := runCLI(t, "override", "--root", repo, "--propose", "--reason", "no check yet"); code != 0 {
		t.Fatalf("propose: %s", stderr)
	}
	store, err := review.OpenStore(repo)
	if err != nil {
		t.Fatal(err)
	}
	err = store.Save(review.Record{Mode: "ai", Verdict: review.Verdict{Status: review.StatusFindings, Capture: review.Capture{Tree: tree}}})
	store.Close()
	if err != nil {
		t.Fatal(err)
	}
	if code, stdout, _ := runCLI(t, "override", "--root", repo, "--pending"); code != 0 || !strings.Contains(stdout, "no proposed override") {
		t.Fatalf("pending after a check: exit = %d, stdout = %q", code, stdout)
	}
	if code, _, stderr := runCLI(t, "override", "--root", repo, "--accept"); code != exitAcceptReviewChanged || !strings.Contains(stderr, "a check has run since, so nothing was accepted") {
		t.Fatalf("accept after a check: exit = %d, stderr = %q", code, stderr)
	}
}

func TestAcceptAfterTheStaticHalfChangedIsRefused(t *testing.T) {
	isolateUserConfig(t)
	repo, _ := reviewedRepo(t)
	if code, _, stderr := runCLI(t, "override", "--root", repo, "--propose", "--reason", "wrong"); code != 0 {
		t.Fatalf("propose: %s", stderr)
	}
	// A later check of the same tree reuses the review, and its static half
	// now blocks only on a failed analyzer run, which an override could accept.
	store, err := review.OpenStore(repo)
	if err != nil {
		t.Fatal(err)
	}
	last, err := store.Last()
	if err != nil {
		t.Fatal(err)
	}
	exit := 1
	last.Mode, last.StaticExit, last.StaticBlocksPush, last.StaticRunFailed, last.StaticStatus = "both", &exit, true, true, "failed"
	err = store.Save(*last)
	store.Close()
	if err != nil {
		t.Fatal(err)
	}
	code, _, stderr := runCLI(t, "override", "--root", repo, "--accept")
	if code != exitAcceptReviewChanged || !strings.Contains(stderr, "a later check replaced (its review or static result changed since)") {
		t.Fatalf("accept after the static half changed: exit = %d, stderr = %q", code, stderr)
	}
}

// Each worktree keeps its own proposals, so accept run in another worktree
// of the repository finds none there. It names the worktree where one waits
// and the command that accepts it from anywhere.
func TestAcceptInAnotherWorktreeNamesWhereTheProposalWaits(t *testing.T) {
	isolateUserConfig(t)
	repo, _ := reviewedRepo(t)
	// As the CLI names it, with symbolic links resolved.
	repo = runGit(t, repo, "rev-parse", "--show-toplevel")
	tree := runGit(t, repo, "rev-parse", "HEAD^{tree}")
	parent, err := filepath.EvalSymlinks(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	worktree := filepath.Join(parent, "other worktree")
	runGit(t, repo, "worktree", "add", "--detach", worktree)
	// As git names it: on Windows, with forward slashes.
	worktree = runGit(t, worktree, "rev-parse", "--show-toplevel")
	code, stdout, stderr := runCLI(t, "override", "--root", repo, "--propose", "--reason", "wrong")
	if code != 0 {
		t.Fatalf("propose: %s", stderr)
	}
	if !strings.Contains(stdout, "`slopcop override --accept --root "+quoteShellArg(repo)+"`") {
		t.Fatalf("the proposal does not name its checkout: %q", stdout)
	}
	pending, err := review.PendingProposals(repo)
	if err != nil || len(pending) != 1 {
		t.Fatalf("pending = %v, %v", pending, err)
	}
	id := pending[0].ID

	elsewhere := "But proposal " + id + " waits in worktree " + repo + ": accept it with `slopcop override --accept --root " + quoteShellArg(repo) + "`"
	code, _, stderr = runCLI(t, "override", "--root", worktree, "--accept")
	if code != exitAcceptElsewhere || strings.Count(stderr, "\n") != 1 ||
		!strings.HasPrefix(stderr, "slopcop: no override is proposed in this checkout ("+worktree+"), so nothing was accepted") ||
		!strings.Contains(stderr, elsewhere) {
		t.Fatalf("accept in the other worktree: exit = %d, stderr = %q", code, stderr)
	}
	code, stdout, _ = runCLI(t, "override", "--root", worktree, "--pending")
	if code != 0 || !strings.Contains(stdout, "slopcop: no proposed override waits for a person in this checkout\nslopcop: but proposal "+id+" waits in worktree "+repo) {
		t.Fatalf("pending in the other worktree: exit = %d, stdout = %q", code, stdout)
	}
	if ok, _ := review.ReviewedWithoutStatic(repo, tree); ok {
		t.Fatal("accept in the other worktree approved the tree")
	}

	// The named command accepts it, wherever it runs.
	code, _, stderr = runCLI(t, "override", "--root", repo, "--accept")
	if code != 0 || !strings.HasPrefix(stderr, "slopcop: override "+id+" accepted: tree "+tree+" in "+repo+" is approved for push") {
		t.Fatalf("accept with --root: exit = %d, stderr = %q", code, stderr)
	}
	// The approval ref is shared by every worktree of the repository.
	if ok, _ := review.Reviewed(worktree, tree); !ok {
		t.Fatal("the approval is not visible from the other worktree")
	}
	// Now nothing waits anywhere, so the refusal names no worktree.
	code, _, stderr = runCLI(t, "override", "--root", worktree, "--accept")
	if code != exitAcceptNothingPending || strings.Contains(stderr, "waits in worktree") {
		t.Fatalf("accept after the proposal was accepted: exit = %d, stderr = %q", code, stderr)
	}
}

func TestAcceptAProposalAPersonAlreadyOverrode(t *testing.T) {
	isolateUserConfig(t)
	repo, _ := reviewedRepo(t)
	if code, _, stderr := runCLI(t, "override", "--root", repo, "--propose", "--reason", "wrong"); code != 0 {
		t.Fatalf("propose: %s", stderr)
	}
	if code, _, stderr := runCLI(t, "override", "--root", repo, "--reason", "a person overrode it directly"); code != 0 {
		t.Fatalf("override: %s", stderr)
	}
	code, stdout, stderr := runCLI(t, "override", "--root", repo, "--accept")
	if code != exitAcceptAlreadyAccepted || stdout != "" ||
		stderr != "slopcop: "+review.ErrAlreadyAccepted.Error()+"\n" {
		t.Fatalf("accept after an override: exit = %d, stdout = %q, stderr = %q", code, stdout, stderr)
	}
}

// The success line says when the tree is not yet HEAD's, so the person
// knows to commit before pushing.
func TestAcceptedLineSaysToCommitADirtyTree(t *testing.T) {
	repo := newRepo(t, "git@github.com:BrokkAi/slopcop.git")
	line := acceptedLine(repo, "op-1", "0000000000000000000000000000000000000000")
	if !strings.HasSuffix(line, "is approved for push; commit the working tree unchanged, then push") {
		t.Fatalf("line = %q", line)
	}
}

// A checkout whose own review is already accepted still names a proposal
// that waits in another worktree.
func TestAlreadyAcceptedNamesAProposalInAnotherWorktree(t *testing.T) {
	isolateUserConfig(t)
	repo, _ := reviewedRepo(t)
	parent, err := filepath.EvalSymlinks(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	worktree := filepath.Join(parent, "wt")
	runGit(t, repo, "worktree", "add", "--detach", worktree)
	worktree = runGit(t, worktree, "rev-parse", "--show-toplevel")
	store, err := review.OpenStore(worktree)
	if err != nil {
		t.Fatal(err)
	}
	verdict := review.Verdict{Status: review.StatusFindings, Capture: review.Capture{Tree: runGit(t, worktree, "rev-parse", "HEAD^{tree}")}, Reviewers: []review.Reviewer{
		{Name: "1-terra", Status: review.StatusFindings, Text: reviewReply},
	}}
	err = store.Save(review.Record{Mode: "ai", Verdict: verdict})
	store.Close()
	if err != nil {
		t.Fatal(err)
	}
	if code, _, stderr := runCLI(t, "override", "--root", worktree, "--propose", "--reason", "wrong there"); code != 0 {
		t.Fatalf("propose in the worktree: %s", stderr)
	}
	if code, _, stderr := runCLI(t, "override", "--root", repo, "--reason", "accepted here"); code != 0 {
		t.Fatalf("override here: %s", stderr)
	}
	code, _, stderr := runCLI(t, "override", "--root", repo, "--accept")
	if code != exitAcceptAlreadyAccepted || !strings.Contains(stderr, "waits in worktree "+worktree+": accept it with `"+acceptCommandFor(worktree)+"`") {
		t.Fatalf("accept here: exit = %d, stderr = %q", code, stderr)
	}
}
