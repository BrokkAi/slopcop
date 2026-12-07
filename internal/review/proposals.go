package review

import (
	"bufio"
	"crypto/rand"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"time"

	"github.com/BrokkAi/slopcop/internal/gitx"
)

// proposalLog is the append-only log of proposed overrides and of their
// acceptance, beside overrideLog.
const proposalLog = "proposals.jsonl"

// Proposal is an override of a whole review that an agent proposed with
// `slopcop override --propose` and that only a person accepts, with
// `slopcop override --accept`. It approves nothing by itself.
type Proposal struct {
	ID   string    `json:"id"`
	Time time.Time `json:"time"`
	// Tree is the working tree the review checked and the proposal is for.
	Tree string `json:"tree"`
	// ReviewTime and Findings name the review the proposal answers, so a
	// later check of the same tree does not inherit it.
	ReviewTime time.Time `json:"reviewTime"`
	Findings   []string  `json:"findings,omitempty"`
	// Record is a digest of the whole check record the proposal answers, so
	// a later check that reuses the review but changes the static half does
	// not inherit it either.
	Record string `json:"record"`
	Reason string `json:"reason"`
	// Category is one of OverrideCategories, or "" when none was given. An
	// accepted proposal is reported with it.
	Category string `json:"category,omitempty"`
	// Unchecked says no check, of either half, had run in the checkout when
	// the proposal was made, so nothing reviewed Tree. It answers no review, so it has no
	// ReviewTime, Findings or Record, and the first check retires it, as the
	// check's result then governs. Accepting it approves Tree with no check,
	// and the override log records that.
	Unchecked bool `json:"unchecked,omitempty"`
	// AcceptedAt is set once a person accepted it.
	AcceptedAt *time.Time `json:"acceptedAt,omitempty"`
	// Retired is set when a person accepted another proposal for the same
	// check record; it can no longer be accepted.
	Retired bool `json:"retired,omitempty"`
}

// AcceptedProposal is the proposal an override was accepted from, as the
// override record keeps it.
type AcceptedProposal struct {
	ID         string    `json:"id"`
	ProposedAt time.Time `json:"proposedAt"`
	Tree       string    `json:"tree"`
	ReviewTime time.Time `json:"reviewTime"`
	Findings   []string  `json:"findings,omitempty"`
	Record     string    `json:"record"`
	Unchecked  bool      `json:"unchecked,omitempty"`
}

// ErrNoProposal says there is no proposed override to accept.
var ErrNoProposal = errors.New("no override is proposed for this clone; an agent proposes one with `slopcop override --propose --reason \"...\"`")

// ErrAlreadyAccepted refuses a proposal for a review an override has already
// accepted, such as an older proposal beside the one accepted.
var ErrAlreadyAccepted = errors.New("the latest review's findings are already accepted for this tree; nothing was changed")

// ErrProposalStale refuses a proposal whose tree or review has changed since.
// Accept returns it as a *StaleProposalError, which says which changed.
var ErrProposalStale = errors.New("the latest proposed override is for a tree or review that has changed since, so nothing was accepted; run `slopcop check` again and propose again if the findings are still wrong")

// StaleProposalError refuses the newest open proposal because the working
// tree or the review changed since it was proposed. It matches
// ErrProposalStale.
type StaleProposalError struct {
	// Proposal is the newest open proposal.
	Proposal Proposal
	// CurrentTree is the working tree now.
	CurrentTree string
	// TreeChanged says the proposal still answers the latest review, but the
	// working tree differs from the tree it was proposed for. Otherwise a
	// later check replaced the review it answered.
	TreeChanged bool
}

func (e *StaleProposalError) Error() string {
	if e.TreeChanged {
		return fmt.Sprintf("proposed override %s is for tree %s, but the working tree changed since and is now %s, so nothing was accepted. Run `slopcop check` on it, and propose again if the findings are still wrong",
			e.Proposal.ID, e.Proposal.Tree, e.CurrentTree)
	}
	if e.Proposal.Unchecked {
		return fmt.Sprintf("proposed override %s was for a checkout no check had run in, and a check has run since, so nothing was accepted. Read that check's result, and propose again if its findings are wrong", e.Proposal.ID)
	}
	return fmt.Sprintf("proposed override %s answers a check that a later check replaced (its review or static result changed since), so nothing was accepted. Read that check's result, and propose again if its findings are still wrong", e.Proposal.ID)
}

// Is makes a StaleProposalError match ErrProposalStale.
func (e *StaleProposalError) Is(target error) bool { return target == ErrProposalStale }

// proposalEvent is one line of proposalLog: a proposal, or the acceptance of
// the proposal with ID.
type proposalEvent struct {
	Proposal *Proposal `json:"proposal,omitempty"`
	Accepted string    `json:"accepted,omitempty"`
	// Retired are the proposals the acceptance made moot.
	Retired []string  `json:"retired,omitempty"`
	Time    time.Time `json:"time"`
}

// matches says the proposal answers record r: the same tree, review and
// findings.
func (p AcceptedProposal) matches(r Record) bool {
	return p.Tree == r.Capture.Tree && p.ReviewTime.Equal(r.Time) && slices.Equal(p.Findings, findingIDs(r.Verdict)) &&
		p.Record != "" && p.Record == recordDigest(r)
}

// recordDigest hashes a check record as a proposal saw it, before any
// override accepted it.
func recordDigest(r Record) string {
	r.Accepted = nil
	b, err := json.Marshal(r)
	if err != nil {
		return ""
	}
	sum := sha256.Sum256(b)
	return hex.EncodeToString(sum[:])
}

// open says the proposal may still be accepted.
func (p Proposal) open() bool { return p.AcceptedAt == nil && !p.Retired }

// answers says the proposal is about the clone's latest check record r, nil
// when no check has run: a proposal of a review answers that review, and an
// unchecked one answers only a checkout where no check has run, of either
// half: checked says one has.
func (p Proposal) answers(r *Record, checked bool) bool {
	if p.Unchecked {
		return r == nil && !checked
	}
	return r != nil && p.accepted().matches(*r)
}

func (p Proposal) accepted() AcceptedProposal {
	return AcceptedProposal{ID: p.ID, ProposedAt: p.Time, Tree: p.Tree, ReviewTime: p.ReviewTime, Findings: p.Findings, Record: p.Record, Unchecked: p.Unchecked}
}

func findingIDs(v Verdict) []string {
	var ids []string
	for _, f := range v.Findings() {
		ids = append(ids, f.ID)
	}
	return ids
}

// Propose records a proposed override of the latest review for currentTree,
// after checking that an override could accept it now. When no check has
// reviewed currentTree, it records an unchecked proposal for that tree
// instead, which a person may accept knowing that nothing checked it. It
// approves nothing.
func (s *Store) Propose(reason, category, currentTree string) (Proposal, error) {
	reason = strings.TrimSpace(reason)
	if reason == "" {
		return Proposal{}, errors.New("a proposed override requires a nonempty reason")
	}
	if err := CheckOverrideCategory(category); err != nil {
		return Proposal{}, err
	}
	id := make([]byte, 4)
	if _, err := rand.Read(id); err != nil {
		return Proposal{}, err
	}
	p := Proposal{ID: "op-" + hex.EncodeToString(id), Time: time.Now().UTC(), Tree: currentTree, Reason: reason, Category: category}
	r, err := s.overridable(currentTree, true)
	switch {
	case errors.Is(err, ErrUnchecked):
		p.Unchecked = true
	case err != nil:
		return Proposal{}, err
	default:
		p.ReviewTime, p.Findings, p.Record = r.Time, findingIDs(r.Verdict), recordDigest(*r)
	}
	return p, s.appendProposalEvent(proposalEvent{Proposal: &p, Time: p.Time})
}

// Accept accepts the latest proposed override for the latest check record, as Override would with its
// reason, and records on the override that it came from that proposal. It
// refuses when the working tree or the review changed since the proposal.
// Only a person runs it: the push gate's hook refuses it from an agent.
func (s *Store) Accept(currentTree string) (Proposal, error) {
	proposals, err := loadProposals(s.dir)
	if err != nil {
		return Proposal{}, err
	}
	r, err := s.Last()
	if err != nil {
		return Proposal{}, err
	}
	checked, err := checkedIn(s.dir)
	if err != nil {
		return Proposal{}, err
	}
	// The newest open proposal for the latest check record: the one
	// PendingProposals lists first.
	var latest, newest *Proposal
	for i := len(proposals) - 1; i >= 0 && latest == nil; i-- {
		if !proposals[i].open() {
			continue
		}
		if newest == nil {
			newest = &proposals[i]
		}
		if proposals[i].answers(r, checked != nil) {
			latest = &proposals[i]
		}
	}
	// No open proposal answers the latest review, which an override already
	// accepted for the working tree: an older proposal left open for an
	// earlier review is moot, so say what holds rather than that it is stale.
	acceptedHere := r != nil && r.Accepted != nil && r.Capture.Tree == currentTree
	switch {
	case latest == nil && acceptedHere:
		return Proposal{}, ErrAlreadyAccepted
	case newest == nil:
		return Proposal{}, ErrNoProposal
	case latest != nil && !latest.Unchecked && r.Accepted != nil:
		return Proposal{}, ErrAlreadyAccepted
	case latest == nil:
		return Proposal{}, &StaleProposalError{Proposal: *newest, CurrentTree: currentTree}
	case latest.Tree != currentTree:
		return Proposal{}, &StaleProposalError{Proposal: *latest, CurrentTree: currentTree, TreeChanged: true}
	}
	accepted := latest.accepted()
	if latest.Unchecked {
		err = s.overrideUnchecked(latest.Reason, currentTree, accepted)
	} else {
		err = s.override(latest.Reason, currentTree, &accepted)
	}
	if err != nil {
		return Proposal{}, err
	}
	now := time.Now().UTC()
	latest.AcceptedAt = &now
	var retired []string
	for _, p := range proposals {
		if p.open() && p.Unchecked == latest.Unchecked && p.Record == latest.Record && (!p.Unchecked || p.Tree == latest.Tree) {
			retired = append(retired, p.ID)
		}
	}
	return *latest, s.appendProposalEvent(proposalEvent{Accepted: latest.ID, Retired: retired, Time: now})
}

// PendingProposals returns the proposed overrides not yet accepted that
// answer the clone's latest review, newest first. It takes no lock, so the
// push gate can read it while a check runs.
func PendingProposals(root string) ([]Proposal, error) {
	gitDir, err := gitx.Run(root, "rev-parse", "--absolute-git-dir")
	if err != nil {
		return nil, err
	}
	dir := filepath.Join(gitDir, "slopcop")
	proposals, err := loadProposals(dir)
	if err != nil || len(proposals) == 0 {
		return nil, err
	}
	r, err := (&Store{root: root, dir: dir}).Last()
	if err != nil {
		return nil, err
	}
	checked, err := checkedIn(dir)
	if err != nil {
		return nil, err
	}
	var pending []Proposal
	for i := len(proposals) - 1; i >= 0; i-- {
		p := proposals[i]
		// A proposal of a review an override already accepted is moot.
		if p.open() && p.answers(r, checked != nil) && (p.Unchecked || r.Accepted == nil) {
			pending = append(pending, p)
		}
	}
	return pending, nil
}

// loadProposals reads proposalLog in order, with each acceptance applied.
func loadProposals(dir string) ([]Proposal, error) {
	f, err := os.Open(filepath.Join(dir, proposalLog))
	if errors.Is(err, os.ErrNotExist) {
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	defer f.Close()
	var proposals []Proposal
	scanner := bufio.NewScanner(f)
	scanner.Buffer(make([]byte, 64<<10), 4<<20)
	for scanner.Scan() {
		var e proposalEvent
		if json.Unmarshal(scanner.Bytes(), &e) != nil {
			continue
		}
		switch {
		case e.Proposal != nil:
			proposals = append(proposals, *e.Proposal)
		case e.Accepted != "":
			for i := range proposals {
				if proposals[i].ID == e.Accepted && proposals[i].AcceptedAt == nil {
					at := e.Time
					proposals[i].AcceptedAt = &at
				}
				if slices.Contains(e.Retired, proposals[i].ID) {
					proposals[i].Retired = true
				}
			}
		}
	}
	return proposals, scanner.Err()
}

func (s *Store) appendProposalEvent(e proposalEvent) error {
	f, err := os.OpenFile(filepath.Join(s.dir, proposalLog), os.O_CREATE|os.O_APPEND|os.O_WRONLY, 0600)
	if err != nil {
		return err
	}
	err = json.NewEncoder(f).Encode(e)
	if err == nil {
		err = f.Sync()
	}
	if closeErr := f.Close(); err == nil {
		err = closeErr
	}
	return err
}
