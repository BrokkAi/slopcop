package review

import (
	"bufio"
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"time"

	acp "github.com/coder/acp-go-sdk"

	"github.com/BrokkAi/slopcop/internal/gitx"
)

// LastRecord reads the latest review of the repository at root without taking
// the state lock, so it works while a check runs; last.json is replaced by a
// rename, never written in place. It returns nil when no review has run.
func LastRecord(root string) (*Record, error) {
	gitDir, err := gitx.Run(root, "rev-parse", "--absolute-git-dir")
	if err != nil {
		return nil, err
	}
	return (&Store{dir: filepath.Join(gitDir, "slopcop")}).Last()
}

// What became of the override of a whole review.
const (
	// OverrideAccepted: the override applies to the working tree as it is now.
	OverrideAccepted = "accepted"
	// OverrideTreeChanged: the working tree is no longer the one accepted.
	OverrideTreeChanged = "tree_changed"
	// OverrideWithdrawn: the tree's push approval is gone, or a finding
	// override the review relied on was undone.
	OverrideWithdrawn = "withdrawn"
	// OverrideUnverified: the override could not be compared with the
	// repository, so it is not claimed to apply.
	OverrideUnverified = "unverified"
)

// OverrideState says whether a review's override applies right now.
type OverrideState struct {
	// Status is one of the Override constants.
	Status string `json:"status"`
	Reason string `json:"reason"`
	// Tree is the working-tree snapshot the override accepted.
	Tree string `json:"tree"`
	// CurrentTree is the working tree now, when it differs from Tree.
	CurrentTree string    `json:"currentTree,omitempty"`
	Time        time.Time `json:"time"`
}

// OverrideState reports on the record's override, or nil when it has none. It
// only reads: the current tree is computed without adding objects to the
// repository, and no approval is recorded or withdrawn. With an error, the
// state is OverrideUnverified.
func (r Record) OverrideState(root string) (*OverrideState, error) {
	accepted := r.Accepted
	if accepted == nil {
		var err error
		if accepted, err = earlierReleaseOverride(root, r); err != nil || accepted == nil {
			return nil, err
		}
	}
	state := &OverrideState{Status: OverrideUnverified, Reason: accepted.Reason, Tree: r.Capture.Tree, Time: accepted.Time}
	// Files the check sent though they look like secrets, as --include
	// asked, stay in the tree it is compared with.
	current, err := gitx.WorkingTreeID(root, gitx.KeepIn(root, r.Capture.Tree))
	if err != nil {
		return state, err
	}
	if current != r.Capture.Tree {
		state.Status, state.CurrentTree = OverrideTreeChanged, current
		return state, nil
	}
	approved, err := Reviewed(root, r.Capture.Tree)
	if err != nil {
		return state, err
	}
	hold, err := OverridesHold(root, r.Verdict)
	if err != nil {
		return state, err
	}
	state.Status = OverrideWithdrawn
	if approved && hold {
		state.Status = OverrideAccepted
	}
	return state, nil
}

// earlierReleaseOverride finds an override of r made by a release that logged
// it without marking the record. Such a release left the record exactly as
// its log entry holds it, so only the log's last entry, unmarked and equal to
// r, is this review's override. A torn last line is an override that failed.
func earlierReleaseOverride(root string, r Record) (*AcceptedOverride, error) {
	if !r.Verdict.Overridable() {
		return nil, nil
	}
	gitDir, err := gitx.Run(root, "rev-parse", "--absolute-git-dir")
	if err != nil {
		return nil, err
	}
	b, err := os.ReadFile(filepath.Join(gitDir, "slopcop", overrideLog))
	if errors.Is(err, os.ErrNotExist) {
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	b = bytes.TrimSpace(b)
	var entry overrideLogEntry
	if json.Unmarshal(b[bytes.LastIndexByte(b, '\n')+1:], &entry) != nil || entry.Record == nil || entry.Record.Accepted != nil {
		return nil, nil
	}
	logged, err := json.Marshal(entry.Record)
	if err != nil {
		return nil, err
	}
	current, err := json.Marshal(r)
	if err != nil {
		return nil, err
	}
	if !bytes.Equal(logged, current) {
		return nil, nil
	}
	return &AcceptedOverride{Reason: strings.TrimSpace(entry.Reason), Time: entry.Time}, nil
}

// Replay rebuilds each reviewer's reply from its ACP log with this release's
// message assembly, then its status and the verdict's, without running a
// reviewer. A reviewer whose log is gone or unreadable keeps its recorded
// reply, and the error says which. Errors recorded at review time stay. The
// minimum number of finished reviewers is not recorded, so a reviewer that
// finished at review time but has no reply in its log fails the verdict
// unless another reviewer has findings.
func Replay(v Verdict) (Verdict, []error) {
	var errs []error
	v.Reviewers = append([]Reviewer(nil), v.Reviewers...)
	for i := range v.Reviewers {
		r := &v.Reviewers[i]
		if r.Log == "" {
			continue
		}
		turns, err := replayLog(r.Log)
		if err != nil {
			errs = append(errs, fmt.Errorf("%s: kept the recorded reply: %w", r.Name, err))
			continue
		}
		// The reply is the last turn's, or, for a reviewer that looked
		// twice, its first reply and what the second pass added.
		text := ""
		if len(turns) > 0 {
			text = turns[len(turns)-1]
		}
		if r.SecondPass != nil && len(turns) > 0 {
			text = turns[0]
			if r.SecondPass.Error == "" && len(turns) > 1 && hasVerdict(text) {
				text = joinPasses(text, passAdds(turns[1]))
			}
		}
		finished := r.Status != StatusFailed
		r.Text = text
		r.Status = parseVerdict(*r)
		if finished && r.Status == StatusFailed {
			v.Incomplete = true
		}
	}
	findings := false
	for _, r := range v.Reviewers {
		findings = findings || r.Status == StatusFindings
	}
	switch {
	case findings:
		v.Status = StatusFindings
	case v.Status != StatusFindings && v.Status != StatusClean:
	case v.Incomplete:
		v.Status = StatusFailed
	default:
		v.Status = StatusClean
	}
	return v, errs
}

// replayLog feeds the session/update notifications of a reviewer's inbound
// ACP stream to a reviewClient and returns the reply it assembles for each
// prompt: one for each turn the adapter ended, then the text of a turn the
// log ends inside, if any. A turn ends at the adapter's response to
// session/prompt, the only response that carries a stop reason.
func replayLog(path string) ([]string, error) {
	f, err := os.Open(path)
	if err != nil {
		return nil, err
	}
	defer f.Close()
	c := &reviewClient{}
	var turns []string
	scanner := bufio.NewScanner(f)
	scanner.Buffer(make([]byte, 0, 64*1024), 64*1024*1024)
	for scanner.Scan() {
		var message struct {
			Method string          `json:"method"`
			Params json.RawMessage `json:"params"`
			Result *struct {
				StopReason string `json:"stopReason"`
			} `json:"result"`
		}
		if json.Unmarshal(scanner.Bytes(), &message) != nil {
			continue
		}
		if message.Method == "" && message.Result != nil && message.Result.StopReason != "" {
			turns = append(turns, c.reply())
			c.newTurn()
			continue
		}
		if message.Method != acp.ClientMethodSessionUpdate {
			continue
		}
		var n acp.SessionNotification
		// An update this SDK cannot decode carries no reply text.
		if json.Unmarshal(message.Params, &n) != nil {
			continue
		}
		if err := c.SessionUpdate(context.Background(), n); err != nil {
			return nil, err
		}
	}
	if err := scanner.Err(); err != nil {
		return nil, err
	}
	if rest := c.reply(); rest != "" || len(turns) == 0 {
		turns = append(turns, rest)
	}
	return turns, nil
}

// LastCheckedTree is the tree the latest check of any mode judged in the
// checkout at root, "" when none ran or the note cannot be read. Like
// LastRecord it takes no lock.
func LastCheckedTree(root string) string {
	gitDir, err := gitx.Run(root, "rev-parse", "--absolute-git-dir")
	if err != nil {
		return ""
	}
	note, err := checkedIn(filepath.Join(gitDir, "slopcop"))
	if err != nil || note == nil {
		return ""
	}
	return note.Tree
}
