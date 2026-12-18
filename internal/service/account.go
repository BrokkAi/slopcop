package service

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
)

const (
	whoamiPath          = "/v1/whoami"
	workspacePath       = "/v1/workspace"
	repositoriesPath    = "/v1/repositories"
	repositoryStatePath = "/v1/repositories/state"
	// pullRequestChecksPath turns one repository's Check pull requests
	// setting on or off in the login's workspace.
	pullRequestChecksPath = "/v1/repositories/pull-request-checks"
)

// Account is the person behind a login.
type Account struct {
	ID          string `json:"id"`
	Username    string `json:"username"`
	DisplayName string `json:"displayName"`
	Email       string `json:"email"`
}

// Workspace is one workspace of the account, with the account's role in it.
// Current marks the one the login is bound to: its checks and ignores run in,
// and bill, that workspace.
type Workspace struct {
	ID      string `json:"id"`
	Name    string `json:"name"`
	Kind    string `json:"kind"`
	Role    string `json:"role"`
	Current bool   `json:"current"`
}

// Whoami is the GET /v1/whoami body: the account, the login's workspace and
// its plan ("pro" or "free"), and every workspace of the account.
type Whoami struct {
	Account    Account     `json:"account"`
	Workspace  Workspace   `json:"workspace"`
	Plan       string      `json:"plan"`
	Workspaces []Workspace `json:"workspaces"`
	// Credits is what funds the bound workspace's next checks: its free
	// checks left this period, then credits. Nil for a workspace that is
	// never charged for a check, and from a service from before it.
	Credits *Credits `json:"credits,omitempty"`
	// Changes is the bound workspace's plan when it is priced by reviewed
	// change, in place of Credits: changes used and left this period, and
	// change credits. Nil for a service that prices by check, and from a
	// service from before plans.
	Changes *Changes `json:"changes,omitempty"`
}

// Repository is one repository of the login's workspace. Enabled is the
// owner's choice; Active is whether it may be checked now: enabled and
// within the workspace's active limit.
type Repository struct {
	ID       string `json:"id"`
	Provider string `json:"provider"`
	FullName string `json:"fullName"`
	Enabled  bool   `json:"enabled"`
	Active   bool   `json:"active"`
	// PullRequestChecks is the service's answer to which workspace checks
	// the repository's pull requests, as it was sent: absent from a service
	// that does not say, null when no workspace checks them. Read it with
	// PullRequestCheckWorkspace.
	PullRequestChecks json.RawMessage `json:"pullRequestChecks,omitempty"`
	// PullRequestChecksEnabled is this workspace's own Check pull requests
	// setting, which may be on while another workspace, which turned it on
	// first, checks the pull requests. It is nil from a service that does
	// not say.
	PullRequestChecksEnabled *bool `json:"pullRequestChecksEnabled,omitempty"`
}

// PullRequestCheckWorkspace is the workspace that checks a repository's pull
// requests. The findings on a pull request, and the ignores that apply to
// them, are that workspace's, whichever workspace a local check runs in.
type PullRequestCheckWorkspace struct {
	WorkspaceID string `json:"workspaceId"`
	// WorkspaceName is empty for a personal workspace, which has no name of
	// its own to the service.
	WorkspaceName string `json:"workspaceName"`
	// Member says the account belongs to it, so --workspace reaches it.
	Member bool `json:"member"`
}

// PullRequestCheckWorkspace reads PullRequestChecks. known is false when the
// service did not say, or said something this version cannot read; a nil
// workspace with known true means no workspace checks the pull requests.
func (r Repository) PullRequestCheckWorkspace() (workspace *PullRequestCheckWorkspace, known bool) {
	return decodePullRequestCheckWorkspace(r.PullRequestChecks)
}

// PullRequestCheckSetting is the POST /v1/repositories/pull-request-checks
// answer: the workspace's own setting after the change, and the workspace
// that checks the pull requests after it, which the first workspace to turn
// the setting on stays until its setting goes off.
type PullRequestCheckSetting struct {
	RepositoryID             string          `json:"repositoryId"`
	FullName                 string          `json:"fullName"`
	PullRequestChecksEnabled bool            `json:"pullRequestChecksEnabled"`
	PullRequestChecks        json.RawMessage `json:"pullRequestChecks"`
}

// PullRequestCheckWorkspace reads PullRequestChecks, as Repository's does.
func (s PullRequestCheckSetting) PullRequestCheckWorkspace() (workspace *PullRequestCheckWorkspace, known bool) {
	return decodePullRequestCheckWorkspace(s.PullRequestChecks)
}

func decodePullRequestCheckWorkspace(raw json.RawMessage) (workspace *PullRequestCheckWorkspace, known bool) {
	if len(raw) == 0 {
		return nil, false
	}
	var decoded *PullRequestCheckWorkspace
	if err := json.Unmarshal(raw, &decoded); err != nil {
		return nil, false
	}
	if decoded != nil && decoded.WorkspaceID == "" {
		return nil, false
	}
	return decoded, true
}

// RepositoryList is the GET /v1/repositories body.
type RepositoryList struct {
	WorkspaceID string `json:"workspaceId"`
	// ActiveRepositoryLimit is nil when the workspace has no limit.
	ActiveRepositoryLimit *int64       `json:"activeRepositoryLimit"`
	ActiveRepositories    int64        `json:"activeRepositories"`
	CanManageRepositories bool         `json:"canManageRepositories"`
	Repositories          []Repository `json:"repositories"`
}

// RepositoryState is the POST /v1/repositories/state answer.
type RepositoryState struct {
	RepositoryID string `json:"repositoryId"`
	FullName     string `json:"fullName"`
	Enabled      bool   `json:"enabled"`
	Active       bool   `json:"active"`
}

// Whoami reads the login's account, workspace and plan.
func (c *Client) Whoami(ctx context.Context) (Whoami, error) {
	var decoded Whoami
	if err := c.read(ctx, whoamiPath, &decoded); err != nil {
		return Whoami{}, err
	}
	if decoded.Workspaces == nil {
		decoded.Workspaces = []Workspace{}
	}
	return decoded, nil
}

// UseWorkspace binds the login, and only the login, to another workspace of
// the account.
func (c *Client) UseWorkspace(ctx context.Context, workspaceID string) error {
	var decoded struct {
		WorkspaceID string `json:"workspaceId"`
	}
	return c.write(ctx, workspacePath, map[string]string{"workspaceId": workspaceID}, &decoded)
}

// Repositories lists the login's workspace's repositories.
func (c *Client) Repositories(ctx context.Context) (RepositoryList, error) {
	var decoded RepositoryList
	if err := c.read(ctx, repositoriesPath, &decoded); err != nil {
		return RepositoryList{}, err
	}
	if decoded.Repositories == nil {
		decoded.Repositories = []Repository{}
	}
	return decoded, nil
}

// SetRepositoryEnabled enables or disables one repository of the login's
// workspace. Only the workspace's owner may.
func (c *Client) SetRepositoryEnabled(ctx context.Context, repositoryID string, enabled bool) (RepositoryState, error) {
	var decoded RepositoryState
	err := c.write(ctx, repositoryStatePath, struct {
		RepositoryID string `json:"repositoryId"`
		Enabled      bool   `json:"enabled"`
	}{repositoryID, enabled}, &decoded)
	return decoded, err
}

// SetPullRequestChecks turns the login's workspace's Check pull requests
// setting for one repository on or off. Only the workspace's owner or a
// manager may.
func (c *Client) SetPullRequestChecks(ctx context.Context, repositoryID string, enabled bool) (PullRequestCheckSetting, error) {
	var decoded PullRequestCheckSetting
	err := c.write(ctx, pullRequestChecksPath, struct {
		RepositoryID string `json:"repositoryId"`
		Enabled      bool   `json:"enabled"`
	}{repositoryID, enabled}, &decoded)
	return decoded, err
}

// TokenRoute is where a login revokes its own token.
const TokenRoute = "/v1/token"

// RevokeToken asks the service to revoke the client's own token, as
// `slopcop logout` does. The service answers 204 for any token, live or not,
// so success says only that the service no longer accepts it. Any other
// answer, such as 404 from a service without the route, is an *Error.
func (c *Client) RevokeToken(ctx context.Context) error {
	status, header, payload, err := c.send(ctx, http.MethodDelete, TokenRoute, nil)
	if err != nil {
		return err
	}
	if status == http.StatusNoContent {
		return nil
	}
	return decodeError(status, header, payload)
}

func (c *Client) read(ctx context.Context, path string, into any) error {
	status, header, payload, err := c.getJSON(ctx, path)
	if err != nil {
		return err
	}
	return decodeAnswer(status, header, path, payload, into)
}

func (c *Client) write(ctx context.Context, path string, body, into any) error {
	status, header, payload, err := c.postJSON(ctx, path, body)
	if err != nil {
		return err
	}
	return decodeAnswer(status, header, path, payload, into)
}

// decodeAnswer decodes a 2xx body into into, and anything else into *Error.
func decodeAnswer(status int, header http.Header, path string, payload []byte, into any) error {
	if status < 200 || status >= 300 {
		return decodeError(status, header, payload)
	}
	if err := json.Unmarshal(payload, into); err != nil {
		return fmt.Errorf("decode %s response: %w", path, err)
	}
	return nil
}
