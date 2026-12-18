package review

import (
	"os"
	"path/filepath"
	"testing"

	acp "github.com/coder/acp-go-sdk"
)

func TestDSHSessionUsage(t *testing.T) {
	dir := t.TempDir()
	sessions := filepath.Join(dir, "sessions")
	if err := os.MkdirAll(sessions, 0o700); err != nil {
		t.Fatal(err)
	}
	write := func(name, body string) {
		t.Helper()
		if err := os.WriteFile(filepath.Join(sessions, name+".json"), []byte(body), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	write("s1", `{"id":"s1","messages":[],"usage":{"prompt_tokens":1000,"completion_tokens":50,"total_tokens":1050,"prompt_cache_hit_tokens":800,"prompt_cache_miss_tokens":200}}`)
	write("nousage", `{"id":"nousage"}`)
	write("broken", `{"usage":`)
	write("negative", `{"usage":{"prompt_tokens":-1}}`)

	u := dshSessionUsage(dir, "s1")
	if u == nil || u.InputTokens != 1000 || u.OutputTokens != 50 || u.TotalTokens != 1050 || u.CachedReadTokens == nil || *u.CachedReadTokens != 800 {
		t.Fatalf("%+v", u)
	}
	for _, id := range []acp.SessionId{"", "missing", "nousage", "broken", "negative", "../sessions/s1", ".", ".."} {
		if u := dshSessionUsage(dir, id); u != nil {
			t.Errorf("%q: %+v", id, u)
		}
	}
	if u := dshSessionUsage("", "s1"); u != nil {
		t.Errorf("no data dir: %+v", u)
	}
}

func TestUsageSince(t *testing.T) {
	hit := func(n int) *int { return &n }
	before := &acp.Usage{InputTokens: 1000, OutputTokens: 50, TotalTokens: 1050, CachedReadTokens: hit(800)}
	now := &acp.Usage{InputTokens: 2500, OutputTokens: 80, TotalTokens: 2580, CachedReadTokens: hit(2000)}
	u := usageSince(now, before)
	if u == nil || u.InputTokens != 1500 || u.OutputTokens != 30 || u.TotalTokens != 1530 || *u.CachedReadTokens != 1200 {
		t.Fatalf("%+v", u)
	}
	if u := usageSince(now, nil); u == nil || u.TotalTokens != 2580 {
		t.Fatalf("from nothing: %+v", u)
	}
	if u := usageSince(before, before); u != nil {
		t.Fatalf("nothing new: %+v", u)
	}
	if u := usageSince(nil, before); u != nil {
		t.Fatalf("no record: %+v", u)
	}
}
