package cli

import (
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"time"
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
	// Files is a digest of the slice's paths.
	Files string `json:"files"`
	auditSent
}

// auditLedgerRetention is how long a send is remembered. An audit is staged
// over days at most; past this, a slice reads as never sent.
const auditLedgerRetention = 90 * 24 * time.Hour

// loadAuditLedger reads the ledger for the repository in the workspace on
// the service. Without a cache directory it records nothing and knows
// nothing, which reads every slice as never sent.
func loadAuditLedger(serviceURL, workspaceID, repoURL string) *auditLedger {
	ledger := &auditLedger{Slices: map[string]auditLedgerEntry{}, recorded: map[string]auditLedgerEntry{}}
	dir, err := os.UserCacheDir()
	if err != nil || repoURL == "" {
		return ledger
	}
	digest := sha256.Sum256([]byte(reportedService(serviceURL) + "\x00" + strings.ToLower(workspaceID) + "\x00" + repoURL))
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

// auditFilesDigest names a slice's files in the ledger.
func auditFilesDigest(paths []string) string {
	digest := sha256.Sum256([]byte(strings.Join(paths, "\x00")))
	return hex.EncodeToString(digest[:])
}

// sent is when an earlier run sent this slice, or nil.
func (l *auditLedger) sent(slice auditSlice, now time.Time) *auditSent {
	entry, ok := l.Slices[slice.Name]
	if !ok || entry.Files != auditFilesDigest(slice.paths) || now.Sub(entry.At) > auditLedgerRetention {
		return nil
	}
	sent := entry.auditSent
	return &sent
}

// record notes that this run sent slice and the service answered status.
func (l *auditLedger) record(slice auditSlice, status string, now time.Time) {
	entry := auditLedgerEntry{Files: auditFilesDigest(slice.paths), auditSent: auditSent{At: now.UTC(), Status: status}}
	l.Slices[slice.Name] = entry
	l.recorded[slice.Name] = entry
}

// save writes the ledger. Failing to is not worth failing the audit for: the
// next run only misreads what this one sent.
func (l *auditLedger) save() {
	if l.path == "" || len(l.recorded) == 0 {
		return
	}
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
		return
	}
	if err := os.MkdirAll(filepath.Dir(l.path), 0o700); err != nil {
		return
	}
	// A temporary file of its own, so two audits saving at once never write
	// one file between them.
	temp, err := os.CreateTemp(filepath.Dir(l.path), "audit-*.tmp")
	if err != nil {
		return
	}
	_, writeErr := temp.Write(data)
	closeErr := temp.Close()
	if writeErr != nil || closeErr != nil || os.Rename(temp.Name(), l.path) != nil {
		_ = os.Remove(temp.Name())
	}
}
