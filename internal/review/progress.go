package review

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"regexp"
	"sync"
	"time"
)

// NoProgressTimeout stops a reviewer whose adapter has sent nothing but
// status notices, or nothing at all, for this long. Codex's adapter that
// loses its connection keeps the turn open and reports only "Reconnecting...
// waiting for network" while it retries, so without this a reviewer sat idle
// until its whole timeout ran out, or for hours when the computer slept.
var NoProgressTimeout = 10 * time.Minute

// RetryingTimeout stops a reviewer sooner once its adapter has said that a
// request to the model failed and that it is trying again, as Codex does
// when the model is at capacity. Silence alone may be a model thinking;
// after such a notice it seldom is, and a fallback could be reviewing.
var RetryingTimeout = 2 * time.Minute

// progressTick is how often a reviewer's watchdog reads the clock.
var progressTick = 15 * time.Second

// errNoProgress marks a reviewer stopped for sending no review output. A
// retry would wait the same way, so it gets none.
var errNoProgress = errors.New("the reviewer made no progress")

// wallNow is the time by the wall clock alone. A duration between two such
// times includes time the computer slept, which Go's monotonic clock, and so
// context.WithTimeout, leaves out on macOS.
func wallNow() time.Time { return time.Now().Round(0) }

// statusUpdate matches the start of an ACP session/update that only reports
// the adapter's status, such as a reconnect, or its commands, not review
// output.
var statusUpdate = regexp.MustCompile(`"sessionUpdate"\s*:\s*"(session_info_update|available_commands_update)"`)

var (
	// statusMessage reads a status notice's message from the start of its
	// line, and statusDetails what the adapter adds to it, such as the
	// provider's own error.
	statusMessage = regexp.MustCompile(`"message"\s*:\s*("(?:[^"\\]|\\.)*")`)
	statusDetails = regexp.MustCompile(`"additionalDetails"\s*:\s*("(?:[^"\\]|\\.)*")`)
	// statusRetry marks a notice of a failed request the adapter tries again.
	statusRetry = regexp.MustCompile(`"willRetry"\s*:\s*true`)
)

// quoted is the JSON string pattern captures in line, or "".
func quoted(pattern *regexp.Regexp, line []byte) string {
	var text string
	if match := pattern.FindSubmatch(line); match != nil {
		_ = json.Unmarshal(match[1], &text)
	}
	return text
}

// progressLinePrefix is how much of each adapter line the meter reads: enough
// for the update's kind and a status message, not a multi-megabyte reply.
const progressLinePrefix = 4096

// progressMeter watches the adapter's messages and records when it last sent
// one that is review work: a reply, a thought, a tool call, a response.
//
// It counts inactivity only once the reviewer's prompt has gone out: before
// that, a prepared reviewer may wait for other reviewers' adapters to start,
// and only the reviewer's timeout bounds its start.
type progressMeter struct {
	mu     sync.Mutex
	armed  bool
	last   time.Time
	line   []byte
	status string
	// retrying is when the adapter first said, since its last review work,
	// that a request failed and it is trying again. Zero when it has not.
	retrying time.Time
}

func newProgressMeter(start time.Time) *progressMeter {
	return &progressMeter{last: start}
}

// Write reads the adapter's output as it arrives, one JSON-RPC message per
// line.
func (m *progressMeter) Write(p []byte) (int, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	rest := p
	for len(rest) > 0 {
		i := bytes.IndexByte(rest, '\n')
		chunk := rest
		if i >= 0 {
			chunk = rest[:i]
		}
		if room := progressLinePrefix - len(m.line); room > 0 {
			m.line = append(m.line, chunk[:min(room, len(chunk))]...)
		}
		if i < 0 {
			break
		}
		m.judge()
		m.line = m.line[:0]
		rest = rest[i+1:]
	}
	return len(p), nil
}

// judge records one complete line.
func (m *progressMeter) judge() {
	line := bytes.TrimSpace(m.line)
	if len(line) == 0 {
		return
	}
	if kind := statusUpdate.FindSubmatch(line); kind != nil {
		if string(kind[1]) != "session_info_update" {
			return
		}
		if text := quoted(statusMessage, line); text != "" {
			if details := quoted(statusDetails, line); details != "" && details != text {
				text += ": " + details
			}
			m.status = text
		}
		if m.retrying.IsZero() && statusRetry.Match(line) {
			m.retrying = wallNow()
		}
		return
	}
	m.worked()
}

// worked counts inactivity from now.
func (m *progressMeter) worked() {
	m.last = wallNow()
	m.status = ""
	m.retrying = time.Time{}
}

// arm starts counting inactivity from now, as the reviewer's prompt goes
// out.
func (m *progressMeter) arm() {
	m.mu.Lock()
	defer m.mu.Unlock()
	m.armed = true
	m.worked()
}

// idle says how long the adapter has sent no review work by now, and its
// latest status notice since then, if any.
func (m *progressMeter) idle(now time.Time) (time.Duration, string) {
	m.mu.Lock()
	defer m.mu.Unlock()
	if !m.armed {
		return 0, ""
	}
	return now.Sub(m.last), m.status
}

// retryingFor says how long the adapter has been trying a failed request
// again by now, with no review work since, and its latest status notice.
func (m *progressMeter) retryingFor(now time.Time) (time.Duration, string) {
	m.mu.Lock()
	defer m.mu.Unlock()
	if !m.armed || m.retrying.IsZero() {
		return 0, ""
	}
	return now.Sub(m.retrying), m.status
}

// watchProgress stops the reviewer once it has run past its timeout by the
// wall clock, or sent no review work for the no-progress limit, or for the
// shorter one that holds while its adapter tries a failed request again. It
// returns when the reviewer's context ends.
func (s *runner) watchProgress(m *progressMeter, start time.Time, timeout time.Duration) {
	limit := min(NoProgressTimeout, timeout)
	retryLimit := min(RetryingTimeout, limit)
	ticker := time.NewTicker(progressTick)
	defer ticker.Stop()
	for {
		select {
		case <-s.ctx.Done():
			return
		case <-ticker.C:
		}
		now := wallNow()
		if ran := now.Sub(start); ran >= timeout {
			s.halt(fmt.Errorf("%w: the reviewer ran %s by the wall clock, past its %s timeout (the computer may have slept)", context.DeadlineExceeded, ran.Round(time.Second), timeout))
			return
		}
		if retrying, status := m.retryingFor(now); retrying >= retryLimit {
			s.halt(noProgressError(retrying, status))
			return
		}
		if idle, status := m.idle(now); idle >= limit {
			s.halt(noProgressError(idle, status))
			return
		}
	}
}

// halt stops the reviewer for err: its turn reports err, and a setup step
// still running fails with err as the cause.
func (s *runner) halt(err error) {
	// The reason is recorded before anything is canceled, so a prompt that
	// wakes on the cancellation already reads it, and it is not mistaken
	// for an interrupt.
	s.client.mu.Lock()
	if s.client.violation == nil {
		s.client.violation = err
	}
	s.client.mu.Unlock()
	if s.stopWith != nil {
		s.stopWith(err)
	}
	s.cancel()
}

// noProgressError says the reviewer was stopped for sending no review work,
// with the adapter's last status notice, which often names the cause.
func noProgressError(idle time.Duration, status string) error {
	detail := "it sent nothing"
	if status != "" {
		detail = fmt.Sprintf("it reported only %q", status)
	}
	return fmt.Errorf("%w for %s: %s, so it was stopped instead of waiting out its timeout", errNoProgress, idle.Round(time.Second), detail)
}
