package service

import (
	"fmt"
	"strings"
	"time"
)

// ErrorBody is the closed failure contract returned by the service.
type ErrorBody struct {
	Code       string `json:"code"`
	Message    string `json:"message"`
	Remedy     string `json:"remedy"`
	Retryable  bool   `json:"retryable"`
	InstallURL string `json:"installUrl,omitempty"`
	// TopUpURL is where to add credits, for a workspace out of credits.
	TopUpURL string `json:"topUpUrl,omitempty"`
	// CheckID names the check an answer is about, such as check_running, so
	// the caller can wait for it by id. A service from before it omits it.
	CheckID string `json:"checkId,omitempty"`
}

// knownErrors fills in the message and remedy of a closed code the service
// answered without them, so the caller still prints a useful failure.
var knownErrors = map[string]ErrorBody{
	"client_outdated": {
		Message: "This version of slopcop is older than the check service accepts.",
		Remedy:  "Upgrade slopcop to the latest release, then retry: https://github.com/BrokkAi/slopcop#install",
	},
	"check_not_found": {
		Message: "SlopCop has no recent check with this id for this login.",
		Remedy:  "Send the change again to check it.",
	},
	"finding_not_found": {
		Message: "SlopCop has no such finding for this login.",
		Remedy:  "Use a finding id from a check you ran with this login.",
	},
	"repository_disabled": {
		Message: "This repository was disabled in your SlopCop workspace, so the check did not run.",
		Remedy:  RepositoryDisabledRemedy,
	},
	"repository_not_allowed": {
		Message: "Your SlopCop workspace does not take repositories from this source, so the repository was not added and nothing was checked.",
		Remedy: "Use another workspace for this repository (--workspace, or map this checkout to one), " +
			"or ask an owner or manager of the workspace to add its source under Repository sources in the workspace's settings.",
	},
}

// RepositoryDisabledRemedy is what to do about a repository the workspace has
// disabled, whether a person switched it off or it was added past the active
// limit. It names no command, so an agent does not override the workspace's
// choice of what it checks.
const RepositoryDisabledRemedy = "Only a person can turn it back on, on the workspace's Repositories page, " +
	"where they choose which repositories stay active. Do not re-enable or re-add it on their behalf."

// personCodes are the refusals only a person can clear: signing in, paying,
// installing or granting access, or choosing what the workspace checks. An
// agent that retries or rewrites the change gets the same answer.
var personCodes = map[string]bool{
	"auth_required":                      true,
	"auth_expired":                       true,
	"account_required":                   true,
	"repo_not_indexed":                   true,
	"app_not_installed":                  true,
	"app_no_repo_access":                 true,
	"gitlab_not_connected":               true,
	"gitlab_login_required":              true,
	"bitbucket_not_connected":            true,
	"bitbucket_not_added":                true,
	"no_access":                          true,
	"insufficient_credits":               true,
	"repository_disabled":                true,
	"repository_not_enabled":             true,
	"repository_add_unconfirmed":         true,
	"repository_not_allowed":             true,
	"workspace_repository_limit_reached": true,
	"active_repository_limit_reached":    true,
	"owner_required":                     true,
	"browser_required":                   true,
	"manager_required":                   true,
	"github_not_connected":               true,
	"repository_not_reachable":           true,
}

// ServiceUnreachable is the local code for a request that never reached the
// service, such as when the network is down.
const ServiceUnreachable = "service_unreachable"

// Error is a non-2xx response from the check API, or a request that could
// not reach it.
type Error struct {
	StatusCode int
	Body       ErrorBody
	// RetryAfter is the wait the answer's Retry-After header named, such as
	// for rate_limited, and 0 when it named none.
	RetryAfter time.Duration
	// cause is the transport error of a request that got no answer.
	cause error
}

// Unwrap returns the transport error of a request that got no answer.
func (e *Error) Unwrap() error { return e.cause }

// unreachable says a request got no answer and that sending it again may
// work once the connection is back. It does not say whether the service
// acted on the request: the connection may have dropped after it did.
func unreachable(err error) *Error {
	return &Error{cause: err, Body: ErrorBody{
		Code:      ServiceUnreachable,
		Message:   "SlopCop got no answer from the service: " + err.Error(),
		Remedy:    "Check the network connection and any proxy, VPN or firewall, then run the same command again.",
		Retryable: true,
	}}
}

// Error returns the service's message when the response carried the contract.
func (e *Error) Error() string {
	switch {
	case e.Body.Message != "":
		return e.Body.Message
	case e.Body.Code != "":
		return fmt.Sprintf("the check service rejected the request (%s)", e.Body.Code)
	case e.StatusCode > 0:
		return fmt.Sprintf("the check service returned HTTP %d", e.StatusCode)
	default:
		return "the check service rejected the request"
	}
}

// RemedyText is the message, remedy, and install or top-up link an agent
// prints verbatim, exactly the fields the service enumerated for this failure.
func (e *Error) RemedyText() string {
	lines := []string{e.Error()}
	if remedy := strings.TrimSpace(e.Body.Remedy); remedy != "" {
		lines = append(lines, remedy)
	}
	if install := strings.TrimSpace(e.Body.InstallURL); install != "" {
		lines = append(lines, install)
	}
	if topUp := strings.TrimSpace(e.Body.TopUpURL); topUp != "" {
		lines = append(lines, topUp)
	}
	if wait := e.RetryAfterSeconds(); wait > 0 {
		lines = append(lines, fmt.Sprintf("The service asks to wait %s before trying again.", waitText(wait)))
	}
	return strings.Join(lines, "\n")
}

// RetryAfterSeconds is RetryAfter in whole seconds, rounded up, and 0 when
// the service named no wait.
func (e *Error) RetryAfterSeconds() int {
	if e.RetryAfter <= 0 {
		return 0
	}
	return int((e.RetryAfter + time.Second - 1) / time.Second)
}

// waitText is a wait of seconds as a person reads it.
func waitText(seconds int) string {
	switch {
	case seconds == 1:
		return "1 second"
	case seconds < 120:
		return fmt.Sprintf("%d seconds", seconds)
	case seconds < 2*3600:
		return fmt.Sprintf("about %d minutes", (seconds+59)/60)
	default:
		return fmt.Sprintf("about %d hours", (seconds+3599)/3600)
	}
}

// NeedsPerson reports whether only a person can clear this refusal.
func (e *Error) NeedsPerson() bool {
	return personCodes[e.Body.Code]
}
