package review

import (
	"context"
	"errors"
	"strings"

	acp "github.com/coder/acp-go-sdk"

	"github.com/BrokkAi/slopcop/internal/gitx"
	"github.com/BrokkAi/slopcop/internal/review/chatagent"
)

// FailureKind says, in one word from a fixed list, why a reviewer did not
// finish. The review report sends it to the service so operators can tell
// failures apart. It is never the error text, which may quote the repository
// or the provider's reply.
type FailureKind string

const (
	// FailureTimeout: the reviewer ran past its timeout.
	FailureTimeout FailureKind = "timeout"
	// FailureInactivity: the watchdog stopped a reviewer that sent nothing.
	FailureInactivity FailureKind = "inactivity"
	// FailureCanceled: the check was canceled or interrupted.
	FailureCanceled FailureKind = "canceled"
	// FailureAuth: the adapter is not signed in or its key was rejected.
	FailureAuth FailureKind = "auth"
	// FailureQuota: the provider account is out of credits or over a limit.
	FailureQuota FailureKind = "quota"
	// FailureRateLimit: the provider rate-limited the requests.
	FailureRateLimit FailureKind = "rate_limit"
	// FailureProviderError: the provider or adapter reported an error, could
	// not be reached, or had no capacity.
	FailureProviderError FailureKind = "provider_error"
	// FailureConnectionReply: the adapter ended its turn with its own error
	// as the reply.
	FailureConnectionReply FailureKind = "connection_reply"
	// FailureViolation: SlopCop stopped the reviewer for what it tried to do.
	FailureViolation FailureKind = "violation"
	// FailureIncompleteTurn: the turn ended for another reason than end_turn.
	FailureIncompleteTurn FailureKind = "incomplete_turn"
	// FailureSessionSetup: the adapter did not start or its session could not
	// be prepared.
	FailureSessionSetup FailureKind = "session_setup"
	// FailureNoReply: the turn ended without a reply.
	FailureNoReply FailureKind = "no_reply"
	// FailureInvalidReply: the reply was not a verdict.
	FailureInvalidReply FailureKind = "invalid_reply"
	// FailureUnsupportedChange: the reviewer could not read the change.
	FailureUnsupportedChange FailureKind = "unsupported_change"
	// FailureLimit: the reviewer reached one of SlopCop's limits on its work.
	FailureLimit FailureKind = "limit"
	// FailureOther: none of the above.
	FailureOther FailureKind = "other"
)

var (
	// errIncompleteTurn marks a turn the adapter ended with another stop
	// reason than end_turn.
	errIncompleteTurn = errors.New("incomplete turn")
	// errConnectionReply marks a turn whose reply was the adapter's own
	// connection error.
	errConnectionReply = errors.New("the adapter could not reach its provider and replied with its error instead of a review")
	// errCopilotErrorReply marks a Copilot turn whose reply was its own error.
	errCopilotErrorReply = errors.New("Copilot ended the turn with its own error instead of a review")
)

// setupError is an adapter that did not start or prepare its session. Its
// text is the cause's.
type setupError struct{ err error }

func (e setupError) Error() string { return e.err.Error() }
func (e setupError) Unwrap() error { return e.err }

// failureKind classifies a failed reviewer. err is its last attempt's error,
// nil when only the text is known, as for a verdict saved before the kind
// was; text is the error text before explainFailure added its advice. A
// sentinel is recognized by its type or, failing that, by its text.
func failureKind(err error, text string) FailureKind {
	is := func(target error) bool {
		return errors.Is(err, target) || strings.Contains(text, target.Error())
	}
	var stop toolStop
	var setup setupError
	var request *acp.RequestError
	switch {
	case err == nil && text == "":
		return FailureNoReply
	case errors.As(err, &stop) || is(errForbiddenTool) || is(errSnapshotUnreadable):
		return FailureViolation
	case is(errNoProgress):
		return FailureInactivity
	case is(context.DeadlineExceeded):
		return FailureTimeout
	case is(context.Canceled):
		return FailureCanceled
	case is(errConnectionReply) || is(errCopilotErrorReply):
		return FailureConnectionReply
	case is(errIncompleteTurn):
		return FailureIncompleteTurn
	case is(errDiffTooLarge) || is(gitx.ErrPatchTruncated) || is(errChangeNotExported) || is(errChangeBinary) || is(errOllamaCoverage):
		return FailureUnsupportedChange
	case chatagent.IsLimitError(text):
		return FailureLimit
	case is(errProseBeforeClean) || strings.Contains(text, "the reviewer's reply was not a verdict"):
		return FailureInvalidReply
	case strings.Contains(text, "the reviewer gave no reply") || strings.Contains(text, "the reviewer replied with no text"):
		return FailureNoReply
	}
	if errors.As(err, &request) && request.Code == authRequiredCode || is(errKimiNoKey) || is(errGrokNoKey) {
		return FailureAuth
	}
	switch failureCause(text) {
	case causeAuth:
		return FailureAuth
	case causeQuota:
		return FailureQuota
	case causeRate:
		return FailureRateLimit
	case causeCapacity, causeNetwork:
		return FailureProviderError
	}
	switch {
	case errors.As(err, &setup) || is(errEffort) || is(errOllamaSetup):
		return FailureSessionSetup
	case request != nil:
		return FailureProviderError
	}
	return FailureOther
}
