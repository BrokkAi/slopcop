package cli

import (
	"errors"
	"fmt"
	"io"

	"github.com/spf13/cobra"

	"github.com/BrokkAi/slopcop/internal/report"
	"github.com/BrokkAi/slopcop/internal/service"
)

// remoteUnavailable is why status or whoami could not ask the service: its
// refusal, such as rate_limited, or service_unreachable when it got no
// answer.
type remoteUnavailable struct {
	Code      string `json:"code"`
	Message   string `json:"message"`
	Remedy    string `json:"remedy"`
	Retryable bool   `json:"retryable"`
	// RetryAfterSeconds is the wait the service named, absent when none.
	RetryAfterSeconds int `json:"retryAfterSeconds,omitempty"`
}

func newRemoteUnavailable(failure *service.Error) remoteUnavailable {
	return remoteUnavailable{
		Code:              failure.Body.Code,
		Message:           failure.Error(),
		Remedy:            failure.Body.Remedy,
		Retryable:         failure.Body.Retryable,
		RetryAfterSeconds: failure.RetryAfterSeconds(),
	}
}

// text is the remote half's line in human output.
func (r remoteUnavailable) text() string {
	if r.Code == "" {
		return "unavailable: " + report.Printable(r.Message)
	}
	return fmt.Sprintf("unavailable (%s): %s", r.Code, report.Printable(r.Message))
}

// statusLocalReport is what status knows without the service: the service
// and login it would ask, the workspace it would choose and why, and the
// checkout's repository. Account and Workspace are set only when the service
// answered whoami before a later request was refused.
type statusLocalReport struct {
	Service  string `json:"service"`
	SignedIn bool   `json:"signedIn"`
	// Account and Workspace are whoami's answer, when it gave one.
	Account   *service.Account   `json:"account,omitempty"`
	Workspace *service.Workspace `json:"workspace,omitempty"`
	// Source says how the workspace is chosen: flag, env, mapping or login.
	Source string `json:"workspaceSource"`
	// Chosen is the workspace --workspace, $SLOPCOP_WORKSPACE or the
	// checkout's mapping names, absent for the login's own.
	Chosen     *statusWorkspaceRef `json:"workspaceChosen,omitempty"`
	Repository statusRepository    `json:"repository"`
	// Unavailable is why the service's half is missing.
	Unavailable remoteUnavailable `json:"unavailable"`
}

// localStatusFailure prints status's local half when err is a service
// failure, with the refusal's message and remedy on stderr, and ends with
// exit 2 as serviceFailure does. Any other error is returned as is.
func localStatusFailure(cmd *cobra.Command, format string, local statusLocalReport, err error) error {
	var failure *service.Error
	if !errors.As(err, &failure) {
		return err
	}
	local.Unavailable = newRemoteUnavailable(failure)
	if local.Repository.State != statusUnsupported {
		local.Repository.State = statusUnknown
	}
	if format == "json" {
		if err := writeJSON(cmd.OutOrStdout(), local); err != nil {
			return err
		}
	} else {
		writeLocalStatus(cmd.OutOrStdout(), local)
	}
	return serviceFailure(cmd, err)
}

// localChoice is the workspace choice as status reports it without the
// service: the name or id the flag or environment gave, or the mapping's.
func localChoice(choice workspaceChoice) *statusWorkspaceRef {
	switch choice.Source {
	case sourceLogin:
		return nil
	case sourceMapping:
		return &statusWorkspaceRef{ID: choice.Value, Name: choice.Name}
	default:
		return &statusWorkspaceRef{Name: choice.Value}
	}
}

// writeLocalStatus prints status's local half for a person or an agent.
func writeLocalStatus(out io.Writer, local statusLocalReport) {
	name := report.Printable(local.Repository.FullName)
	if local.Repository.Provider != "" {
		name += " (" + local.Repository.Provider + ")"
	}
	fmt.Fprintf(out, "Repository: %s\n", name)
	state := "unknown (the service did not answer)"
	if local.Repository.State == statusUnsupported {
		state = statusText(local.Repository)
	}
	fmt.Fprintf(out, "State:      %s\n", state)
	if local.Account != nil {
		account := local.Account.Username
		if local.Account.Email != "" {
			account += " <" + local.Account.Email + ">"
		}
		fmt.Fprintf(out, "Account:    %s\n", account)
	}
	switch {
	case local.Chosen != nil:
		fmt.Fprintf(out, "Workspace:  %q\n", report.Printable(valueOr(local.Chosen.Name, local.Chosen.ID)))
	case local.Workspace != nil:
		fmt.Fprintf(out, "Workspace:  %s (%s, %s)\n", local.Workspace.Name, local.Workspace.Kind, local.Workspace.Role)
	default:
		fmt.Fprintf(out, "Workspace:  this login's workspace (the service did not say which)\n")
	}
	fmt.Fprintf(out, "Chosen by:  %s\n", sourceText(local.Source))
	fmt.Fprintf(out, "Login:      %s\n", loginText(local.SignedIn))
	fmt.Fprintf(out, "Service:    %s\n", local.Service)
	fmt.Fprintf(out, "Remote:     %s\n", local.Unavailable.text())
}

// whoamiLocalReport is what whoami knows without the service.
type whoamiLocalReport struct {
	Service     string            `json:"service"`
	SignedIn    bool              `json:"signedIn"`
	Checkout    *localCheckout    `json:"checkout,omitempty"`
	Services    []storedService   `json:"services"`
	Unavailable remoteUnavailable `json:"unavailable"`
}

// localCheckout is the workspace this machine maps the checkout to, before
// the service says whether the account can still use it.
type localCheckout struct {
	Repository    string `json:"repository"`
	WorkspaceID   string `json:"workspaceId"`
	WorkspaceName string `json:"workspaceName"`
	// Overridden is true while $SLOPCOP_WORKSPACE names a workspace, which
	// wins over the mapping.
	Overridden bool `json:"overridden,omitempty"`
}

// newLocalCheckout is the mapping whoamiCheckout found, without its Usable,
// which only the service can answer.
func newLocalCheckout(mapping *checkoutMapping) *localCheckout {
	if mapping == nil {
		return nil
	}
	return &localCheckout{Repository: mapping.Repository, WorkspaceID: mapping.WorkspaceID,
		WorkspaceName: mapping.WorkspaceName, Overridden: mapping.Overridden}
}

// localWhoamiFailure prints whoami's local half when err is a service
// failure, then ends as serviceFailure does. Any other error is returned as
// is.
func localWhoamiFailure(cmd *cobra.Command, format string, local whoamiLocalReport, err error) error {
	var failure *service.Error
	if !errors.As(err, &failure) {
		return err
	}
	local.Unavailable = newRemoteUnavailable(failure)
	out := cmd.OutOrStdout()
	if format == "json" {
		if err := writeJSON(out, local); err != nil {
			return err
		}
		return serviceFailure(cmd, err)
	}
	fmt.Fprintf(out, "Login:     %s\n", loginText(local.SignedIn))
	if local.Checkout != nil {
		fmt.Fprintf(out, "Checkout:  %s is mapped to %q (`slopcop workspace map`)\n",
			repositoryName(local.Checkout.Repository), valueOr(local.Checkout.WorkspaceName, local.Checkout.WorkspaceID))
	}
	fmt.Fprintf(out, "Service:   %s\n", local.Service)
	if len(local.Services) > 1 {
		for _, entry := range local.Services {
			text := loginText(entry.SignedIn)
			if entry.Default {
				text += ", default"
			}
			fmt.Fprintf(out, "Stored:    %s (%s)\n", entry.Service, text)
		}
	}
	fmt.Fprintf(out, "Remote:    %s\n", local.Unavailable.text())
	return serviceFailure(cmd, err)
}
