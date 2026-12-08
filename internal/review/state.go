package review

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"slices"
	"sort"
	"strconv"
	"strings"
	"time"

	"github.com/BrokkAi/slopcop/internal/gitx"
)

// ErrBusy means another process owns the checkout's review state lock.
var ErrBusy = errors.New("another slopcop review or override is running in this checkout")

// storeLockPoll is how often a waiting process tries the review state lock.
const storeLockPoll = 100 * time.Millisecond

// Store owns the checkout's review state lock until Close. The state is under
// the worktree's own git directory, so worktrees do not contend for it.
type Store struct {
	root, dir string
	lock      *os.File
}

// EnsureDir creates the checkout's review state directory without taking its
// lock. Its presence arms the push gate, so a check that approves a tree
// without opening the store still arms the gate for the trees after it.
func EnsureDir(root string) error {
	_, err := ensureDir(root)
	return err
}

func ensureDir(root string) (string, error) {
	gitDir, err := gitx.Run(root, "rev-parse", "--absolute-git-dir")
	if err != nil {
		return "", err
	}
	dir := filepath.Join(gitDir, "slopcop")
	return dir, os.MkdirAll(dir, 0700)
}

// OpenStore creates the checkout's state directory and takes its exclusive
// lock, or returns ErrBusy at once if another process holds it.
func OpenStore(root string) (*Store, error) {
	store, _, err := WaitStore(context.Background(), root, 0, nil)
	return store, err
}

// WaitStore is OpenStore that waits up to limit for another process to release
// the lock, calling waiting once if it has to. It returns ErrBusy when the
// limit runs out and ctx's error when ctx ends first. waited says the lock was
// not free at first, so anything read from the checkout before may be stale.
func WaitStore(ctx context.Context, root string, limit time.Duration, waiting func()) (store *Store, waited bool, err error) {
	dir, err := ensureDir(root)
	if err != nil {
		return nil, false, err
	}
	f, err := os.OpenFile(filepath.Join(dir, "lock"), os.O_CREATE|os.O_RDWR, 0600)
	if err != nil {
		return nil, false, err
	}
	deadline := time.Now().Add(limit)
	for {
		err = lockFile(f)
		if err == nil {
			return &Store{root, dir, f}, waited, nil
		}
		if !lockBusy(err) {
			f.Close()
			return nil, waited, fmt.Errorf("lock review state: %w", err)
		}
		remaining := time.Until(deadline)
		if remaining <= 0 {
			f.Close()
			return nil, waited, ErrBusy
		}
		if !waited {
			waited = true
			if waiting != nil {
				waiting()
			}
		}
		select {
		case <-ctx.Done():
			f.Close()
			return nil, waited, ctx.Err()
		case <-time.After(min(remaining, storeLockPoll)):
		}
	}
}

// Close releases the lock and closes its file handle.
func (s *Store) Close() error {
	if s == nil || s.lock == nil {
		return nil
	}
	err := unlockFile(s.lock)
	closeErr := s.lock.Close()
	s.lock = nil
	if err != nil {
		return err
	}
	return closeErr
}
func (s *Store) read(name string) (*Record, error) {
	b, err := os.ReadFile(filepath.Join(s.dir, name))
	if errors.Is(err, os.ErrNotExist) {
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	var r Record
	if err = json.Unmarshal(b, &r); err != nil {
		return nil, err
	}
	return &r, nil
}

// Last returns the most recent review record, or nil if none exists.
func (s *Store) Last() (*Record, error) { return s.read("last.json") }
func (s *Store) write(name string, value any) error {
	b, err := json.MarshalIndent(value, "", "  ")
	if err != nil {
		return err
	}
	f, err := os.CreateTemp(s.dir, "last-*.tmp")
	if err != nil {
		return err
	}
	defer os.Remove(f.Name())
	if _, err = f.Write(b); err == nil {
		err = f.Sync()
	}
	closeErr := f.Close()
	if err != nil {
		return err
	}
	if closeErr != nil {
		return closeErr
	}
	return os.Rename(f.Name(), filepath.Join(s.dir, name))
}

// parseVerdict treats empty or errored reviewer replies as failed, and so a
// reply that is no verdict because it ends in the clean reply after other
// text, which a saved review may hold from before that rule.
func parseVerdict(r Reviewer) Status {
	if r.Error != "" || strings.TrimSpace(r.Text) == "" || proseBeforeClean(r.Text) {
		return StatusFailed
	}
	if strings.TrimSpace(r.Text) == CleanReply {
		return StatusClean
	}
	return StatusFindings
}

// reviewStatus keeps any finding, and is otherwise clean when at least min
// reviewers finished, so one reviewer that keeps failing cannot block a
// change the others reviewed. The failure stays in the reviewer's result.
// incomplete reports fewer than min finished reviewers, findings or not.
func reviewStatus(rs []Reviewer, min int) (status Status, incomplete bool) {
	completed, findings := 0, false
	for _, r := range rs {
		switch parseVerdict(r) {
		case StatusFindings:
			completed++
			findings = true
		case StatusClean:
			completed++
		}
	}
	incomplete = completed < max(min, 1)
	switch {
	case findings:
		return StatusFindings, incomplete
	case incomplete:
		return StatusFailed, true
	}
	return StatusClean, false
}

// groupVerdict fails on any reviewer failure and retains any finding. An
// override and the reuse of an earlier review need every reviewer complete.
// Each reviewer slot is judged by slotOutcomes, so a primary that failed and
// was replaced by a fallback that finished counts as finished.
func groupVerdict(rs []Reviewer) Status {
	if len(rs) == 0 {
		return StatusFailed
	}
	out := StatusClean
	for _, r := range slotOutcomes(rs) {
		v := parseVerdict(r)
		if v == StatusFailed {
			return v
		}
		if v == StatusFindings {
			out = v
		}
	}
	return out
}

// slotOutcomes returns, for each primary reviewer in order, the reviewer
// whose reply decides its slot: the last fallback that stood in for it, or
// the primary itself when none did.
func slotOutcomes(rs []Reviewer) []Reviewer {
	last := map[string]Reviewer{}
	for _, r := range rs {
		if r.StandsInFor != "" {
			last[r.StandsInFor] = r
		}
	}
	var out []Reviewer
	for _, r := range rs {
		if r.StandsInFor != "" {
			continue
		}
		if standIn, ok := last[r.Name]; ok {
			r = standIn
		}
		out = append(out, r)
	}
	return out
}

// Overridable says whether `slopcop override` can accept the verdict's
// findings as far as the review goes: it has findings and every reviewer
// finished and read the change. The static half must also not block the push.
func (v Verdict) Overridable() bool {
	return v.Status == StatusFindings && groupVerdict(v.Reviewers) == StatusFindings && v.unreadChange() == ""
}

// Save atomically stores a record, adds its findings to the checked-out
// branch's rounds for later reviews, and forgets those rounds once a review
// is clean.
func (s *Store) Save(r Record) error { return s.saveOn(s.branch(), r) }

// saveOn is Save for a review of a snapshot taken on the named branch. Its
// rounds stay that branch's when the checkout has moved to another one since.
func (s *Store) saveOn(branch string, r Record) error {
	if err := s.recordRound(branch, r); err != nil {
		return err
	}
	if r.Status == StatusClean {
		if err := s.clearRounds(branch, r.Capture); err != nil {
			return err
		}
	}
	return s.write("last.json", r)
}

// NotRun is why a blocking static half checked nothing, for an override to
// accept: StaticRan when it did run, or it blocks for a finding.
type NotRun string

const (
	// StaticRan is a static half that ran, or blocks for a reason of its own.
	StaticRan NotRun = ""
	// StaticRunFailed is a static half whose analyzer run failed.
	StaticRunFailed NotRun = "run_failed"
	// StaticRateLimited is a static half the service refused with
	// rate_limited. The limit says nothing about the change, but nor does
	// it say what the service knows of it: an earlier check of the tree may
	// still be running or have found something, and the workspace may not
	// check the repository at all. So only a person may accept it.
	StaticRateLimited NotRun = "rate_limited"
)

// ErrRateLimitedNeedsPerson refuses an agent's override of a tree whose
// static half the service rate-limited: only a person may accept it.
var ErrRateLimitedNeedsPerson = errors.New("the service rate-limited the static check, so it checked nothing and only a person may accept the tree: wait and run `slopcop check` again, or propose it with `slopcop override --propose --reason \"...\"` for them to accept")

// SetStatic records the hosted half's exit and status for override checks.
// notRun says the half blocks only because it checked nothing, and why.
func (s *Store) SetStatic(code int, status string, blocks bool, notRun NotRun) error {
	r, err := s.Last()
	if err != nil {
		return err
	}
	if r == nil {
		return errors.New("no last review")
	}
	r.StaticExit = &code
	r.StaticStatus = status
	r.StaticBlocksPush = blocks
	r.StaticRunFailed = blocks && notRun != StaticRan
	r.StaticNotRun = StaticRan
	if r.StaticRunFailed {
		r.StaticNotRun = notRun
	}
	return s.write("last.json", *r)
}

// SetCheck records the hosted check that ran beside the review v, when the
// latest record is that review. A record of anything else keeps its own.
func (s *Store) SetCheck(ref CheckRef, v Verdict) error {
	r, err := s.Last()
	if err != nil || r == nil {
		return err
	}
	if r.Capture.Tree != v.Capture.Tree || !r.Time.Equal(v.Time) {
		return nil
	}
	r.Check = &ref
	return s.write("last.json", *r)
}

// SetStaticRequired records on the review v, when the latest record is that
// review, that the static half could have run beside it. A record of
// anything else keeps its own.
func (s *Store) SetStaticRequired(v Verdict) error {
	r, err := s.Last()
	if err != nil || r == nil {
		return err
	}
	if r.Capture.Tree != v.Capture.Tree || !r.Time.Equal(v.Time) {
		return nil
	}
	r.StaticRequired = true
	return s.write("last.json", *r)
}

// ErrStaticRequired refuses to approve a tree on a review-only record where
// the static half could have run.
var ErrStaticRequired = errors.New("the last check ran only the review (--mode ai), and this repository can run the static check; run `slopcop check` so both halves check the tree, then override what remains")

// overrideLog is the append-only log of whole-review overrides.
const overrideLog = "overrides.jsonl"

// overrideLogEntry is one line of overrideLog. Record has Accepted set, except
// in an entry from a release that did not record it.
//
// An override of a tree no check reviewed, accepted by a person from an
// unchecked proposal, has no Record: it names the Tree, sets Unchecked, and
// keeps the Proposal it came from.
type overrideLogEntry struct {
	Time      time.Time         `json:"time"`
	Reason    string            `json:"reason"`
	Record    *Record           `json:"record"`
	Tree      string            `json:"tree,omitempty"`
	Unchecked bool              `json:"unchecked,omitempty"`
	Proposal  *AcceptedProposal `json:"proposal,omitempty"`
}

// StaticRunFailedOnly says the record's static half blocks the push only
// because it checked nothing: its analyzer run failed, which an override may
// accept, or the service rate-limited it, which only a person may.
func (r Record) StaticRunFailedOnly() bool {
	return r.StaticExit != nil && r.StaticBlocksPush && r.StaticRunFailed
}

// Override logs a justified acceptance, keeps the reason for later rounds,
// and marks only the reviewed tree approved. It accepts the findings of a
// complete review, and a static half that blocks only because its analyzer
// run failed when the review passed or its findings are accepted with it. A
// static half the service rate-limited needs a person: Propose and Accept.
func (s *Store) Override(reason, currentTree string) error {
	return s.override(reason, currentTree, nil)
}

// overridable returns the latest record when an override may accept it for
// currentTree, and why not otherwise. It writes nothing. forPerson says the
// override is a person's decision: a proposal for them to accept, or their
// acceptance of one.
func (s *Store) overridable(currentTree string, forPerson bool) (*Record, error) {
	r, err := s.Last()
	if err != nil {
		return nil, err
	}
	if r == nil {
		checked, err := checkedIn(s.dir)
		if err != nil {
			return nil, err
		}
		if checked != nil {
			// A static-only check keeps no review record.
			return nil, fmt.Errorf("the latest check here, of tree %s, ran only the static half and kept no review to override, and no override accepts a blocking static finding. Fix what it reported and run `slopcop check` again", checked.Tree)
		}
		return nil, ErrUnchecked
	}
	if r.Capture.Tree != currentTree {
		return nil, fmt.Errorf("the latest check was of tree %s, not the current working tree %s, so an override would accept findings about something else. Run `slopcop check` on the working tree, then override what it reports", r.Capture.Tree, currentTree)
	}
	if r.StaticRequired {
		return nil, ErrStaticRequired
	}
	runFailed := r.StaticRunFailedOnly()
	if runFailed && r.StaticNotRun == StaticRateLimited && !forPerson {
		return nil, ErrRateLimitedNeedsPerson
	}
	if r.StaticExit != nil && r.StaticBlocksPush && !runFailed {
		if r.StaticStatus == "findings" {
			return nil, errors.New("static finding at or above the push block level does not allow override")
		}
		return nil, fmt.Errorf("static status %s does not allow override", r.StaticStatus)
	}
	// The check recorded runFailed only beside a review it judged to pass,
	// an empty one included, or whose findings are overridable.
	if !r.Verdict.Overridable() && !runFailed {
		return nil, notOverridable(r.Verdict)
	}
	// The review may have left a finding out, or its reviewers may have been
	// told to, because of a finding override since undone.
	if hold, err := OverridesHold(s.root, r.Verdict); err != nil {
		return nil, err
	} else if !hold {
		return nil, errors.New("a finding override this review relied on was undone since; run slopcop check again before overriding")
	}
	return r, nil
}

// notOverridable says why an override cannot accept a review's findings. A
// review with findings can still fail to qualify, when a reviewer did not
// finish or did not read the change, and the reason must say which.
func notOverridable(v Verdict) error {
	if v.Status == StatusFindings {
		if unread := v.unreadChange(); unread != "" {
			return fmt.Errorf("the latest check of this tree has review findings, but a reviewer did not read the whole change (%s), so an override cannot accept them; run `slopcop check` again, or override a wrong finding by its id with `slopcop override <rv-id>`", unread)
		}
		for _, r := range slotOutcomes(v.Reviewers) {
			if parseVerdict(r) == StatusFailed {
				return fmt.Errorf("the latest check of this tree has review findings, but reviewer %s did not finish (%s), so an override cannot accept them; run `slopcop check` again, or override a wrong finding by its id with `slopcop override <rv-id>`", r.Name, failureText(r))
			}
		}
	}
	return fmt.Errorf("the latest check of this tree did not finish with findings to accept (review status %s), so there is nothing to override; run `slopcop check` again", v.Status)
}

// checkedFile notes the tree the latest check judged, whatever its mode: a
// static-only check keeps no review record, and an unchecked proposal needs
// to know that no check of any kind has run.
const checkedFile = "checked.json"

// checkedNote is checkedFile's content.
type checkedNote struct {
	Tree string    `json:"tree"`
	Time time.Time `json:"time"`
}

// NoteChecked records that a check judged tree in root's checkout.
func NoteChecked(root, tree string) error {
	dir, err := ensureDir(root)
	if err != nil {
		return err
	}
	return (&Store{root: root, dir: dir}).write(checkedFile, checkedNote{Tree: tree, Time: time.Now().UTC()})
}

// staticApprovalDir holds one note per tree a static-only check approved,
// written when it approved it: the newest staticApprovalsKept of them. A
// full check whose review hung reads the note at its end, to tell a static
// approval given while it ran from one the tree had before. A file per tree
// lets static checks of different trees note theirs at once.
const staticApprovalDir = "static-approvals"

// staticApprovalsKept bounds the notes kept in staticApprovalDir.
const staticApprovalsKept = 32

// NoteStaticApproval records that a static-only check approves tree now. It
// runs before the approval ref is written, so a full check that ends in
// between and sees the ref sees the note too.
func NoteStaticApproval(root, tree string) error {
	dir, err := ensureDir(root)
	if err != nil {
		return err
	}
	notes := filepath.Join(dir, staticApprovalDir)
	if err := os.MkdirAll(notes, 0700); err != nil {
		return err
	}
	stamp, err := time.Now().UTC().MarshalText()
	if err != nil {
		return err
	}
	if err := writeFileAtomic(filepath.Join(notes, tree), stamp); err != nil {
		return err
	}
	pruneStaticApprovals(notes)
	return nil
}

// writeFileAtomic replaces path with data through a temporary file, so a
// reader sees the old note or the new one, never part of one.
func writeFileAtomic(path string, data []byte) error {
	tmp, err := os.CreateTemp(filepath.Dir(path), ".note-*")
	if err != nil {
		return err
	}
	_, err = tmp.Write(data)
	if closeErr := tmp.Close(); err == nil {
		err = closeErr
	}
	if err == nil {
		err = os.Rename(tmp.Name(), path)
	}
	if err != nil {
		_ = os.Remove(tmp.Name())
	}
	return err
}

// pruneStaticApprovals removes all but the newest staticApprovalsKept notes.
func pruneStaticApprovals(notes string) {
	entries, err := os.ReadDir(notes)
	if err != nil || len(entries) <= staticApprovalsKept {
		return
	}
	type note struct {
		name string
		at   time.Time
	}
	var all []note
	for _, e := range entries {
		if info, err := e.Info(); err == nil && !strings.HasPrefix(e.Name(), ".") {
			all = append(all, note{e.Name(), info.ModTime()})
		}
	}
	sort.Slice(all, func(i, j int) bool { return all[i].at.After(all[j].at) })
	for _, n := range all[min(staticApprovalsKept, len(all)):] {
		_ = os.Remove(filepath.Join(notes, n.name))
	}
}

// ForgetStaticApproval removes tree's note, as when a later static-only check
// of it does not approve it: an earlier approval no longer stands for it.
func ForgetStaticApproval(root, tree string) error {
	dir, err := ensureDir(root)
	if err != nil {
		return err
	}
	err = os.Remove(filepath.Join(dir, staticApprovalDir, tree))
	if errors.Is(err, os.ErrNotExist) {
		return nil
	}
	return err
}

// StaticApprovedSince reports whether a static-only check approved tree at or
// after since, and no later one withdrew it. An unreadable note reads as none.
func StaticApprovedSince(root, tree string, since time.Time) bool {
	dir, err := ensureDir(root)
	if err != nil {
		return false
	}
	b, err := os.ReadFile(filepath.Join(dir, staticApprovalDir, tree))
	if err != nil {
		return false
	}
	var at time.Time
	if at.UnmarshalText(b) != nil {
		return false
	}
	return !at.Before(since)
}

// checkedIn reads the note of the latest check in dir, nil when none ran.
func checkedIn(dir string) (*checkedNote, error) {
	b, err := os.ReadFile(filepath.Join(dir, checkedFile))
	if errors.Is(err, os.ErrNotExist) {
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	var note checkedNote
	if err := json.Unmarshal(b, &note); err != nil {
		return nil, err
	}
	return &note, nil
}

// ErrUnchecked refuses an override where no check has run in the checkout, so
// nothing reviewed the working tree. A checkout whose latest check was of
// another tree is told to check again instead: an earlier check of this tree
// may have found what no override accepts.
var ErrUnchecked = errors.New("no slopcop check has run in this checkout, so there are no findings to accept. Run `slopcop check` and override what it reports; if the check cannot run, propose an override with `slopcop override --propose --reason \"...\"` for a person to accept, which records that no check ran")

// override is Override, recording the proposal it accepts when there is one.
func (s *Store) override(reason, currentTree string, proposal *AcceptedProposal) error {
	if strings.TrimSpace(reason) == "" {
		return errors.New("override requires a nonempty reason")
	}
	r, err := s.overridable(currentTree, proposal != nil)
	if err != nil {
		return err
	}
	if proposal != nil && !proposal.matches(*r) {
		return ErrProposalStale
	}
	accepted := *r
	accepted.Accepted = &AcceptedOverride{Reason: strings.TrimSpace(reason), Time: time.Now().UTC(), Proposal: proposal}
	f, err := os.OpenFile(filepath.Join(s.dir, overrideLog), os.O_CREATE|os.O_APPEND|os.O_WRONLY, 0600)
	if err != nil {
		return err
	}
	err = json.NewEncoder(f).Encode(overrideLogEntry{Time: accepted.Accepted.Time, Reason: reason, Record: &accepted})
	if err == nil {
		err = f.Sync()
	}
	closeErr := f.Close()
	if err != nil {
		return err
	}
	if closeErr != nil {
		return closeErr
	}
	// Recorded before the approval: if the approval then fails, the record
	// names an override that OverrideState reports as not in effect.
	if err = s.write("last.json", accepted); err != nil {
		return err
	}
	mark := MarkReviewed
	if r.Mode == "ai" {
		mark = MarkReviewedWithoutStatic
	}
	if err = mark(s.root, currentTree); err != nil {
		return err
	}
	// An undo that ran after the check above withdrew the approvals it knew
	// of, not this one; then this one does not stand either.
	if hold, err := OverridesHold(s.root, r.Verdict); err != nil || !hold {
		if unmarkErr := Unmark(s.root, currentTree); unmarkErr != nil {
			return unmarkErr
		}
		if err != nil {
			return err
		}
		return errors.New("a finding override this review relied on was undone while overriding; run slopcop check again")
	}
	// Later rounds show reviewers the reason beside the findings it answers,
	// and leave out repeats of them at unchanged lines, so the round gets it
	// only once the override has taken effect. A clean review has none, and
	// the reason is about the static half. If the round cannot take it, the
	// approval goes too, so the command fails as a whole. A crash between
	// the approval and this leaves a round without the reason, which only
	// shows later reviewers more.
	if r.Verdict.Status == StatusFindings {
		if err = s.overrideRound(*r, reason); err != nil {
			return errors.Join(err, Unmark(s.root, currentTree))
		}
	}
	return nil
}

// overrideUnchecked approves tree on an unchecked proposal a person accepted:
// no check reviewed it, and the override log says so, with the reason and the
// proposal. It keeps no round, as there are no findings, and leaves the
// latest check record, which is absent, as it is.
func (s *Store) overrideUnchecked(reason, tree string, proposal AcceptedProposal) error {
	reason = strings.TrimSpace(reason)
	if reason == "" {
		return errors.New("override requires a nonempty reason")
	}
	f, err := os.OpenFile(filepath.Join(s.dir, overrideLog), os.O_CREATE|os.O_APPEND|os.O_WRONLY, 0600)
	if err != nil {
		return err
	}
	err = json.NewEncoder(f).Encode(overrideLogEntry{Time: time.Now().UTC(), Reason: reason, Tree: tree, Unchecked: true, Proposal: &proposal})
	if err == nil {
		err = f.Sync()
	}
	if closeErr := f.Close(); err == nil {
		err = closeErr
	}
	if err != nil {
		return err
	}
	if err = MarkReviewed(s.root, tree); err != nil {
		return err
	}
	// A static-only check takes no store lock. It notes itself before it
	// approves or withdraws an approval, so one that finished while this ran
	// either withdraws this approval after it or is seen here.
	checked, err := checkedIn(s.dir)
	if err != nil || checked != nil {
		if unmarkErr := Unmark(s.root, tree); unmarkErr != nil {
			return unmarkErr
		}
		if err != nil {
			return err
		}
		return errors.New("a check ran in this checkout while the unchecked override was accepted, so its result governs; nothing was approved. Read its result")
	}
	return nil
}

// reviewOnlyRef marks an approval that only the review gave, with no static
// half beside it. The push gate refuses such an approval once the static half
// can run, so `--mode ai` stands in for it only while it cannot.
func reviewOnlyRef(tree string) string { return "refs/slopcop/review-only/" + tree }

// MarkReviewed creates the approval ref for a reviewed tree, and withdraws
// any mark that a review alone approved it.
func MarkReviewed(root, tree string) error {
	return updateRefs(root, "delete "+reviewOnlyRef(tree), "update "+approvalRef(tree)+" "+tree)
}

// MarkReviewedWithoutStatic creates the approval ref for a tree only a review
// checked, marked as such for the push gate.
func MarkReviewedWithoutStatic(root, tree string) error {
	return updateRefs(root, "update "+reviewOnlyRef(tree)+" "+tree, "update "+approvalRef(tree)+" "+tree)
}

// ReviewedWithoutStatic reports whether the tree's approval came from a
// review alone.
func ReviewedWithoutStatic(root, tree string) (bool, error) {
	return refExists(root, reviewOnlyRef(tree))
}

// Unmark removes the approval ref for a tree. Deleting an absent ref succeeds.
func Unmark(root, tree string) error {
	return updateRefs(root, "delete "+approvalRef(tree), "delete "+reviewOnlyRef(tree))
}

func approvalRef(tree string) string { return "refs/slopcop/reviewed/" + tree }

// updateRefs applies update-ref commands in one transaction, so an approval
// and its review-only mark never part, even when checks in two worktrees of
// the same repository, which share these refs but not a review lock, change
// them at once.
func updateRefs(root string, commands ...string) error {
	_, err := gitx.RunInput(root, nil, []byte(strings.Join(commands, "\n")+"\n"), "update-ref", "--stdin")
	return err
}

func refExists(root, ref string) (bool, error) {
	found, err := gitx.Run(root, "for-each-ref", "--format=%(refname)", ref)
	if err != nil {
		return false, err
	}
	return found == ref, nil
}

// ApprovedTrees lists the trees with an approval ref in the repository at
// root.
func ApprovedTrees(root string) ([]string, error) {
	out, err := gitx.Run(root, "for-each-ref", "--format=%(refname:lstrip=3)", "refs/slopcop/reviewed/")
	if err != nil || out == "" {
		return nil, err
	}
	return strings.Split(out, "\n"), nil
}

// Reviewed reports whether the exact tree has an approval ref.
func Reviewed(root, tree string) (bool, error) {
	return refExists(root, "refs/slopcop/reviewed/"+tree)
}

// NewCapture resolves the base tree and records the diffstat for a snapshot
// of the checked-out branch taken just now.
func NewCapture(root, baseCommit, tree string) (Capture, error) {
	return NewFilteredCapture(root, gitx.CurrentBranch(root), baseCommit, tree, tree)
}

// NewFilteredCapture keeps the complete snapshot's identity while recording
// the smaller tree whose changes are in review scope. branch is the branch
// that was checked out when the snapshot was taken, "" for a detached HEAD.
func NewFilteredCapture(root, branch, baseCommit, tree, diffTree string) (Capture, error) {
	return NewCaptureWithBaseTree(root, branch, baseCommit, "", tree, diffTree, nil, "")
}

func NewCaptureWithBaseTree(root, branch, baseCommit, baseTree, tree, diffTree string, mergedIn []string, unattributed string) (Capture, error) {
	var err error
	if baseTree == "" {
		baseTree, err = gitx.Run(root, "rev-parse", baseCommit+"^{tree}")
		if err != nil {
			return Capture{}, err
		}
	}
	if diffTree == "" {
		diffTree = tree
	}
	stat, err := gitx.RunWithoutRepoAttributes(root, "diff", "--no-ext-diff", "--no-textconv", "--ignore-submodules=none", "--numstat", baseTree, diffTree)
	capture := Capture{BaseCommit: baseCommit, BaseTree: baseTree, Tree: tree, Numstat: strings.TrimSpace(string(stat)), Branch: branch, MergedIn: mergedIn, Unattributed: unattributed}
	for _, line := range strings.Split(capture.Numstat, "\n") {
		cols := strings.Split(line, "\t")
		if len(cols) >= 3 {
			a, _ := strconv.Atoi(cols[0])
			d, _ := strconv.Atoi(cols[1])
			capture.ChangedLines += a + d
		}
	}
	if diffTree != tree {
		capture.DiffTree = diffTree
	}
	return capture, err
}

// SetLeftOut records files, the changed files the check kept out of the
// reviewed tree, on the capture, with how the change touches each: added,
// modified or deleted between BaseTree and Tree. A file that tree does not
// change is dropped.
func (c *Capture) SetLeftOut(root string, files []LeftOutFile) error {
	if len(files) == 0 {
		c.LeftOut = nil
		return nil
	}
	out, err := gitx.RunBytes(root, nil, "-c", "core.quotePath=false", "diff", "--no-ext-diff", "--no-textconv", "--ignore-submodules=none", "--name-status", "-z", "--no-renames", c.BaseTree, c.Tree)
	if err != nil {
		return err
	}
	changes := map[string]string{}
	fields := bytes.Split(out, []byte{0})
	for i := 0; i+1 < len(fields); i += 2 {
		status, name := string(fields[i]), string(fields[i+1])
		switch {
		case strings.HasPrefix(status, "A"):
			changes[name] = "added"
		case strings.HasPrefix(status, "D"):
			changes[name] = "deleted"
		case status != "":
			changes[name] = "modified"
		}
	}
	var leftOut []LeftOutFile
	for _, file := range files {
		if change := changes[file.Path]; change != "" {
			file.Change = change
			leftOut = append(leftOut, file)
		}
	}
	slices.SortFunc(leftOut, func(a, b LeftOutFile) int { return strings.Compare(a.Path, b.Path) })
	c.LeftOut = leftOut
	return nil
}
