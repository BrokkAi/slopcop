package review

import (
	"encoding/json"
	"io"
	"os"
	"path/filepath"
	"strings"

	acp "github.com/coder/acp-go-sdk"
)

// dsh answers a prompt with its token usage only when the turn ends: a turn
// that fails part way, such as one the provider breaks off or the reviewer's
// timeout stops, ends with an error that carries none, and the model calls it
// had already paid for went uncounted. dsh does save the session, with the
// tokens it has used so far, under DSH_ACP_DATA_DIR after each model call,
// and then sends a usage update. The client reads the saved figure on each
// such update, so a failed turn reports what it spent up to its last
// finished call.

// maxDSHRecordBytes bounds a saved session read for its usage. The record
// holds the session's messages too; a review's stays well under this.
const maxDSHRecordBytes = 64 << 20

// dshDataDir is the DSH_ACP_DATA_DIR an adapter's environment sets, or "".
func dshDataDir(env []string) string {
	for _, v := range env {
		if k, x, _ := strings.Cut(v, "="); k == "DSH_ACP_DATA_DIR" {
			return x
		}
	}
	return ""
}

// dshSessionUsage reads the tokens dsh's saved record of session id says it
// has used, as dsh itself reports a turn's: nil when there is no record yet,
// or none that reads.
func dshSessionUsage(dataDir string, id acp.SessionId) *acp.Usage {
	name := string(id)
	// The id comes from the adapter: keep it to a name in the directory.
	if dataDir == "" || name == "" || name != filepath.Base(name) || name == "." || name == ".." {
		return nil
	}
	f, err := os.Open(filepath.Join(dataDir, "sessions", name+".json"))
	if err != nil {
		return nil
	}
	defer f.Close()
	var record struct {
		Usage *struct {
			Prompt     int `json:"prompt_tokens"`
			Completion int `json:"completion_tokens"`
			Total      int `json:"total_tokens"`
			CacheHit   int `json:"prompt_cache_hit_tokens"`
		} `json:"usage"`
	}
	if json.NewDecoder(io.LimitReader(f, maxDSHRecordBytes)).Decode(&record) != nil || record.Usage == nil {
		return nil
	}
	u := record.Usage
	if u.Prompt < 0 || u.Completion < 0 || u.Total < 0 || u.CacheHit < 0 {
		return nil
	}
	hit := u.CacheHit
	return &acp.Usage{TotalTokens: u.Total, InputTokens: u.Prompt, OutputTokens: u.Completion, CachedReadTokens: &hit}
}

// usageSince is what a session used after it had used before: the turn's
// share of two session totals. nil when nothing was used since.
func usageSince(now, before *acp.Usage) *acp.Usage {
	if now == nil {
		return nil
	}
	if before == nil {
		before = &acp.Usage{}
	}
	sub := func(a, b int) int { return max(a-b, 0) }
	value := func(p *int) int {
		if p == nil {
			return 0
		}
		return *p
	}
	hit := sub(value(now.CachedReadTokens), value(before.CachedReadTokens))
	u := acp.Usage{
		TotalTokens:      sub(now.TotalTokens, before.TotalTokens),
		InputTokens:      sub(now.InputTokens, before.InputTokens),
		OutputTokens:     sub(now.OutputTokens, before.OutputTokens),
		CachedReadTokens: &hit,
	}
	if u.TotalTokens == 0 && u.InputTokens == 0 && u.OutputTokens == 0 {
		return nil
	}
	return &u
}
