package service

import (
	"context"
	"net/url"
)

const reviewOverridesPath = "/v1/review-overrides"

// Whether a workspace shares review overrides, as GET /v1/review-overrides
// says it. Only the exact "on" means overrides are shared.
const (
	ReviewOverrideSharingOn  = "on"
	ReviewOverrideSharingOff = "off"
)

// The statuses the review override routes answer with.
const (
	// ReviewOverrideShared: the override is new to the workspace.
	ReviewOverrideShared = "shared"
	// ReviewOverrideUpdated: the key was already shared; the reason was
	// replaced.
	ReviewOverrideUpdated = "updated"
	// ReviewOverrideFull: the repository already holds as many overrides as
	// a review reads, so the service stored nothing.
	ReviewOverrideFull = "full"
	// ReviewOverrideOff: the workspace turned sharing off; nothing was stored.
	ReviewOverrideOff = "off"
	// ReviewOverrideUndone: the shared override is undone for the workspace.
	ReviewOverrideUndone = "undone"
	// ReviewOverrideNotShared: the workspace held no such override.
	ReviewOverrideNotShared = "not_shared"
)

// Who made a shared review override, as the CLI saw it.
const (
	ReviewOverrideActorPerson = "person"
	ReviewOverrideActorAgent  = "agent"
)

// ReviewOverrideFinding is an overridden review finding as shared: where it
// was cited and the reviewer's prose, with code blocks and long inline code stripped.
type ReviewOverrideFinding struct {
	Priority  string `json:"priority,omitempty"`
	Path      string `json:"path"`
	StartLine int    `json:"startLine"`
	EndLine   int    `json:"endLine"`
	Title     string `json:"title"`
	Message   string `json:"message,omitempty"`
	Category  string `json:"category,omitempty"`
}

// ReviewOverrideActor says whether a person or an agent ran the command, and
// under which harness. The CLI asserts it, so it is advisory.
type ReviewOverrideActor struct {
	Kind    string `json:"kind"`
	Harness string `json:"harness,omitempty"`
}

// ReviewOverrideAccount is the account behind a shared override or its undo.
type ReviewOverrideAccount struct {
	Username    string `json:"username"`
	DisplayName string `json:"displayName"`
}

// ReviewOverride is one review override shared with a workspace. CreatedBy
// and Actor are of the latest create or reason change; CreatedBy is nil once
// that account is erased. Every text field is hostile text.
type ReviewOverride struct {
	Key              string                 `json:"key"`
	Finding          ReviewOverrideFinding  `json:"finding"`
	Reason           string                 `json:"reason"`
	Category         string                 `json:"category,omitempty"`
	LineFingerprints []string               `json:"lineFingerprints"`
	CreatedAt        string                 `json:"createdAt"`
	CreatedBy        *ReviewOverrideAccount `json:"createdBy"`
	Actor            ReviewOverrideActor    `json:"actor"`
	CheckID          string                 `json:"checkId,omitempty"`
	CLIVersion       string                 `json:"cliVersion,omitempty"`
}

// UndoneReviewOverride is a shared override a member undid.
type UndoneReviewOverride struct {
	Key      string                 `json:"key"`
	UndoneAt string                 `json:"undoneAt"`
	UndoneBy *ReviewOverrideAccount `json:"undoneBy"`
}

// ReviewOverrideList is the GET /v1/review-overrides body: the repository's
// active shared overrides, newest first, and the undone ones. Both lists are
// empty when Sharing is not ReviewOverrideSharingOn.
type ReviewOverrideList struct {
	Sharing    string `json:"sharing"`
	Repository struct {
		FullName string `json:"fullName"`
	} `json:"repository"`
	Overrides []ReviewOverride       `json:"overrides"`
	Undone    []UndoneReviewOverride `json:"undone"`
}

// ShareReviewOverrideRequest is the POST /v1/review-overrides body.
type ShareReviewOverrideRequest struct {
	RepoURL          string                `json:"repoUrl"`
	Key              string                `json:"key"`
	Finding          ReviewOverrideFinding `json:"finding"`
	Reason           string                `json:"reason"`
	LineFingerprints []string              `json:"lineFingerprints"`
	CheckID          string                `json:"checkId,omitempty"`
	CLIVersion       string                `json:"cliVersion"`
	Actor            ReviewOverrideActor   `json:"actor"`
}

// ShareReviewOverrideResponse is the POST /v1/review-overrides answer.
// Override is nil when Status is ReviewOverrideOff.
type ShareReviewOverrideResponse struct {
	Status   string          `json:"status"`
	Override *ReviewOverride `json:"override,omitempty"`
}

// UndoReviewOverrideRequest is the POST /v1/review-overrides/undo body.
type UndoReviewOverrideRequest struct {
	RepoURL    string               `json:"repoUrl"`
	Key        string               `json:"key"`
	CLIVersion string               `json:"cliVersion,omitempty"`
	Actor      *ReviewOverrideActor `json:"actor,omitempty"`
}

// ListReviewOverrides reads the review overrides the workspace shares for a
// repository. The request carries the repository URL and nothing else.
// Service failures come back as *Error.
func (c *Client) ListReviewOverrides(ctx context.Context, repoURL string) (ReviewOverrideList, error) {
	var decoded ReviewOverrideList
	query := url.Values{"repoUrl": {repoURL}}
	status, header, payload, err := c.getJSON(ctx, reviewOverridesPath+"?"+query.Encode())
	if err != nil {
		return ReviewOverrideList{}, err
	}
	if err := decodeAnswer(status, header, reviewOverridesPath, payload, &decoded); err != nil {
		return ReviewOverrideList{}, err
	}
	return decoded, nil
}

// ShareReviewOverride shares one review override with the workspace, or
// replaces the reason of one already shared.
func (c *Client) ShareReviewOverride(ctx context.Context, request ShareReviewOverrideRequest) (ShareReviewOverrideResponse, error) {
	var decoded ShareReviewOverrideResponse
	err := c.write(ctx, reviewOverridesPath, request, &decoded)
	return decoded, err
}

// UndoReviewOverride undoes a shared review override for the workspace and
// returns the service's status for it.
func (c *Client) UndoReviewOverride(ctx context.Context, request UndoReviewOverrideRequest) (string, error) {
	var decoded struct {
		Status string `json:"status"`
	}
	err := c.write(ctx, reviewOverridesPath+"/undo", request, &decoded)
	return decoded.Status, err
}

// PostReviewOverride sends an already encoded body to one of the review
// override routes: undo when undo is set, else share. A send that could not
// reach the service is kept as its body and retried with this.
func (c *Client) PostReviewOverride(ctx context.Context, undo bool, body []byte) (ShareReviewOverrideResponse, error) {
	path := reviewOverridesPath
	if undo {
		path += "/undo"
	}
	status, header, payload, err := c.send(ctx, "POST", path, body)
	if err != nil {
		return ShareReviewOverrideResponse{}, err
	}
	var decoded ShareReviewOverrideResponse
	err = decodeAnswer(status, header, path, payload, &decoded)
	return decoded, err
}
