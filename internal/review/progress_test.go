package review

import (
	"context"
	"errors"
	"strings"
	"testing"
	"time"
)

const reconnectLine = `{"jsonrpc":"2.0","method":"session/update","params":{"sessionId":"s","update":{"sessionUpdate":"session_info_update","_meta":{"codex":{"error":{"message":"Reconnecting... waiting for network","willRetry":true}}}}}}` + "\n"

const thoughtLine = `{"jsonrpc":"2.0","method":"session/update","params":{"sessionId":"s","update":{"sessionUpdate":"agent_thought_chunk","content":{"type":"text","text":"reading"}}}}` + "\n"

// A status notice such as Codex's reconnect is not review work; a thought,
// split across reads, is.
func TestProgressMeterCountsOnlyReviewWork(t *testing.T) {
	start := wallNow().Add(-time.Hour)
	m := newProgressMeter(start)
	if _, err := m.Write([]byte(reconnectLine + reconnectLine)); err != nil {
		t.Fatal(err)
	}
	idle, status := m.idle(wallNow())
	if idle < time.Hour || status != "Reconnecting... waiting for network" {
		t.Fatalf("after reconnects: idle %s, status %q; want over an hour and the reconnect notice", idle, status)
	}
	half := len(thoughtLine) / 2
	_, _ = m.Write([]byte(thoughtLine[:half]))
	if idle, _ := m.idle(wallNow()); idle < time.Hour {
		t.Fatalf("half a line counted as progress")
	}
	_, _ = m.Write([]byte(thoughtLine[half:]))
	idle, status = m.idle(wallNow())
	if idle > time.Minute || status != "" {
		t.Fatalf("after a thought: idle %s, status %q; want fresh progress and no status", idle, status)
	}
}

// A reviewer that waited for other adapters to start counts its inactivity
// from its prompt.
func TestProgressMeterRestartsAtPrompt(t *testing.T) {
	m := newProgressMeter(wallNow().Add(-time.Hour))
	_, _ = m.Write([]byte(reconnectLine))
	m.restart()
	if idle, status := m.idle(wallNow()); idle > time.Minute || status != "" {
		t.Fatalf("after restart: idle %s, status %q", idle, status)
	}
}

// A line far longer than the meter reads is still judged once, at its end.
func TestProgressMeterLongLine(t *testing.T) {
	m := newProgressMeter(wallNow().Add(-time.Hour))
	long := `{"jsonrpc":"2.0","method":"session/update","params":{"update":{"sessionUpdate":"agent_message_chunk","content":{"text":"` + strings.Repeat("x", 3*progressLinePrefix) + `"}}}}` + "\n"
	_, _ = m.Write([]byte(long))
	if idle, _ := m.idle(wallNow()); idle > time.Minute {
		t.Fatalf("a long reply did not count as progress")
	}
	if len(m.line) != 0 {
		t.Fatalf("meter kept %d bytes after the line ended", len(m.line))
	}
}

func watchedRunner(t *testing.T, timeout time.Duration) *runner {
	t.Helper()
	oldTick := progressTick
	progressTick = 5 * time.Millisecond
	t.Cleanup(func() { progressTick = oldTick })
	s := &runner{client: &reviewClient{}}
	stopped, stop := context.WithCancelCause(context.Background())
	timed, cancelTimed := context.WithTimeout(stopped, timeout)
	s.ctx, s.stopWith = timed, stop
	s.cancel = func() { cancelTimed(); stop(nil) }
	t.Cleanup(s.cancel)
	return s
}

// A reviewer whose adapter only reports reconnects is stopped once the
// no-progress limit passes, with the adapter's notice in the reason, and
// gets no retry.
func TestWatchProgressStopsReviewerWithoutProgress(t *testing.T) {
	oldLimit := NoProgressTimeout
	NoProgressTimeout = 20 * time.Millisecond
	t.Cleanup(func() { NoProgressTimeout = oldLimit })
	s := watchedRunner(t, time.Hour)
	m := newProgressMeter(wallNow())
	_, _ = m.Write([]byte(reconnectLine))
	done := make(chan struct{})
	go func() { s.watchProgress(m, wallNow(), time.Hour); close(done) }()
	select {
	case <-done:
	case <-time.After(5 * time.Second):
		t.Fatal("watchdog did not stop the reviewer")
	}
	err := s.client.violation
	if !errors.Is(err, errNoProgress) || !strings.Contains(err.Error(), "Reconnecting... waiting for network") {
		t.Fatalf("violation = %v; want no progress with the reconnect notice", err)
	}
	if !errors.Is(context.Cause(s.ctx), errNoProgress) {
		t.Fatalf("context cause = %v; want the no-progress error", context.Cause(s.ctx))
	}
	if retryable(context.Background(), err) {
		t.Fatal("a reviewer stopped for no progress would be retried")
	}
	if failureCause(err.Error()) != causeNetwork {
		t.Fatalf("cause of %q is not the network", err)
	}
}

// The reviewer's timeout holds by the wall clock: a reviewer that started
// longer ago than its timeout, as one the computer slept through, is stopped
// though the monotonic clock has barely moved.
func TestWatchProgressEnforcesTimeoutByWallClock(t *testing.T) {
	s := watchedRunner(t, time.Hour)
	start := wallNow().Add(-2 * time.Hour)
	m := newProgressMeter(wallNow())
	done := make(chan struct{})
	go func() { s.watchProgress(m, start, time.Hour); close(done) }()
	select {
	case <-done:
	case <-time.After(5 * time.Second):
		t.Fatal("watchdog did not stop the reviewer")
	}
	if err := s.client.violation; !errors.Is(err, context.DeadlineExceeded) || !strings.Contains(err.Error(), "wall clock") {
		t.Fatalf("violation = %v; want a wall-clock timeout", err)
	}
}

// A reviewer that keeps working is left alone, and the watchdog ends with it.
func TestWatchProgressLeavesWorkingReviewer(t *testing.T) {
	s := watchedRunner(t, time.Hour)
	m := newProgressMeter(wallNow())
	done := make(chan struct{})
	go func() { s.watchProgress(m, wallNow(), time.Hour); close(done) }()
	time.Sleep(30 * time.Millisecond)
	s.cancel()
	select {
	case <-done:
	case <-time.After(5 * time.Second):
		t.Fatal("watchdog outlived the reviewer")
	}
	if s.client.violation != nil {
		t.Fatalf("working reviewer stopped: %v", s.client.violation)
	}
}
