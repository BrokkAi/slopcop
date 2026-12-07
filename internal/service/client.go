package service

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/url"
	"strconv"
	"strings"
	"time"
)

const (
	checkPath    = "/v1/check"
	ignorePath   = "/v1/ignore"
	unignorePath = "/v1/unignore"
	ignoresPath  = "/v1/ignores"
	// workspaceHeader names, for one request, the workspace of the login's
	// account it runs in instead of the one the login is bound to.
	workspaceHeader = "SlopCop-Workspace"
	// latestVersionHeader names the newest slopcop release the service
	// knows of.
	latestVersionHeader = "SlopCop-Latest-Version"
	maxResponseBytes    = 32 * 1024 * 1024
	defaultTimeout      = 10 * time.Minute
	// checkRunning is the retryable answer to a check that is still running.
	checkRunning = "check_running"
	// checkNotFound answers a read by id that the service cannot match to a
	// check of this login.
	checkNotFound = "check_not_found"
	// rateLimited is the refusal of a request over the service's rate limit.
	rateLimited = "rate_limited"
	// defaultRetryAfter is the wait when check_running names none, and
	// maxRetryAfter bounds a wait the service names.
	defaultRetryAfter = 5 * time.Second
	maxRetryAfter     = time.Minute
	// maxDroppedAsks is how many times in a row Check asks again after an
	// ask got no answer from the service: a dropped connection, or a
	// gateway's own 502, 503 or 504. A service that restarts (a deploy
	// replacing the server holding the wait) is back well within it; one
	// that stays away fails the check as before, after about 15 seconds.
	maxDroppedAsks = 3
)

// Client posts checks to one service URL.
type Client struct {
	BaseURL   string
	Token     string
	UserAgent string
	// Workspace, when set, is the id of the workspace every request runs in
	// and bills instead of the one the login is bound to (--workspace). The
	// login stays bound where it was.
	Workspace string
	// WorkspaceRefusal, when set, is what a workspace_not_found answer says
	// instead of the service's own text. The caller that chose Workspace
	// from something other than the command line sets it, so the refusal
	// names where the choice came from and how to change it.
	WorkspaceRefusal *ErrorBody
	HTTP             *http.Client
	// LatestVersion, when set, is called with the newest release the service
	// reports on any response.
	LatestVersion func(string)
	// Pacer, when set, spaces the requests Check sends to stay under the
	// login's rate limit, and Check waits out a rate_limited answer instead
	// of returning it: the request is sent again after the wait the service
	// named, until ctx ends. Callers that send many checks at once, such as
	// an audit, share one Pacer across them.
	Pacer Pacer
	// wait sleeps between device-flow polls; nil uses a real timer.
	wait func(context.Context, time.Duration) error
}

// Pacer spaces the requests of several checks.
type Pacer interface {
	// Wait blocks until one more request may be sent, and returns ctx's
	// error, or context.DeadlineExceeded as soon as it knows the wait would
	// outlast ctx's deadline.
	Wait(ctx context.Context) error
	// Limited says the service rate-limited a request and asked to wait.
	Limited(wait time.Duration)
}

// New validates the service URL and builds a client. The token may be empty;
// the service then answers the contract's auth_required, which is the one
// error surface the caller prints.
func New(baseURL, token, userAgent string, timeout time.Duration) (*Client, error) {
	trimmed := strings.TrimRight(strings.TrimSpace(baseURL), "/")
	if trimmed == "" {
		return nil, fmt.Errorf("no check service URL configured")
	}
	parsed, err := url.Parse(trimmed)
	if err != nil {
		return nil, fmt.Errorf("invalid service URL %q: %w", baseURL, err)
	}
	if parsed.Host == "" {
		return nil, fmt.Errorf("service URL %q must name a host", baseURL)
	}
	if parsed.Scheme != "https" && !(parsed.Scheme == "http" && isLoopback(parsed.Hostname())) {
		return nil, fmt.Errorf("service URL %q must be an absolute https URL (http is allowed only for localhost)", baseURL)
	}
	if timeout <= 0 {
		timeout = defaultTimeout
	}
	return &Client{
		BaseURL:   trimmed,
		Token:     strings.TrimSpace(token),
		UserAgent: userAgent,
		HTTP:      &http.Client{Timeout: timeout, CheckRedirect: sameOrigin},
	}, nil
}

// errRedirectedAway is why a request stopped at a redirect.
var errRedirectedAway = errors.New("the service redirected the request to another origin")

// sameOrigin refuses a redirect that leaves the origin the request was sent
// to: another host or port, or https to http. A redirect replays the request
// to the new address, and the request carries the change being checked and,
// to a subdomain, the credential, so only the service the user named gets
// either. To use a service that has moved, name its new address.
func sameOrigin(request *http.Request, via []*http.Request) error {
	if len(via) >= 10 {
		return errors.New("stopped after 10 redirects")
	}
	first := via[0].URL
	if request.URL.Scheme != first.Scheme || !strings.EqualFold(request.URL.Host, first.Host) {
		return fmt.Errorf("%w (%s://%s); pass --service with that address if it is the one you mean",
			errRedirectedAway, request.URL.Scheme, request.URL.Host)
	}
	return nil
}

// noAnswer reports whether a request failed in the network, such as a name
// that does not resolve, a refused or dropped connection, or a timeout, rather
// than on a redirect the client refused.
func noAnswer(err error) bool {
	var netError net.Error
	if errors.As(err, &netError) && netError.Timeout() {
		return true
	}
	var opError *net.OpError
	var dnsError *net.DNSError
	return errors.As(err, &opError) || errors.As(err, &dnsError) ||
		errors.Is(err, io.EOF) || errors.Is(err, io.ErrUnexpectedEOF)
}

// Timeout is the longest a check waits for its result.
func (c *Client) Timeout() time.Duration {
	if c.HTTP != nil && c.HTTP.Timeout > 0 {
		return c.HTTP.Timeout
	}
	return defaultTimeout
}

func isLoopback(host string) bool {
	if host == "localhost" {
		return true
	}
	ip := net.ParseIP(host)
	return ip != nil && ip.IsLoopback()
}

// Check posts one change and returns the report, asking again while the
// service answers check_running until ctx ends. It asks again by the checkId
// the service answered, without sending the change; a service from before
// checkId, or one that no longer knows the id, gets the same request again,
// which attaches to the running check, so asking again never starts a second
// one. An ask that gets no answer from the service, such as a connection a
// deploy drops mid-wait, is asked again too, up to maxDroppedAsks times in a
// row (droppedAsk). When ctx's
// deadline passes first, Check returns a *Pending; when ctx is canceled, as by
// an interrupt, it returns ctx's error. Other service failures come back as
// *Error so callers can print the closed code, message, and remedy.
func (c *Client) Check(ctx context.Context, request Request) (Response, error) {
	pending := &Pending{
		RetryAfter: int(defaultRetryAfter / time.Second),
		Message:    pendingMessage,
		Remedy:     pendingRemedy,
	}
	// checkID is the running check to ask for by id; empty sends the change.
	// byID turns off once the service doesn't know an id it gave, so a
	// service that loses ids is asked the old way for the rest of the wait.
	checkID, byID := "", true
	// accepted says the service answered check_running, so it has the
	// check: a refusal after that, such as rate_limited on asking again,
	// leaves the check running, not unrun.
	accepted := false
	// dropped counts asks in a row that got no answer from the service.
	dropped := 0
	// limited is the last rate_limited answer to a check not yet accepted.
	var limited *Error
	// maybeSent says a send of the change got no answer, so the service may
	// have started the check: a later refusal does not show it never ran.
	maybeSent := false
	// unstarted is the outcome of a wait that ran out before the service
	// accepted the check.
	unstarted := func() *Pending {
		if maybeSent {
			return pending
		}
		return notStarted(limited)
	}
	for {
		var (
			response   Response
			retryAfter time.Duration
			err        error
		)
		if c.Pacer != nil {
			if err := c.Pacer.Wait(ctx); err != nil {
				switch {
				case !errors.Is(err, context.DeadlineExceeded):
					return Response{}, err
				case accepted:
					return Response{}, pending
				default:
					return Response{}, unstarted()
				}
			}
		}
		if checkID != "" {
			response, retryAfter, err = c.pollOnce(ctx, checkID, request.FailOn, request.Certainty, request.Workflow)
		} else {
			response, retryAfter, err = c.checkOnce(ctx, request)
		}
		var serviceError *Error
		if checkID != "" && errors.As(err, &serviceError) && serviceError.Body.Code == checkNotFound {
			checkID, byID = "", false
			continue
		}
		switch {
		case err == nil:
			return response, nil
		case errors.Is(ctx.Err(), context.DeadlineExceeded):
			// The wait ran out mid-request; the service keeps the check.
			return Response{}, pending
		case ctx.Err() != nil:
			// Interrupted mid-request; the service keeps the check.
			return Response{}, ctx.Err()
		case droppedAsk(err) && dropped < maxDroppedAsks:
			// The service never answered, so it neither refused the check
			// nor lost it: ask again, by id once it gave one, as for
			// check_running. A change sent again attaches to its check.
			dropped++
			if checkID == "" {
				maybeSent = true
			}
			wait := defaultRetryAfter
			if errors.As(err, &serviceError) && serviceError.RetryAfter > 0 {
				wait = min(serviceError.RetryAfter, maxRetryAfter)
			}
			if deadline, ok := ctx.Deadline(); ok && time.Until(deadline) <= wait {
				if accepted {
					return Response{}, pending
				}
				return Response{}, err
			}
			if sleepErr := c.sleep(ctx, wait); sleepErr != nil {
				switch {
				case !errors.Is(sleepErr, context.DeadlineExceeded):
					return Response{}, sleepErr
				case accepted:
					return Response{}, pending
				default:
					return Response{}, err
				}
			}
			continue
		case c.Pacer != nil && errors.As(err, &serviceError) && serviceError.Body.Code == rateLimited:
			// Wait out the limit and ask again; the pacer holds every
			// check sharing it until the wait is over.
			wait := serviceError.RetryAfter
			if wait <= 0 {
				wait = defaultRetryAfter
			}
			// The service answered, so the asks it did not answer before
			// were not in a row.
			dropped = 0
			c.Pacer.Limited(wait)
			if !accepted {
				limited = serviceError
			} else if seconds := serviceError.RetryAfterSeconds(); seconds > 0 {
				pending.RetryAfter = seconds
			}
			if deadline, ok := ctx.Deadline(); ok && time.Until(deadline) <= wait {
				if accepted {
					return Response{}, pending
				}
				return Response{}, unstarted()
			}
			continue
		case accepted && errors.As(err, &serviceError) && serviceError.Body.Code == rateLimited:
			// The service may finish the check, with findings, while
			// it limits the asking, so the check is pending, not unrun.
			if wait := serviceError.RetryAfterSeconds(); wait > 0 {
				pending.RetryAfter = wait
			}
			return Response{}, pending
		case !errors.As(err, &serviceError) || serviceError.Body.Code != checkRunning:
			return Response{}, err
		}
		accepted = true
		limited = nil
		dropped = 0
		if byID {
			checkID = serviceError.Body.CheckID
		}
		pending.RetryAfter = int((retryAfter + time.Second - 1) / time.Second)
		if serviceError.Body.Message != "" {
			pending.Message = serviceError.Body.Message
			pending.Remedy = serviceError.Body.Remedy
		}
		// Asking again after the deadline would only be cut short.
		if deadline, ok := ctx.Deadline(); ok && time.Until(deadline) <= retryAfter {
			return Response{}, pending
		}
		if err := c.sleep(ctx, retryAfter); err != nil {
			if errors.Is(err, context.DeadlineExceeded) {
				return Response{}, pending
			}
			return Response{}, err
		}
	}
}

// notStarted is the outcome of a check the service rate-limited until the
// wait ran out, so it never started: pending, since sending it again later
// checks it, not a failure of the change.
func notStarted(limited *Error) *Pending {
	pending := &Pending{
		RetryAfter: int(defaultRetryAfter / time.Second),
		Message:    "The service is rate-limiting this login's checks, and this check did not start before the wait ran out.",
		Remedy:     "Run it again once the limit clears.",
		NotStarted: true,
	}
	if limited != nil {
		if seconds := limited.RetryAfterSeconds(); seconds > 0 {
			pending.RetryAfter = seconds
		}
	}
	return pending
}

// droppedAsk reports whether an ask got no answer from the service itself: the
// connection failed or dropped (service_unreachable), or a gateway in front of
// it answered 502, 503 or 504 without the service's error contract, as while
// a deploy replaces the server behind it.
func droppedAsk(err error) bool {
	var serviceError *Error
	if !errors.As(err, &serviceError) {
		return false
	}
	if serviceError.Body.Code == ServiceUnreachable {
		return true
	}
	if serviceError.Body.Code != "" {
		return false
	}
	switch serviceError.StatusCode {
	case http.StatusBadGateway, http.StatusServiceUnavailable, http.StatusGatewayTimeout:
		return true
	}
	return false
}

// checkOnce posts the change once. It returns the service's Retry-After wait
// alongside a failure.
func (c *Client) checkOnce(ctx context.Context, request Request) (Response, time.Duration, error) {
	body, err := json.Marshal(request)
	if err != nil {
		return Response{}, 0, fmt.Errorf("encode request: %w", err)
	}
	status, header, payload, err := c.send(ctx, http.MethodPost, checkPath, body)
	if err != nil {
		return Response{}, 0, err
	}
	response, wait, err := checkAnswer(status, header, payload)
	var failure *Error
	if status == http.StatusRequestEntityTooLarge && errors.As(err, &failure) && failure.Body.Code == "" {
		failure.Body = uploadTooLarge(len(body))
	}
	return response, wait, err
}

// uploadTooLarge is the failure for a check whose upload something in front
// of the service, such as a proxy, refused with HTTP 413 before the service
// could answer with its own payload_too_large.
func uploadTooLarge(bytes int) ErrorBody {
	return ErrorBody{
		Code:    "payload_too_large",
		Message: fmt.Sprintf("The change is too large to upload: the check request was %d bytes, and the check service refused it (HTTP 413).", bytes),
		Remedy: "Keep generated or data paths out of checks with a [check] exclude in .slopcop/config.toml, which also keeps them out of the upload, " +
			"or check a smaller change, such as the pushed commit by headCommit through the MCP check tool.",
	}
}

// pollOnce asks for a running check by its id once, without the change. The
// service rebuilds the answer for failOn and certainty, as it would for the
// change. A workflow's pull request and head go along too, since the service
// says whether the App also checked that head only to a read that names it.
func (c *Client) pollOnce(ctx context.Context, checkID, failOn, certainty string, workflow *Workflow) (Response, time.Duration, error) {
	path := checkPath + "/" + url.PathEscape(checkID)
	query := url.Values{}
	if failOn != "" {
		query.Set("failOn", failOn)
	}
	if certainty != "" {
		query.Set("certainty", certainty)
	}
	if workflow != nil {
		query.Set("workflowPullRequest", strconv.Itoa(workflow.PullRequest))
		query.Set("workflowHeadCommit", workflow.HeadCommit)
	}
	if len(query) > 0 {
		path += "?" + query.Encode()
	}
	status, header, payload, err := c.getJSON(ctx, path)
	if err != nil {
		return Response{}, 0, err
	}
	return checkAnswer(status, header, payload)
}

// checkAnswer decodes one answer to a check, posted or asked for by id.
func checkAnswer(status int, header http.Header, payload []byte) (Response, time.Duration, error) {
	if status < 200 || status >= 300 {
		return Response{}, retryAfter(header), decodeError(status, header, payload)
	}

	var decoded Response
	if err := json.Unmarshal(payload, &decoded); err != nil {
		return Response{}, 0, fmt.Errorf("decode check response: %w", err)
	}
	if decoded.Status == "" {
		return Response{}, 0, fmt.Errorf("check service returned no status")
	}
	if decoded.Findings == nil {
		decoded.Findings = []Finding{}
	}
	if decoded.Incomplete == nil {
		decoded.Incomplete = []IncompletePolicy{}
	}
	if decoded.Summary.IncompletePolicyIDs == nil {
		decoded.Summary.IncompletePolicyIDs = []string{}
	}
	// A service from before new findings were marked gates on every finding,
	// so every finding is one the check fails on.
	var marked struct {
		Summary struct {
			NewFindings *int `json:"newFindings"`
		} `json:"summary"`
	}
	if err := json.Unmarshal(payload, &marked); err == nil && marked.Summary.NewFindings == nil {
		for index := range decoded.Findings {
			decoded.Findings[index].New = true
		}
		decoded.Summary.NewFindings = len(decoded.Findings)
		decoded.Summary.ExistingFindings = 0
	}
	return decoded, 0, nil
}

// retryAfter reads a Retry-After header in seconds, bounded, defaulting to
// five seconds.
func retryAfter(header http.Header) time.Duration {
	seconds, err := strconv.Atoi(strings.TrimSpace(header.Get("Retry-After")))
	if err != nil || seconds < 0 {
		return defaultRetryAfter
	}
	return min(time.Duration(seconds)*time.Second, maxRetryAfter)
}

// postJSON sends one JSON request and returns the status, headers and raw
// body.
func (c *Client) postJSON(ctx context.Context, path string, body any) (int, http.Header, []byte, error) {
	payload, err := json.Marshal(body)
	if err != nil {
		return 0, nil, nil, fmt.Errorf("encode request: %w", err)
	}
	return c.send(ctx, http.MethodPost, path, payload)
}

// getJSON sends one bodiless GET and returns the status, headers and raw
// body.
func (c *Client) getJSON(ctx context.Context, path string) (int, http.Header, []byte, error) {
	return c.send(ctx, http.MethodGet, path, nil)
}

// send makes one request; a nil payload sends no body.
func (c *Client) send(ctx context.Context, method, path string, payload []byte) (int, http.Header, []byte, error) {
	var body io.Reader
	if payload != nil {
		body = bytes.NewReader(payload)
	}
	httpRequest, err := http.NewRequestWithContext(ctx, method, c.BaseURL+path, body)
	if err != nil {
		return 0, nil, nil, fmt.Errorf("build request: %w", err)
	}
	if payload != nil {
		httpRequest.Header.Set("Content-Type", "application/json")
	}
	httpRequest.Header.Set("Accept", "application/json")
	if c.UserAgent != "" {
		httpRequest.Header.Set("User-Agent", c.UserAgent)
	}
	if c.Token != "" {
		httpRequest.Header.Set("Authorization", "Bearer "+c.Token)
	}
	if c.Workspace != "" {
		httpRequest.Header.Set(workspaceHeader, c.Workspace)
	}

	client := c.HTTP
	if client == nil {
		client = &http.Client{Timeout: defaultTimeout, CheckRedirect: sameOrigin}
	}
	response, err := client.Do(httpRequest)
	if err != nil {
		err = fmt.Errorf("reach %s: %w", c.BaseURL, err)
		if ctx.Err() != nil || !noAnswer(err) {
			return 0, nil, nil, err
		}
		return 0, nil, nil, unreachable(err)
	}
	defer response.Body.Close()
	if latest := strings.TrimSpace(response.Header.Get(latestVersionHeader)); latest != "" && c.LatestVersion != nil {
		c.LatestVersion(latest)
	}

	responseBody, err := io.ReadAll(io.LimitReader(response.Body, maxResponseBytes+1))
	if err != nil {
		err = fmt.Errorf("read response: %w", err)
		if ctx.Err() != nil || !noAnswer(err) {
			return 0, nil, nil, err
		}
		return 0, nil, nil, unreachable(err)
	}
	if len(responseBody) > maxResponseBytes {
		return 0, nil, nil, fmt.Errorf("response exceeds %d bytes", maxResponseBytes)
	}
	return response.StatusCode, response.Header, c.workspaceRefusal(response.StatusCode, responseBody), nil
}

// workspaceNotFound is the service's answer for a workspace the account is
// not a member of, an archived one included.
const workspaceNotFound = "workspace_not_found"

// workspaceRefusal is payload, or WorkspaceRefusal's text under the same code
// when payload is the service's workspace_not_found.
func (c *Client) workspaceRefusal(status int, payload []byte) []byte {
	if c.WorkspaceRefusal == nil || c.Workspace == "" || status != http.StatusNotFound {
		return payload
	}
	var body ErrorBody
	if err := json.Unmarshal(payload, &body); err != nil || body.Code != workspaceNotFound {
		return payload
	}
	body.Message, body.Remedy = c.WorkspaceRefusal.Message, c.WorkspaceRefusal.Remedy
	replaced, err := json.Marshal(body)
	if err != nil {
		return payload
	}
	return replaced
}

// IgnoreRequest is the POST /v1/ignore and POST /v1/unignore body.
type IgnoreRequest struct {
	FindingID string `json:"findingId"`
	// Reason says why the finding is ignored. Only an ignore sends it.
	Reason string `json:"reason,omitempty"`
}

// IgnoreResponse is the successful POST /v1/ignore and POST /v1/unignore
// body.
type IgnoreResponse struct {
	FindingID string `json:"findingId"`
	Status    string `json:"status"`
	// Reason is the reason the service recorded for an ignore. A service
	// that records none leaves it empty.
	Reason string `json:"reason,omitempty"`
}

// Ignore asks the service to stop reporting one finding in its repository.
// Ignoring a finding twice succeeds. Service failures come back as *Error.
func (c *Client) Ignore(ctx context.Context, findingID string) (IgnoreResponse, error) {
	return c.postFinding(ctx, ignorePath, "ignore", IgnoreRequest{FindingID: findingID})
}

// IgnoreBecause is Ignore with the reason the finding is ignored, for a
// person who later reads the ignore. A service that does not take reasons
// refuses a body that has one as it refuses an unknown finding, so on that
// refusal the ignore is sent again without it. The response's Reason says
// whether the service recorded it.
func (c *Client) IgnoreBecause(ctx context.Context, findingID, reason string) (IgnoreResponse, error) {
	reason = strings.TrimSpace(reason)
	if reason == "" {
		return c.Ignore(ctx, findingID)
	}
	response, err := c.postFinding(ctx, ignorePath, "ignore", IgnoreRequest{FindingID: findingID, Reason: reason})
	var refused *Error
	if errors.As(err, &refused) && refused.Body.Code == "finding_not_found" {
		return c.Ignore(ctx, findingID)
	}
	return response, err
}

// Unignore asks the service to report one ignored finding again in its
// repository. Unignoring a finding that is not ignored succeeds. Service
// failures come back as *Error.
func (c *Client) Unignore(ctx context.Context, findingID string) (IgnoreResponse, error) {
	return c.postFinding(ctx, unignorePath, "unignore", IgnoreRequest{FindingID: findingID})
}

func (c *Client) postFinding(ctx context.Context, path, name string, request IgnoreRequest) (IgnoreResponse, error) {
	findingID := request.FindingID
	status, header, payload, err := c.postJSON(ctx, path, request)
	if err != nil {
		return IgnoreResponse{}, err
	}
	if status < 200 || status >= 300 {
		return IgnoreResponse{}, decodeError(status, header, payload)
	}
	var decoded IgnoreResponse
	if err := json.Unmarshal(payload, &decoded); err != nil {
		return IgnoreResponse{}, fmt.Errorf("decode %s response: %w", name, err)
	}
	if decoded.FindingID == "" {
		decoded.FindingID = findingID
	}
	return decoded, nil
}

// IgnoreList is the GET /v1/ignores body: one page, newest first, of the
// findings the workspace ignored in one repository.
type IgnoreList struct {
	Repository IgnoredRepository `json:"repository"`
	Total      int               `json:"total"`
	// Page is zero-based.
	Page     int              `json:"page"`
	PageSize int              `json:"pageSize"`
	Ignores  []IgnoredFinding `json:"ignores"`
}

// IgnoredRepository names the repository an IgnoreList is about.
type IgnoredRepository struct {
	FullName string `json:"fullName"`
}

// IgnoredFinding is one ignore. FindingID, the id `slopcop unignore` takes,
// and the finding's title, path and line are nil when the service no longer
// records the finding. Text fields come from the analyzed repository and are
// hostile.
type IgnoredFinding struct {
	ID        string  `json:"id"`
	PolicyID  string  `json:"policyId"`
	FindingID *string `json:"findingId"`
	Title     *string `json:"title"`
	Path      *string `json:"path"`
	StartLine *int    `json:"startLine"`
	Severity  string  `json:"severity"`
	// IgnoredAt is an RFC 3339 time.
	IgnoredAt string `json:"ignoredAt"`
	// IgnoredBy is nil when the service has no record of who ignored it.
	IgnoredBy *IgnoredBy `json:"ignoredBy"`
	// Reason is why it was ignored, when the service recorded one.
	Reason *string `json:"reason,omitempty"`
}

// IgnoredBy is the account that ignored a finding.
type IgnoredBy struct {
	Username    string `json:"username"`
	DisplayName string `json:"displayName"`
}

// Ignores lists one zero-based page of the findings the workspace ignored in
// the repository repoURL names, the canonical URL a check sends. Service
// failures come back as *Error.
func (c *Client) Ignores(ctx context.Context, repoURL string, page int) (IgnoreList, error) {
	query := url.Values{"repoUrl": {repoURL}, "page": {strconv.Itoa(page)}}
	status, header, payload, err := c.getJSON(ctx, ignoresPath+"?"+query.Encode())
	if err != nil {
		return IgnoreList{}, err
	}
	var decoded IgnoreList
	if err := decodeAnswer(status, header, ignoresPath, payload, &decoded); err != nil {
		return IgnoreList{}, err
	}
	if decoded.Ignores == nil {
		decoded.Ignores = []IgnoredFinding{}
	}
	return decoded, nil
}

// ReviewDisposition is the POST /v1/check/{checkId}/review/dispositions body:
// a command a caller ran on a reported review.
type ReviewDisposition struct {
	Kind   string `json:"kind"`
	Key    string `json:"key,omitempty"`
	Reason string `json:"reason,omitempty"`
	// Category is an override's category, beside its reason: one of
	// review.OverrideCategories, or "" for none.
	Category string `json:"category,omitempty"`
}

// The dispositions the CLI sends.
const (
	DispositionFindingOverridden = "finding_overridden"
	DispositionOverrideUndone    = "finding_override_undone"
	DispositionReviewOverridden  = "overridden"
)

// BestEffort is a copy of the client for a request that must not hold up or
// change a command: it gives up after timeout, follows no redirect, and does
// not report a newer release.
func (c *Client) BestEffort(timeout time.Duration) *Client {
	limited := *c
	limited.LatestVersion = nil
	limited.WorkspaceRefusal = nil
	limited.HTTP = &http.Client{
		Timeout:       timeout,
		CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse },
	}
	if c.HTTP != nil {
		limited.HTTP.Transport = c.HTTP.Transport
	}
	return &limited
}

// ReportReview posts the local review of a check and returns the service's
// status for it. See review.Report for the body.
func (c *Client) ReportReview(ctx context.Context, checkID string, report any) (string, error) {
	return c.postReview(ctx, checkPath+"/"+url.PathEscape(checkID)+"/review", report)
}

// ReportReviewSummary posts whether the local review of a check ran and how
// many reviewers finished, and returns the service's status for it.
func (c *Client) ReportReviewSummary(ctx context.Context, checkID string, summary LocalReviewSummary) (string, error) {
	return c.postReview(ctx, checkPath+"/"+url.PathEscape(checkID)+"/review/summary", summary)
}

// RecordReviewDisposition posts a command run on a reported review and
// returns the service's status for it.
func (c *Client) RecordReviewDisposition(ctx context.Context, checkID string, disposition ReviewDisposition) (string, error) {
	return c.postReview(ctx, checkPath+"/"+url.PathEscape(checkID)+"/review/dispositions", disposition)
}

func (c *Client) postReview(ctx context.Context, path string, body any) (string, error) {
	status, header, payload, err := c.postJSON(ctx, path, body)
	if err != nil {
		return "", err
	}
	if status < 200 || status >= 300 {
		return "", decodeError(status, header, payload)
	}
	var answer struct {
		Status string `json:"status"`
	}
	if err := json.Unmarshal(payload, &answer); err != nil {
		return "", fmt.Errorf("decode review answer: %w", err)
	}
	return answer.Status, nil
}

// decodeError builds the *Error for a non-2xx answer, keeping the wait its
// Retry-After header names.
func decodeError(status int, header http.Header, payload []byte) *Error {
	var body ErrorBody
	err := json.Unmarshal(payload, &body)
	if known, ok := knownErrors[body.Code]; err == nil && ok && body.Message == "" {
		body.Message = known.Message
		if body.Remedy == "" {
			body.Remedy = known.Remedy
		}
	}
	if err != nil || body.Message == "" {
		excerpt := strings.TrimSpace(string(payload))
		if len(excerpt) > 200 {
			excerpt = excerpt[:200] + "..."
		}
		body = ErrorBody{
			Message: fmt.Sprintf("the check service returned HTTP %d", status),
			Remedy:  "Check the service URL, then retry.",
		}
		if excerpt != "" {
			body.Remedy = fmt.Sprintf("Check the service URL, then retry. Response: %s", excerpt)
		}
	}
	return &Error{StatusCode: status, Body: body, RetryAfter: namedRetryAfter(header, time.Now())}
}

// namedRetryAfter is the wait a Retry-After header names, in delta-seconds
// or as an HTTP date, and 0 when it names none. Unlike retryAfter it is not
// bounded: it is what to tell the caller, not how long Check sleeps.
func namedRetryAfter(header http.Header, now time.Time) time.Duration {
	value := strings.TrimSpace(header.Get("Retry-After"))
	if value == "" {
		return 0
	}
	if seconds, err := strconv.Atoi(value); err == nil {
		return time.Duration(max(seconds, 0)) * time.Second
	}
	if at, err := http.ParseTime(value); err == nil && at.After(now) {
		return at.Sub(now).Round(time.Second)
	}
	return 0
}
