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
	m.armed = true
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

// A reviewer waiting for other adapters to start is not idle; once its
// prompt goes out, its inactivity counts from then.
func TestProgressMeterCountsFromPrompt(t *testing.T) {
	m := newProgressMeter(wallNow().Add(-time.Hour))
	_, _ = m.Write([]byte(reconnectLine))
	if idle, _ := m.idle(wallNow()); idle != 0 {
		t.Fatalf("before the prompt: idle %s, want 0", idle)
	}
	m.arm()
	if idle, status := m.idle(wallNow()); idle > time.Minute || status != "" {
		t.Fatalf("after the prompt: idle %s, status %q", idle, status)
	}
}

// capacityLine is what Codex's adapter sends when the model is at capacity,
// after which it can keep the turn open and send nothing more.
const capacityLine = `{"jsonrpc":"2.0","method":"session/update","params":{"sessionId":"s","update":{"sessionUpdate":"session_info_update","_meta":{"codex":{"error":{"message":"Reconnecting... 2/5","codexErrorInfo":{"responseStreamDisconnected":{"httpStatusCode":null}},"additionalDetails":"Selected model is at capacity. Please try a different model.","willRetry":true}}}}}}` + "\n"

const threadLine = `{"jsonrpc":"2.0","method":"session/update","params":{"sessionId":"s","update":{"sessionUpdate":"session_info_update","_meta":{"codex":{"threadStatus":{"type":"active","activeFlags":[]}}}}}}` + "\n"

const commandsLine = `{"jsonrpc":"2.0","method":"session/update","params":{"sessionId":"s","update":{"sessionUpdate":"available_commands_update","availableCommands":[]}}}` + "\n"

// Retrying counts from the first notice of a failed request, not from the
// last work before it, until the reviewer works again. Other status updates
// neither start nor end it.
func TestProgressMeterCountsRetryingFromTheFirstNotice(t *testing.T) {
	m := newProgressMeter(wallNow())
	m.arm()
	m.last = wallNow().Add(-time.Hour)
	_, _ = m.Write([]byte(threadLine))
	if retrying, _ := m.retryingFor(wallNow().Add(time.Hour)); retrying != 0 {
		t.Fatalf("a thread status counted as retrying for %s", retrying)
	}
	_, _ = m.Write([]byte(capacityLine))
	if retrying, _ := m.retryingFor(wallNow()); retrying > time.Minute {
		t.Fatalf("retrying for %s at the first notice", retrying)
	}
	m.retrying = m.retrying.Add(-time.Hour)
	_, _ = m.Write([]byte(capacityLine + threadLine + commandsLine))
	retrying, status := m.retryingFor(wallNow())
	if retrying < time.Hour || status != "Reconnecting... 2/5: Selected model is at capacity. Please try a different model." {
		t.Fatalf("after a second notice: retrying %s, status %q", retrying, status)
	}
	_, _ = m.Write([]byte(thoughtLine))
	if retrying, _ := m.retryingFor(wallNow().Add(time.Hour)); retrying != 0 {
		t.Fatalf("still retrying for %s after a thought", retrying)
	}
}

// A reviewer whose adapter says it is retrying is stopped at the shorter
// limit, long before silence alone would stop it, and the error says why.
func TestWatchProgressStopsARetryingReviewerSooner(t *testing.T) {
	oldLimit := RetryingTimeout
	RetryingTimeout = 20 * time.Millisecond
	t.Cleanup(func() { RetryingTimeout = oldLimit })
	s := watchedRunner(t, time.Hour)
	m := newProgressMeter(wallNow())
	m.arm()
	done := make(chan struct{})
	go func() { s.watchProgress(m, wallNow(), time.Hour); close(done) }()
	select {
	case <-done:
		t.Fatal("a silent reviewer was held to the retrying limit")
	case <-time.After(60 * time.Millisecond):
	}
	_, _ = m.Write([]byte(capacityLine))
	select {
	case <-done:
	case <-time.After(5 * time.Second):
		t.Fatal("watchdog did not stop the reviewer")
	}
	err := s.client.violation
	if !errors.Is(err, errNoProgress) || retryable(context.Background(), err) {
		t.Fatalf("violation = %v; want no progress, with no retry", err)
	}
	explained := explainFailure(Reviewer{Family: "sol", Adapter: "codex", Error: err.Error()}, err)
	if !strings.Contains(explained, "has no capacity for the model right now") || !strings.Contains(explained, "Selected model is at capacity") {
		t.Fatalf("explained as %q", explained)
	}
}

// The watchdog leaves a prepared reviewer alone, however long it waits for
// its prompt, until its timeout.
func TestWatchProgressIgnoresWaitBeforePrompt(t *testing.T) {
	oldLimit := NoProgressTimeout
	NoProgressTimeout = 10 * time.Millisecond
	t.Cleanup(func() { NoProgressTimeout = oldLimit })
	s := watchedRunner(t, time.Hour)
	m := newProgressMeter(wallNow().Add(-time.Minute))
	go s.watchProgress(m, wallNow(), time.Hour)
	time.Sleep(60 * time.Millisecond)
	s.client.mu.Lock()
	violation := s.client.violation
	s.client.mu.Unlock()
	if violation != nil {
		t.Fatalf("reviewer waiting for its prompt stopped: %v", violation)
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
	m.armed = true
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

// A static approval is noted per tree, read against when a check started,
// and forgotten when a later static check withdraws it.
func TestStaticApprovalNotes(t *testing.T) {
	root, c, store := reviewRepo(t)
	store.Close()
	before := time.Now().Add(-time.Second)
	if StaticApprovedSince(root, c.Tree, before) {
		t.Fatal("a note before any was written")
	}
	if err := NoteStaticApproval(root, c.Tree); err != nil {
		t.Fatal(err)
	}
	if err := NoteStaticApproval(root, "other-tree"); err != nil {
		t.Fatal(err)
	}
	if !StaticApprovedSince(root, c.Tree, before) {
		t.Fatal("the note was lost when another tree was noted")
	}
	if StaticApprovedSince(root, c.Tree, time.Now().Add(time.Minute)) {
		t.Fatal("an approval before the check started counted as after it")
	}
	if err := ForgetStaticApproval(root, c.Tree); err != nil {
		t.Fatal(err)
	}
	if StaticApprovedSince(root, c.Tree, before) {
		t.Fatal("a withdrawn approval still counts")
	}
	if err := ForgetStaticApproval(root, c.Tree); err != nil {
		t.Fatalf("forgetting twice: %v", err)
	}
}

// An adapter that ends its turn with the provider's capacity error has not
// reviewed. A review that speaks of some other capacity has.
func TestACapacityErrorIsNotAReview(t *testing.T) {
	for reply, want := range map[string]bool{
		"Service unavailable: model at capacity":                              true,
		"Selected model is at capacity. Please try a different model.":        true,
		"The queue drops writes once it is at capacity.":                      false,
		"- [P1] Retry when the model is at capacity - a.go:1\n  It gives up.": false,
	} {
		if got := connectionReply(reply); got != want {
			t.Errorf("connectionReply(%q) = %v, want %v", reply, got, want)
		}
	}
}
