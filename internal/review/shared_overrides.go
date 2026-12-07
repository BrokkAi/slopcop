package review

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"time"

	"github.com/BrokkAi/slopcop/internal/gitx"
)

// A workspace shares its members' finding overrides unless an owner or
// manager turned that off: `slopcop override <rv-id>` sends the override, and
// every check that reviews first reads the repository's shared ones. This
// file is the clone's side of that: what an override carries once it is
// shared, how the service's list is merged into the clone's own, the sends
// that wait for the service, and the line fingerprints that let an override
// follow its lines when they move. The requests themselves are the CLI's;
// nothing here reaches the network.
//
// The clone's file stays the source for the checkout. An override another
// member made is kept in it, marked as synced, so the matching, the prompt
// and the tree bookkeeping treat it as they do a local one.

const (
	// OriginLocal marks a shared override that was made in this clone.
	OriginLocal = "local"
	// OriginSynced marks one another clone made, which arrived by sync.
	OriginSynced = "synced"
	// ActorPerson and ActorAgent say who ran the override, as its CLI saw it.
	ActorPerson = "person"
	ActorAgent  = "agent"

	// MaxLineFingerprints is how many cited lines an override is anchored by.
	MaxLineFingerprints = 64

	// sharedQueueFile holds the sends that got no answer from the service.
	sharedQueueFile = "review-shared-overrides-queue.json"
	// sharedCacheFile holds the service's last list of shared overrides.
	sharedCacheFile = "review-shared-overrides-cache.json"
	// sharedNoticeFile exists once the clone has shared an override, so the
	// longer notice about sharing is printed once.
	sharedNoticeFile = "review-shared-overrides-noticed"
	// maxQueuedSends bounds the queue; the oldest sends are dropped past it.
	maxQueuedSends = 100
	// maxQueuedAge is how long a send that never lands is kept.
	maxQueuedAge = 30 * 24 * time.Hour
	// sharedLockWait bounds the wait for the queue or the cache, which a
	// check reads before its review and must not wait on.
	sharedLockWait = 500 * time.Millisecond
)

// OverrideAuthor is the account behind a shared override or its undo.
type OverrideAuthor struct {
	Username    string `json:"username,omitempty"`
	DisplayName string `json:"displayName,omitempty"`
}

// Name is the display name, else the username, else "".
func (a *OverrideAuthor) Name() string {
	switch {
	case a == nil:
		return ""
	case a.DisplayName != "":
		return a.DisplayName
	}
	return a.Username
}

// OverrideActor says whether a person or an agent ran the override, and under
// which harness. The CLI that made the override asserts it.
type OverrideActor struct {
	Kind    string `json:"kind,omitempty"`
	Harness string `json:"harness,omitempty"`
}

// String is "person", "agent" or "agent (<harness>)".
func (a OverrideActor) String() string {
	if a.Kind == ActorAgent && a.Harness != "" {
		return ActorAgent + " (" + a.Harness + ")"
	}
	return a.Kind
}

// SharedOverride is what a finding override carries once the workspace has
// it: who made it and how, as the service recorded it.
type SharedOverride struct {
	// Origin is OriginLocal for an override made in this clone and
	// OriginSynced for one that arrived by sync.
	Origin string `json:"origin"`
	// CreatedBy is the account of the latest create or reason change, nil
	// when the service names none.
	CreatedBy  *OverrideAuthor `json:"createdBy,omitempty"`
	Actor      OverrideActor   `json:"actor"`
	CreatedAt  time.Time       `json:"createdAt"`
	CheckID    string          `json:"checkId,omitempty"`
	CLIVersion string          `json:"cliVersion,omitempty"`
	// SharedPlace is where the workspace has it. A synced override applies
	// only to checks of that place.
	SharedPlace
	// Undone is set on an override made in this clone that a member undid
	// for the workspace. It still holds in this clone, and is not shared
	// again unless the user asks.
	Undone   bool            `json:"undone,omitempty"`
	UndoneBy *OverrideAuthor `json:"undoneBy,omitempty"`
	UndoneAt *time.Time      `json:"undoneAt,omitempty"`
}

// SharedPlace is where shared overrides live: one repository in one
// workspace of one service. An empty Workspace is the one the login is bound
// to.
type SharedPlace struct {
	Service   string `json:"service,omitempty"`
	Workspace string `json:"workspace,omitempty"`
	RepoURL   string `json:"repoUrl,omitempty"`
}

// SharedUndone is a shared override a member undid.
type SharedUndone struct {
	Key string          `json:"key"`
	By  *OverrideAuthor `json:"by,omitempty"`
	At  time.Time       `json:"at"`
}

// SharedList is the service's list of a repository's shared overrides.
type SharedList struct {
	// Sharing is false when the workspace turned sharing off.
	Sharing bool `json:"sharing"`
	// Overrides are the active ones, each with its Shared block.
	Overrides []FindingOverride `json:"overrides"`
	Undone    []SharedUndone    `json:"undone"`
}

// lineFingerprint is the first four bytes, in hex, of SHA-256 over a line
// without its leading and trailing white space.
func lineFingerprint(line string) string {
	sum := sha256.Sum256([]byte(strings.TrimSpace(line)))
	return hex.EncodeToString(sum[:4])
}

// fingerprintLines fingerprints the nonblank lines of lines[start-1:end],
// the first MaxLineFingerprints of them. Lines count from 1.
func fingerprintLines(lines []string, start, end int) []string {
	prints := []string{}
	for n := max(start, 1); n <= end && n <= len(lines) && len(prints) < MaxLineFingerprints; n++ {
		if strings.TrimSpace(lines[n-1]) != "" {
			prints = append(prints, lineFingerprint(lines[n-1]))
		}
	}
	return prints
}

// maxFingerprintedFile is the largest file whose lines are read for
// fingerprints: a cited source file is far smaller.
const maxFingerprintedFile = 8 << 20

func splitLines(content []byte) []string {
	return strings.Split(strings.ReplaceAll(string(content), "\r\n", "\n"), "\n")
}

// workingLines are the lines of the working tree's file at a
// repository-relative path, or nil when it cannot be read as one.
func workingLines(root, path string) []string {
	path = strings.TrimPrefix(path, "./")
	if !safeReportPath(path) {
		return nil
	}
	full := filepath.Join(root, filepath.FromSlash(path))
	info, err := os.Lstat(full)
	if err != nil || !info.Mode().IsRegular() || info.Size() > maxFingerprintedFile {
		return nil
	}
	content, err := os.ReadFile(full)
	if err != nil {
		return nil
	}
	return splitLines(content)
}

// LineFingerprints fingerprints the lines a finding cites, read from the
// tree of the review that reported it: the working tree may have changed
// since, and the lines at the cited range now may be other code. It is
// empty, never nil, for a finding without a path and lines, one no review on
// record reported at that place, or one whose file cannot be read from that
// review's tree. An override without fingerprints stays at its lines.
func LineFingerprints(root string, f Finding) []string {
	if f.StartLine == nil || f.EndLine == nil || *f.StartLine < 1 || *f.EndLine < *f.StartLine {
		return []string{}
	}
	reported, tree, found, err := reportedFinding(root, f.ID)
	if err != nil || !found || tree == "" || reported.StartLine == nil || reported.EndLine == nil ||
		*reported.StartLine != *f.StartLine || *reported.EndLine != *f.EndLine {
		return []string{}
	}
	path := strings.TrimPrefix(repositoryPath(root, f.Path), "./")
	if path != strings.TrimPrefix(repositoryPath(root, reported.Path), "./") || !safeReportPath(path) {
		return []string{}
	}
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	blob, err := gitx.Blob(ctx, root, tree+":"+path)
	if err != nil || len(blob) > maxFingerprintedFile {
		return []string{}
	}
	return fingerprintLines(splitLines(blob), *f.StartLine, *f.EndLine)
}

// relocate finds where the fingerprinted lines are in lines now. It returns
// the first and last line of the best run of them: fingerprints found in
// order, at least half of them and at least two, each within a few lines of
// the one before. One line alone never moves an override: the file can have
// it elsewhere, and having it once does not make that the cited one.
// Of equal runs the one nearest the stored start wins, so lines that did not
// move stay put. ok is false when no run has half the fingerprints: the
// lines were rewritten or are gone.
func relocate(prints []string, lines []string, storedStart int) (start, end int, ok bool) {
	if len(prints) == 0 || len(lines) == 0 {
		return 0, 0, false
	}
	// The file's nonblank lines, as the fingerprints skipped the blank ones.
	type printed struct {
		print string
		line  int
	}
	var file []printed
	for i, line := range lines {
		if strings.TrimSpace(line) != "" {
			file = append(file, printed{lineFingerprint(line), i + 1})
		}
	}
	wanted := make(map[string]bool, len(prints))
	for _, p := range prints {
		wanted[p] = true
	}
	// slack is how many lines, of the file or of the fingerprints, one step
	// of a run may skip: lines added or removed inside the cited range.
	const slack = 3
	bestCount, bestStart, bestEnd := 0, 0, 0
	for s := range file {
		if !wanted[file[s].print] {
			continue
		}
		count, first, last, next := 0, 0, 0, 0
		for t, skipped := s, 0; t < len(file) && next < len(prints) && skipped <= slack; t++ {
			at := -1
			for j := next; j < len(prints) && j <= next+slack; j++ {
				if prints[j] == file[t].print {
					at = j
					break
				}
			}
			// A run starts anywhere in the fingerprints, since the first
			// cited lines may be the ones that changed.
			if at < 0 && count == 0 {
				at = slices.Index(prints, file[t].print)
			}
			if at < 0 {
				skipped++
				continue
			}
			skipped = 0
			if count == 0 {
				first = file[t].line
			}
			count, last, next = count+1, file[t].line, at+1
		}
		nearer := func() bool {
			return abs(first-storedStart) < abs(bestStart-storedStart)
		}
		if count > bestCount || count == bestCount && count > 0 && nearer() {
			bestCount, bestStart, bestEnd = count, first, last
		}
	}
	if bestCount < 2 || bestCount*2 < len(prints) {
		return 0, 0, false
	}
	return bestStart, bestEnd, true
}

func abs(n int) int {
	if n < 0 {
		return -n
	}
	return n
}

// locateOverrides returns the overrides with each line range moved to where
// its fingerprinted lines are in tree, for the overrides about paths. The
// file is read from the tree, else from the working tree. An override
// without fingerprints, or whose lines are not found, keeps its stored
// range. Only the copies returned change: the stored findings stay as they
// were reported.
func locateOverrides(root, tree string, overrides []FindingOverride, paths map[string]bool) []FindingOverride {
	located := slices.Clone(overrides)
	files := map[string][]string{}
	for i, o := range located {
		f := o.Finding
		path := strings.TrimPrefix(f.Path, "./")
		if len(o.LineFingerprints) == 0 || f.StartLine == nil || f.EndLine == nil || !paths[path] || !safeReportPath(path) {
			continue
		}
		lines, read := files[path]
		if !read {
			lines = treeLines(root, tree, path)
			files[path] = lines
		}
		start, end, ok := relocate(o.LineFingerprints, lines, *f.StartLine)
		if !ok || start == *f.StartLine && end == *f.EndLine {
			continue
		}
		f.StartLine, f.EndLine = &start, &end
		located[i].Finding = f
	}
	return located
}

// treeLines are the lines of path in tree, else in the working tree, else
// nil.
func treeLines(root, tree, path string) []string {
	if tree != "" {
		ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
		defer cancel()
		if blob, err := gitx.Blob(ctx, root, tree+":"+path); err == nil && len(blob) <= maxFingerprintedFile {
			return splitLines(blob)
		}
	}
	return workingLines(root, path)
}

// overridePaths are the files whose overrides can concern the verdict: those
// its change touches and those its findings cite.
func (v Verdict) overridePaths() map[string]bool {
	paths := ChangedPaths(v.Capture.Numstat)
	for _, f := range v.parsed() {
		if f.Path != "" {
			paths[strings.TrimPrefix(f.Path, "./")] = true
		}
	}
	return paths
}

// located is overrides as they apply to the verdict's tree: see
// locateOverrides.
func (v Verdict) located(root string, overrides []FindingOverride) []FindingOverride {
	return locateOverrides(root, v.Capture.CheckedTree(), overrides, v.overridePaths())
}

// MarkOverrideShared records on the clone's override that the workspace has
// it, as the service answered. An override that arrived by sync keeps its
// origin. prints are the line fingerprints it was shared with, kept when the
// override had none. found is false when the override was undone meanwhile.
func MarkOverrideShared(root, id string, shared SharedOverride, prints []string) (found bool, err error) {
	err = changeOverrides(root, func(overrides []FindingOverride) ([]FindingOverride, bool) {
		i := slices.IndexFunc(overrides, func(o FindingOverride) bool { return o.ID == id })
		if i < 0 {
			return overrides, false
		}
		found = true
		shared.Origin = OriginLocal
		if overrides[i].Shared != nil && overrides[i].Shared.Origin == OriginSynced {
			shared.Origin = OriginSynced
		}
		overrides[i].Shared = &shared
		if len(overrides[i].LineFingerprints) == 0 && len(prints) > 0 {
			overrides[i].LineFingerprints = prints
		}
		return overrides, true
	})
	return found, err
}

// SharedMerge says what merging the service's list changed in the clone.
type SharedMerge struct {
	// Added and Removed are the ids of the synced overrides that arrived
	// and that left: undone by a member, or no longer shared.
	Added, Removed []string
	// Undone are the ids of the overrides made in this clone that a member
	// undid for the workspace. They stay in the clone.
	Undone []string
}

// MergeSharedOverrides merges the service's list into the clone's finding
// overrides. An override the clone made stays the clone's: one a member
// undid for the workspace is marked so and kept. An override that arrived by
// sync follows the list: it is replaced by the list's, and removed when the
// list no longer has it or sharing is off, and then every tree whose review
// relied on it loses its push approval, as with `slopcop override --undo`.
// place is where the list was read. A synced override of another place goes
// the same way, since this check is not of the repository and workspace that
// shared it, and one the clone shared elsewhere is left as it is.
func MergeSharedOverrides(root string, place SharedPlace, list SharedList) (merge SharedMerge, err error) {
	active := map[string]FindingOverride{}
	if list.Sharing {
		for _, o := range list.Overrides {
			if o.Shared != nil && IsFindingID(o.ID) {
				active[o.ID] = o
			}
		}
	}
	undone := map[string]SharedUndone{}
	if list.Sharing {
		for _, u := range list.Undone {
			undone[u.Key] = u
		}
	}
	// A share of this place that still waits is newer than the list: its
	// reason must not be replaced by the one the workspace has for now.
	waiting := map[string]bool{}
	for _, send := range QueuedSharedSends(root) {
		if send.Kind == SendShare && send.Service == place.Service && send.Workspace == place.Workspace && send.RepoURL == place.RepoURL {
			waiting[send.Key] = true
		}
	}
	var unmarkErr error
	err = changeOverrides(root, func(overrides []FindingOverride) ([]FindingOverride, bool) {
		merge = SharedMerge{}
		changed := false
		kept := make([]FindingOverride, 0, len(overrides)+len(active))
		have := map[string]bool{}
		for _, o := range overrides {
			have[o.ID] = true
			incoming, isActive := active[o.ID]
			switch {
			case o.Shared == nil:
				// The clone's own, never shared: the list does not touch it.
			case o.Shared.Origin == OriginSynced && (!isActive || o.Shared.SharedPlace != place):
				// Approvals are withdrawn before the override goes, so a
				// failure leaves it in place for the next sync.
				for _, tree := range o.Trees {
					if unmarkErr = Unmark(root, tree); unmarkErr != nil {
						return overrides, false
					}
				}
				merge.Removed = append(merge.Removed, o.ID)
				changed = true
				// One of another place that this list has too arrives below
				// as new.
				have[o.ID] = false
				continue
			case o.Shared.SharedPlace != place && o.Shared.Service != "":
				// The clone's own, shared elsewhere: this list is not about it.
			case o.Shared.Origin == OriginSynced:
				shared := *incoming.Shared
				shared.Origin, shared.SharedPlace = OriginSynced, place
				incoming.Shared, incoming.Trees = &shared, o.Trees
				incoming.Category = keptCategory(o, incoming.Reason)
				if !waiting[o.ID] && !sameSynced(o, incoming) {
					o, changed = incoming, true
				}
			case isActive:
				// Made here and still the workspace's: the list is its word on
				// the reason and on who last made it, which another member may
				// have replaced. The origin, the place and the approvals stay.
				shared := *incoming.Shared
				shared.Origin, shared.SharedPlace = o.Shared.Origin, o.Shared.SharedPlace
				// Shared again since a member undid it.
				shared.Undone, shared.UndoneBy, shared.UndoneAt = false, nil, nil
				refreshed := o
				refreshed.Reason, refreshed.Shared = incoming.Reason, &shared
				refreshed.Category = keptCategory(o, incoming.Reason)
				if waiting[o.ID] {
					refreshed = o
				}
				if !sameSynced(o, refreshed) {
					o, changed = refreshed, true
				}
			case !list.Sharing && o.Shared.SharedPlace == place && !o.Shared.Undone:
				// The workspace stopped sharing: no other clone applies it
				// now, so it is the clone's own again. One a member undid
				// keeps that record, so --share --all does not bring it back.
				o.Shared, changed = nil, true
			default:
				if u, gone := undone[o.ID]; gone && !o.Shared.Undone {
					shared := *o.Shared
					at := u.At
					shared.Undone, shared.UndoneBy, shared.UndoneAt = true, u.By, &at
					o.Shared, changed = &shared, true
					merge.Undone = append(merge.Undone, o.ID)
				}
			}
			kept = append(kept, o)
		}
		// The list is newest first and the file oldest first.
		for i := len(list.Overrides) - 1; i >= 0 && list.Sharing; i-- {
			o := list.Overrides[i]
			if _, isActive := active[o.ID]; !isActive || have[o.ID] {
				continue
			}
			have[o.ID] = true
			o.Trees = nil
			shared := *o.Shared
			shared.Origin, shared.SharedPlace = OriginSynced, place
			o.Shared = &shared
			kept = append(kept, o)
			merge.Added = append(merge.Added, o.ID)
			changed = true
		}
		return kept, changed
	})
	if err == nil {
		err = unmarkErr
	}
	return merge, err
}

// DropSyncedElsewhere removes the synced overrides of any place but this
// one, as MergeSharedOverrides does, for a check that has no list to merge.
func DropSyncedElsewhere(root string, place SharedPlace) (removed []string, err error) {
	elsewhere := func(o FindingOverride) bool {
		return o.Shared != nil && o.Shared.Origin == OriginSynced && o.Shared.SharedPlace != place
	}
	// Most clones hold none, and then there is nothing to lock.
	if overrides, loadErr := LoadFindingOverrides(root); loadErr == nil && !slices.ContainsFunc(overrides, elsewhere) {
		return nil, nil
	}
	var unmarkErr error
	err = changeOverrides(root, func(overrides []FindingOverride) ([]FindingOverride, bool) {
		removed = nil
		for _, o := range overrides {
			if !elsewhere(o) {
				continue
			}
			for _, tree := range o.Trees {
				if unmarkErr = Unmark(root, tree); unmarkErr != nil {
					return overrides, false
				}
			}
			removed = append(removed, o.ID)
		}
		return slices.DeleteFunc(overrides, elsewhere), len(removed) > 0
	})
	if err == nil {
		err = unmarkErr
	}
	return removed, err
}

// sameSynced reports whether two copies of a synced override say the same.
// keptCategory is the category a synced copy of o keeps. The workspace's
// list carries no category, so o's own stays while the list still has the
// reason it was given with, as sent or as the share cut it to (SharedReason);
// a reason another member replaced drops it.
func keptCategory(o FindingOverride, reason string) string {
	reason = strings.TrimSpace(reason)
	if reason == strings.TrimSpace(o.Reason) || reason == SharedReason(o.Reason) {
		return o.Category
	}
	return ""
}

func sameSynced(a, b FindingOverride) bool {
	left, _ := json.Marshal(a)
	right, _ := json.Marshal(b)
	return string(left) == string(right)
}

// The kinds of a queued send.
const (
	SendShare = "share"
	SendUndo  = "undo"
)

// SharedSend is a share or an undo of one override that got no answer from
// the service, kept to send again before the next review.
type SharedSend struct {
	Kind string `json:"kind"`
	Key  string `json:"key"`
	// Service and Workspace are the service URL and the workspace id the
	// send was for; it is sent again only to them. An empty Workspace is the
	// one the login is bound to.
	Service   string `json:"service"`
	Workspace string `json:"workspace,omitempty"`
	// RepoURL is the repository the send is about, as its body names it.
	RepoURL string `json:"repoUrl,omitempty"`
	// Body is the request body as it was first sent.
	Body     json.RawMessage `json:"body"`
	QueuedAt time.Time       `json:"queuedAt"`
}

type sharedQueue struct {
	Sends []SharedSend `json:"sends"`
}

// readCloneFile reads a JSON file of the clone's shared slopcop directory.
// found is false when it does not exist.
func readCloneFile(dir, name string, into any) (found bool, err error) {
	b, err := os.ReadFile(filepath.Join(dir, name))
	if errors.Is(err, os.ErrNotExist) {
		return false, nil
	}
	if err != nil {
		return false, err
	}
	return true, json.Unmarshal(b, into)
}

// changeQueue applies change to the clone's queued sends under a lock.
func changeQueue(root string, change func([]SharedSend) []SharedSend) error {
	return withCloneLock(root, sharedQueueFile+".lock", sharedLockWait, func(dir string) error {
		var queue sharedQueue
		// A damaged queue starts over: its sends were best-effort.
		_, _ = readCloneFile(dir, sharedQueueFile, &queue)
		sends := change(slices.Clone(queue.Sends))
		cutoff := time.Now().Add(-maxQueuedAge)
		sends = slices.DeleteFunc(sends, func(s SharedSend) bool { return s.QueuedAt.Before(cutoff) })
		if len(sends) > maxQueuedSends {
			sends = sends[len(sends)-maxQueuedSends:]
		}
		if len(sends) == 0 {
			if err := os.Remove(filepath.Join(dir, sharedQueueFile)); err != nil && !errors.Is(err, os.ErrNotExist) {
				return err
			}
			return nil
		}
		return (&Store{dir: dir}).write(sharedQueueFile, sharedQueue{Sends: sends})
	})
}

// Place is where the send goes.
func (s SharedSend) Place() SharedPlace {
	return SharedPlace{Service: s.Service, Workspace: s.Workspace, RepoURL: s.RepoURL}
}

// sameTarget reports whether two sends are about one override of one
// repository in one workspace of one service. The same key in another
// repository is another decision.
func sameTarget(a, b SharedSend) bool {
	return a.Key == b.Key && a.Place() == b.Place()
}

// QueueSharedSend keeps a send for the next sync. It replaces any earlier
// send about the same override in the same workspace, since the later
// command is the one that stands.
func QueueSharedSend(root string, send SharedSend) error {
	if send.QueuedAt.IsZero() {
		send.QueuedAt = time.Now().UTC()
	}
	return changeQueue(root, func(sends []SharedSend) []SharedSend {
		sends = slices.DeleteFunc(sends, func(s SharedSend) bool { return sameTarget(s, send) })
		return append(sends, send)
	})
}

// DropSharedSends removes every queued send about an override at one place,
// once a later command about it was answered there: that answer is the
// latest word on it. A send to another workspace, or about another
// repository, still waits. dropped is how many there were.
func DropSharedSends(root string, place SharedPlace, key string) (dropped int, err error) {
	answered := SharedSend{Key: key, Service: place.Service, Workspace: place.Workspace, RepoURL: place.RepoURL}
	return dropQueued(root, func(s SharedSend) bool { return sameTarget(s, answered) })
}

// DropSharedSharesOf removes every queued share of an override, to any
// place: the caller keeps it in the clone. A queued undo of it stays.
func DropSharedSharesOf(root, key string) (dropped int, err error) {
	return dropQueued(root, func(s SharedSend) bool { return s.Key == key && s.Kind == SendShare })
}

// RewriteSharedShares replaces the body of every queued share of an
// override, to any place, with what rewrite makes of it.
func RewriteSharedShares(root, key string, rewrite func(body []byte) []byte) error {
	waits := func(s SharedSend) bool { return s.Key == key && s.Kind == SendShare }
	if !slices.ContainsFunc(QueuedSharedSends(root), waits) {
		return nil
	}
	return changeQueue(root, func(sends []SharedSend) []SharedSend {
		for i := range sends {
			if waits(sends[i]) {
				// A new time: a send of the older body that is in flight
				// drops only what it read, so this one still goes.
				sends[i].Body, sends[i].QueuedAt = rewrite(sends[i].Body), time.Now().UTC()
			}
		}
		return sends
	})
}

func dropQueued(root string, drop func(SharedSend) bool) (dropped int, err error) {
	// Most clones never queue anything, and then there is nothing to lock.
	if !slices.ContainsFunc(QueuedSharedSends(root), drop) {
		return 0, nil
	}
	err = changeQueue(root, func(sends []SharedSend) []SharedSend {
		before := len(sends)
		sends = slices.DeleteFunc(sends, drop)
		dropped = before - len(sends)
		return sends
	})
	return dropped, err
}

// DropSharedSend removes one queued send, exactly as it was read, so a send
// queued since for the same override stays.
func DropSharedSend(root string, sent SharedSend) error {
	return changeQueue(root, func(sends []SharedSend) []SharedSend {
		return slices.DeleteFunc(sends, func(s SharedSend) bool {
			return sameTarget(s, sent) && s.Kind == sent.Kind && s.QueuedAt.Equal(sent.QueuedAt)
		})
	})
}

// QueuedSharedSends are the clone's queued sends, oldest first.
func QueuedSharedSends(root string) []SharedSend {
	dir, err := overridesDir(root)
	if err != nil {
		return nil
	}
	var queue sharedQueue
	if _, err = readCloneFile(dir, sharedQueueFile, &queue); err != nil {
		return nil
	}
	// One too old is not sent; the next change of the queue removes it.
	cutoff := time.Now().Add(-maxQueuedAge)
	return slices.DeleteFunc(queue.Sends, func(s SharedSend) bool { return s.QueuedAt.Before(cutoff) })
}

// SharedCache is the service's last list for one repository in one
// workspace, kept for a check that cannot reach the service.
type SharedCache struct {
	Service   string     `json:"service"`
	Workspace string     `json:"workspace,omitempty"`
	RepoURL   string     `json:"repoUrl"`
	FetchedAt time.Time  `json:"fetchedAt"`
	List      SharedList `json:"list"`
}

// SaveSharedCache keeps the service's list for LoadSharedCache.
func SaveSharedCache(root string, cache SharedCache) error {
	return withCloneLock(root, sharedCacheFile+".lock", sharedLockWait, func(dir string) error {
		return (&Store{dir: dir}).write(sharedCacheFile, cache)
	})
}

// LoadSharedCache is the list last kept for the service, workspace and
// repository. found is false when none was, or the last one was another's.
func LoadSharedCache(root, service, workspace, repoURL string) (cache SharedCache, found bool) {
	dir, err := overridesDir(root)
	if err != nil {
		return SharedCache{}, false
	}
	if found, err = readCloneFile(dir, sharedCacheFile, &cache); err != nil || !found {
		return SharedCache{}, false
	}
	if cache.Service != service || cache.Workspace != workspace || cache.RepoURL != repoURL {
		return SharedCache{}, false
	}
	return cache, true
}

// ForgetCachedOverride takes an override out of the list kept for place once
// the service answered a later command about it, so a check that falls back
// to the list does not go back on that answer. After an undo it leaves the
// active overrides; after a share it leaves the undone ones.
func ForgetCachedOverride(root string, place SharedPlace, key string, undone bool) error {
	if _, found := LoadSharedCache(root, place.Service, place.Workspace, place.RepoURL); !found {
		return nil
	}
	return withCloneLock(root, sharedCacheFile+".lock", sharedLockWait, func(dir string) error {
		var cache SharedCache
		found, err := readCloneFile(dir, sharedCacheFile, &cache)
		if err != nil || !found || cache.Service != place.Service || cache.Workspace != place.Workspace || cache.RepoURL != place.RepoURL {
			return err
		}
		if undone {
			cache.List.Overrides = slices.DeleteFunc(cache.List.Overrides, func(o FindingOverride) bool { return o.ID == key })
		} else {
			// A share the service took can replace the reason and author of
			// an override the kept list still has as it was. The list is no
			// longer the workspace's word on it, so it is not kept: a check
			// that cannot read a new one leaves the clone as it is.
			if slices.ContainsFunc(cache.List.Overrides, func(o FindingOverride) bool { return o.ID == key }) {
				if err := os.Remove(filepath.Join(dir, sharedCacheFile)); err != nil && !errors.Is(err, os.ErrNotExist) {
					return err
				}
				return nil
			}
			cache.List.Undone = slices.DeleteFunc(cache.List.Undone, func(u SharedUndone) bool { return u.Key == key })
		}
		return (&Store{dir: dir}).write(sharedCacheFile, cache)
	})
}

// FirstSharedOverride reports whether this is the first time the clone
// shares an override, and remembers that it has.
func FirstSharedOverride(root string) bool {
	dir, err := overridesDir(root)
	if err != nil {
		return false
	}
	if err = os.MkdirAll(dir, 0700); err != nil {
		return false
	}
	f, err := os.OpenFile(filepath.Join(dir, sharedNoticeFile), os.O_CREATE|os.O_EXCL|os.O_WRONLY, 0600)
	if err != nil {
		return false
	}
	_ = f.Close()
	return true
}

// SharedFinding is a finding as an override shares it: with a safe relative
// path and a line range, and its prose on one line, without fenced code or a
// long inline code span, cut to the service's bounds. ok is false for a
// finding that cites no such place or has no title left: it is never shared.
func SharedFinding(f Finding) (path string, start, end int, title, message string, ok bool) {
	path = strings.TrimPrefix(f.Path, "./")
	if !safeReportPath(path) || f.StartLine == nil || f.EndLine == nil || *f.StartLine < 1 || *f.EndLine < *f.StartLine {
		return "", 0, 0, "", "", false
	}
	title = reportText(f.Title, maxTitleChars)
	if title == "" {
		return "", 0, 0, "", "", false
	}
	return path, *f.StartLine, *f.EndLine, title, reportText(f.Message, maxMessageChars), true
}

// SharedReason is an override's reason as shared: on one line, through the
// same code filter as a finding's text, within the service's bound.
func SharedReason(reason string) string {
	return reportText(reason, MaxDispositionReason)
}

// ReportingCheckID is the id of the hosted check whose review reported the
// finding, when the checkout's last review did and ran beside one; else "".
func ReportingCheckID(root, key string) string {
	last, err := LastRecord(root)
	if err != nil || last == nil || last.Check == nil {
		return ""
	}
	if !slices.ContainsFunc(last.reported(), func(f Finding) bool { return f.ID == key }) {
		return ""
	}
	return last.Check.ID
}
