package review

import (
	"context"
	"errors"
	"fmt"
	"testing"

	acp "github.com/coder/acp-go-sdk"
)

func TestFailureKind(t *testing.T) {
	for _, c := range []struct {
		err  error
		text string
		want FailureKind
	}{
		{nil, "", FailureNoReply},
		{nil, "the reviewer replied with no text", FailureNoReply},
		{toolStop{what: "shell"}, "SlopCop stopped the reviewer: shell", FailureViolation},
		{fmt.Errorf("%w for 5m: it sent nothing", errNoProgress), "", FailureInactivity},
		{context.DeadlineExceeded, "context deadline exceeded", FailureTimeout},
		{context.Canceled, "context canceled", FailureCanceled},
		{fmt.Errorf("%w: ECONNRESET", errConnectionReply), "", FailureConnectionReply},
		{fmt.Errorf("%w: boom", errCopilotErrorReply), "", FailureConnectionReply},
		{fmt.Errorf("%w: max_tokens", errIncompleteTurn), "", FailureIncompleteTurn},
		{nil, "incomplete turn: refusal", FailureIncompleteTurn},
		{errDiffTooLarge, "", FailureUnsupportedChange},
		{nil, "the reviewer reached its limit of 8 MiB of file reads", FailureLimit},
		{errProseBeforeClean, "", FailureInvalidReply},
		{verdictFormatError("prose"), verdictFormatError("prose").Error(), FailureInvalidReply},
		{&acp.RequestError{Code: authRequiredCode, Message: "Authentication required"}, "Authentication required", FailureAuth},
		{errKimiNoKey, "", FailureAuth},
		{nil, "insufficient_quota", FailureQuota},
		{nil, "status 429 Too Many Requests", FailureRateLimit},
		{nil, "model is at capacity", FailureProviderError},
		{nil, "ECONNREFUSED", FailureProviderError},
		{&acp.RequestError{Code: -32603, Message: "Internal error"}, "Internal error", FailureProviderError},
		{setupError{errors.New("adapter exited")}, "adapter exited", FailureSessionSetup},
		{errOllamaSetup, "", FailureSessionSetup},
		{errors.New("boom"), "boom", FailureOther},
	} {
		text := c.text
		if text == "" && c.err != nil {
			text = c.err.Error()
		}
		if got := failureKind(c.err, text); got != c.want {
			t.Errorf("failureKind(%v, %q) = %q, want %q", c.err, text, got, c.want)
		}
	}
}
