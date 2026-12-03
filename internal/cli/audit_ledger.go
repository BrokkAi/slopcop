package cli

import (
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"sort"
	"strings"
	"time"

	"github.com/BrokkAi/slopcop/internal/gitx"
)

// auditSent is an earlier run's send of a slice: when, and how it ended.
type auditSent struct {
	At     time.Time `json:"at"`
	Status string    `json:"status"`
}

// auditLedger records, per repository, workspace and service, which slices
// audit runs sent and the service answered, so a staged audit knows what an
// earlier run already covered. A slice is the same one only when its name
// and its files are: a new plan that moves a file starts that slice over.
type auditLedger struct {
	path   string
	Slices map[string]auditLedgerEntry `json:"slices"`
	// recorded holds this run's sends, which save lays over the ledger as
	// it is on disk then, so audits run at once keep each other's sends.
	recorded map[string]auditLedgerEntry
}

type auditLedgerEntry struct {
	// Files is a digest of the slice's paths and contents.
	Files string `json:"files"`
	auditSent
}

// auditLedgerRetention is how long a send is remembered. An audit is staged
// over days at most; past this, a slice reads as never sent.
const auditLedgerRetention = 90 * 24 * time.Hour

// loadAuditLedger reads the ledger for the repository in the workspace on
// the service, under one selection of policies: a slice checked by other
// rules is not covered. Without a cache directory or a known workspace it
// records nothing and knows nothing, which reads every slice as never sent.
func loadAuditLedger(serviceURL, workspaceID, repoURL, selection string) *auditLedger {
	ledger := &auditLedger{Slices: map[string]auditLedgerEntry{}, recorded: map[string]auditLedgerEntry{}}
	dir, err := os.UserCacheDir()
	if err != nil || repoURL == "" || workspaceID == "" {
		return ledger
	}
	digest := sha256.Sum256([]byte(reportedService(serviceURL) + "\x00" + strings.ToLower(workspaceID) + "\x00" + repoURL + "\x00" + selection))
	ledger.path = filepath.Join(dir, "slopcop", "audits", hex.EncodeToString(digest[:])+".json")
	ledger.Slices = readAuditLedger(ledger.path)
	return ledger
}

// readAuditLedger is the ledger file's sends; a missing or unreadable file
// has none.
func readAuditLedger(name string) map[string]auditLedgerEntry {
	var stored auditLedger
	if data, err := os.ReadFile(name); err == nil && json.Unmarshal(data, &stored) == nil && stored.Slices != nil {
		return stored.Slices
	}
	return map[string]auditLedgerEntry{}
}

// auditContentsDigest names a slice's files and their contents in the
// ledger, so editing a file starts its slice over.
func auditContentsDigest(files []auditFile) string {
	entries := make([]string, len(files))
	for i, file := range files {
		entries[i] = file.path + "\x00" + file.blob
	}
	sort.Strings(entries)
	digest := sha256.Sum256([]byte(strings.Join(entries, "\x00")))
	return hex.EncodeToString(digest[:])
}

// sent is when an earlier run sent this slice, or nil.
func (l *auditLedger) sent(slice auditSlice, now time.Time) *auditSent {
	entry, ok := l.Slices[slice.Name]
	if !ok || slice.contents == "" || entry.Files != slice.contents || now.Sub(entry.At) > auditLedgerRetention {
		return nil
	}
	sent := entry.auditSent
	return &sent
}

// record notes that this run sent slice and the service answered status.
func (l *auditLedger) record(slice auditSlice, status string, now time.Time) {
	entry := auditLedgerEntry{Files: slice.contents, auditSent: auditSent{At: now.UTC(), Status: status}}
	l.Slices[slice.Name] = entry
	l.recorded[slice.Name] = entry
}

// save writes the ledger. Failing to does not fail the audit, whose checks
// already ran, but the caller says so: a later --rest would send this run's
// slices again.
func (l *auditLedger) save() error {
	if len(l.recorded) == 0 {
		return nil
	}
	if l.path == "" {
		return errors.New("there is no cache directory, or the workspace is not known")
	}
	if err := os.MkdirAll(filepath.Dir(l.path), 0o700); err != nil {
		return err
	}
	// Audits of the same repository run at once each read, merge and write
	// the ledger; the lock keeps one from writing over the other's sends.
	unlock, ok := lockAuditLedger(l.path + ".lock")
	if !ok {
		return errors.New("another audit held the ledger's lock")
	}
	defer unlock()
	slices := readAuditLedger(l.path)
	now := time.Now()
	for name, entry := range slices {
		if now.Sub(entry.At) > auditLedgerRetention {
			delete(slices, name)
		}
	}
	for name, entry := range l.recorded {
		slices[name] = entry
	}
	data, err := json.Marshal(auditLedger{Slices: slices})
	if err != nil {
		return err
	}
	// A temporary file of its own, so two audits saving at once never write
	// one file between them.
	temp, err := os.CreateTemp(filepath.Dir(l.path), "audit-*.tmp")
	if err != nil {
		return err
	}
	_, writeErr := temp.Write(data)
	closeErr := temp.Close()
	if err := errors.Join(writeErr, closeErr); err != nil {
		_ = os.Remove(temp.Name())
		return err
	}
	if err := os.Rename(temp.Name(), l.path); err != nil {
		_ = os.Remove(temp.Name())
		return err
	}
	return nil
}

// recordedNames lists the slices this run recorded.
func (l *auditLedger) recordedNames() []string {
	names := make([]string, 0, len(l.recorded))
	for name := range l.recorded {
		names = append(names, name)
	}
	sort.Strings(names)
	return names
}

// Holding the ledger's lock: how long to wait for it, and how old a lock
// file is before it counts as left behind by an audit that died.
const (
	auditLedgerLockWait  = 10 * time.Second
	auditLedgerLockStale = time.Minute
)

// lockAuditLedger takes the ledger's lock file, and returns what releases
// it. It gives up after auditLedgerLockWait, and then the save is skipped.
func lockAuditLedger(name string) (func(), bool) {
	deadline := time.Now().Add(auditLedgerLockWait)
	for {
		file, err := os.OpenFile(name, os.O_CREATE|os.O_EXCL|os.O_WRONLY, 0o600)
		if err == nil {
			_ = file.Close()
			return func() { _ = os.Remove(name) }, true
		}
		if info, statErr := os.Stat(name); statErr == nil && time.Since(info.ModTime()) > auditLedgerLockStale {
			_ = os.Remove(name)
			continue
		}
		if time.Now().After(deadline) {
			return nil, false
		}
		time.Sleep(50 * time.Millisecond)
	}
}

// auditSelection names the policies an audit runs, for the ledger: the
// flags that select them, and the contents of the repository's policy files
// and config in the checked tree, so editing a rule or a rule exclusion
// starts the audit over.
func auditSelection(opts checkOptions, root, tree string) string {
	parts := []string{"certainty=" + opts.certainty, fmt.Sprintf("discovery=%v", !opts.noDiscovery)}
	// The config's rule exclusions decide which rules reach which files.
	pathspecs := []string{".slopcop/policies", ".slopcop/config.toml"}
	for _, file := range opts.policies {
		// The path the check reads, as policyPath resolves it.
		if relative, err := policyPath(root, file); err == nil {
			pathspecs = append(pathspecs, ":(literal)"+relative)
		}
	}
	if out, err := gitx.Run(root, append([]string{"ls-tree", "-r", tree, "--"}, pathspecs...)...); err == nil {
		parts = append(parts, "files="+out)
	}
	for _, list := range []struct {
		name   string
		values []string
	}{{"id", opts.policyIDs}, {"pack", opts.policyPacks}, {"category", opts.policyCategories}, {"policy", opts.policies}} {
		values := append([]string(nil), list.values...)
		sort.Strings(values)
		parts = append(parts, list.name+"="+strings.Join(values, ","))
	}
	return strings.Join(parts, "\x00")
}
