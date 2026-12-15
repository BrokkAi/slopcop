//go:build codexpinspike

// Live check of a pinned Codex model against the real Codex ACP adapter and
// your Codex login. Not part of the suite; run with
//
//	CODEX_PIN_SPIKE_MODEL=gpt-5.6-sol go test -tags codexpinspike -run TestCodexPinLive -v ./internal/review
//
// It opens a session and selects the model and effort, but sends no prompt
// unless CODEX_PIN_SPIKE_PROMPT=1, so by default it costs nothing.
package review

import (
	"context"
	"os"
	"testing"
	"time"
)

func TestCodexPinLive(t *testing.T) {
	pin := os.Getenv("CODEX_PIN_SPIKE_MODEL")
	if pin == "" {
		t.Skip("CODEX_PIN_SPIKE_MODEL is not set")
	}
	f, ok := FamilyOf(pin)
	if !ok || AdapterName(f) != codexAdapter {
		t.Fatalf("%s is not a Codex model", pin)
	}
	root, c, _ := reviewRepo(t)
	t.Setenv("SLOPCOP_FAKE_ACP", "")
	s, err := startCodex(context.Background(), root, reviewTrees{base: c.BaseTree, checked: c.CheckedTree()}, DefaultCommand(f), f, pin, "live", t.TempDir(), 3*time.Minute)
	if s != nil {
		defer func() {
			if err == nil {
				s.stop()
			}
		}()
	}
	if err != nil {
		if s != nil {
			log, _ := os.ReadFile(s.result.Log)
			t.Logf("log:\n%s", log)
		}
		t.Fatal(err)
	}
	t.Logf("model %s, effort %s", s.result.Model, s.result.Effort)
	if s.result.Model != pin {
		t.Fatalf("reviewer runs %s, not the pinned %s", s.result.Model, pin)
	}
	// With CODEX_PIN_SPIKE_PROMPT=1 it also sends one short prompt, to see
	// how a model Codex cannot run fails.
	if os.Getenv("CODEX_PIN_SPIKE_PROMPT") == "1" {
		text, _, perr := s.turn("Reply with the single word OK.")
		t.Logf("reply %q, error %v", text, perr)
	}
}
