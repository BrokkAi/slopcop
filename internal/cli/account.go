package cli

import (
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"strings"
	"text/tabwriter"
	"time"

	"github.com/spf13/cobra"
	"golang.org/x/term"

	"github.com/BrokkAi/slopcop/internal/config"
	"github.com/BrokkAi/slopcop/internal/service"
)

const accountTimeout = time.Minute

// accountClient is a client for the login's own account routes, with the
// service URL it resolved.
func accountClient(cmd *cobra.Command, serviceFlag, version string) (*service.Client, error) {
	cfg, err := config.Load()
	if err != nil {
		return nil, err
	}
	target := resolveServiceURL(cfg, serviceFlag)
	client, err := service.New(target, resolveToken(cfg, target), "slopcop/"+version, accountTimeout)
	if err != nil {
		return nil, err
	}
	noticeService(cmd.ErrOrStderr(), client.BaseURL)
	noticeUpdates(cmd, client, version)
	return client, nil
}

// serviceFailure prints a service failure's message and remedy, as a check
// does, and ends with exit 2. Any other error is returned as is.
func serviceFailure(cmd *cobra.Command, err error) error {
	var serviceError *service.Error
	if errors.As(err, &serviceError) {
		fmt.Fprintln(cmd.ErrOrStderr(), remedyText(serviceError))
		return silentExit{service.ExitIncomplete}
	}
	return err
}

func addFormatFlag(command *cobra.Command, format *string) {
	command.Flags().StringVar(format, "format", "human", "output format: human or json")
}

func checkFormat(format string) error {
	if format != "human" && format != "json" {
		return fmt.Errorf("invalid argument %q for --format: use human or json", format)
	}
	return nil
}

func writeJSON(out io.Writer, value any) error {
	encoder := json.NewEncoder(out)
	encoder.SetIndent("", "  ")
	return encoder.Encode(value)
}

// planText is a workspace's plan for a person: the plan priced by change,
// with its state, when the service sent one, else the older plan label.
func planText(legacy string, changes *service.Changes) string {
	if changes != nil {
		return changes.PlanText()
	}
	return planName(legacy)
}

// planName is the plan as the product names it.
func planName(plan string) string {
	switch plan {
	case "pro":
		return "Pro"
	case "free":
		return "Free"
	default:
		return plan
	}
}

func newWhoamiCommand(serviceURL *string, version string) *cobra.Command {
	format := ""
	command := &cobra.Command{
		Use:   "whoami",
		Short: "Show the account and the workspace checks run in and bill",
		Long: `Show the account behind this login, the workspace it is bound to (the one
its checks and ignores run in, and bill, unless the checkout is mapped to
another), that workspace's plan, and the service URL. Where plans are priced by
reviewed change, a Changes line says how many of the plan's changes are left
this period, when the next allowance starts, and the change credits held. In
a checkout this machine maps to a workspace, a Checkout line names that
workspace. Run 'slopcop status' before a check when it matters which
workspace pays.`,
		Args: cobra.NoArgs,
		RunE: func(cmd *cobra.Command, _ []string) error {
			if err := checkFormat(format); err != nil {
				return err
			}
			client, err := accountClient(cmd, *serviceURL, version)
			if err != nil {
				return err
			}
			// A configuration that cannot be read was already refused.
			cfg, _ := config.Load()
			services := storedServices(cfg)
			whoami, err := client.Whoami(cmd.Context())
			if err != nil {
				// What whoami knows without the service, for when it
				// refuses, as when it rate-limits the login.
				return localWhoamiFailure(cmd, format, whoamiLocalReport{
					Service:  client.BaseURL,
					SignedIn: client.Token != "",
					Checkout: newLocalCheckout(whoamiCheckout(cfg, client.BaseURL, service.Whoami{})),
					Services: services,
				}, err)
			}
			out := cmd.OutOrStdout()
			checkout := whoamiCheckout(cfg, client.BaseURL, whoami)
			if format == "json" {
				return writeJSON(out, struct {
					Service   string            `json:"service"`
					Account   service.Account   `json:"account"`
					Workspace service.Workspace `json:"workspace"`
					Plan      string            `json:"plan"`
					Changes   *service.Changes  `json:"changes,omitempty"`
					Checkout  *checkoutMapping  `json:"checkout,omitempty"`
					Services  []storedService   `json:"services"`
				}{client.BaseURL, whoami.Account, whoami.Workspace, whoami.Plan, whoami.Changes, checkout, services})
			}
			account := whoami.Account.Username
			if whoami.Account.Email != "" {
				account += " <" + whoami.Account.Email + ">"
			}
			fmt.Fprintf(out, "Account:   %s\n", account)
			fmt.Fprintf(out, "Workspace: %s (%s, %s)\n", whoami.Workspace.Name, whoami.Workspace.Kind, whoami.Workspace.Role)
			fmt.Fprintf(out, "Plan:      %s\n", planText(whoami.Plan, whoami.Changes))
			if whoami.Changes != nil {
				fmt.Fprintf(out, "Changes:   %s\n", whoami.Changes.Standing())
			}
			if checkout != nil {
				fmt.Fprintf(out, "Checkout:  %s\n", checkout.text())
			}
			fmt.Fprintf(out, "Service:   %s\n", client.BaseURL)
			if len(services) > 1 {
				// Only worth saying once there is more than one to mix up.
				for _, entry := range services {
					text := loginText(entry.SignedIn)
					if entry.Default {
						text += ", default"
					}
					fmt.Fprintf(out, "Stored:    %s (%s)\n", entry.Service, text)
				}
			}
			return nil
		},
	}
	addFormatFlag(command, &format)
	return command
}

// checkoutMapping is whoami's word on the checkout it was run in, when this
// machine maps its repository to a workspace: checks there do not run in
// the login's workspace above.
type checkoutMapping struct {
	Repository    string `json:"repository"`
	WorkspaceID   string `json:"workspaceId"`
	WorkspaceName string `json:"workspaceName"`
	// Usable is false when the account can no longer use that workspace,
	// so checks of the checkout are refused until it is mapped again.
	Usable bool `json:"usable"`
	// Overridden is true while $SLOPCOP_WORKSPACE names a workspace, which
	// wins over the mapping.
	Overridden bool `json:"overridden,omitempty"`
}

func (c checkoutMapping) text() string {
	if c.Overridden {
		return fmt.Sprintf("%s is mapped to %q, but $SLOPCOP_WORKSPACE is set and wins; `slopcop status` shows the workspace a check here runs in",
			repositoryName(c.Repository), valueOr(c.WorkspaceName, c.WorkspaceID))
	}
	if !c.Usable {
		return fmt.Sprintf("%s is mapped to %q, which this account cannot use; run `slopcop workspace map` or `slopcop workspace unmap`",
			repositoryName(c.Repository), valueOr(c.WorkspaceName, c.WorkspaceID))
	}
	return fmt.Sprintf("%s checks in, and bills, %q instead (`slopcop workspace map`)", repositoryName(c.Repository), c.WorkspaceName)
}

// whoamiCheckout is the mapping of the checkout in the working directory,
// or nil when there is none.
func whoamiCheckout(cfg config.Config, serviceURL string, whoami service.Whoami) *checkoutMapping {
	repoURL := checkoutRepoURL(".")
	mapped, ok := cfg.WorkspaceFor(serviceURL, repoURL)
	if repoURL == "" || !ok {
		return nil
	}
	checkout := &checkoutMapping{Repository: repoURL, WorkspaceID: mapped.ID, WorkspaceName: mapped.Name,
		Overridden: strings.TrimSpace(os.Getenv("SLOPCOP_WORKSPACE")) != ""}
	for _, workspace := range whoami.Workspaces {
		if strings.EqualFold(workspace.ID, mapped.ID) {
			checkout.Usable, checkout.WorkspaceName = true, workspace.Name
		}
	}
	return checkout
}

func newWorkspaceCommand(serviceURL *string, version string) *cobra.Command {
	command := &cobra.Command{
		Use:   "workspace",
		Short: "List workspaces, or choose the one a checkout or this login checks in",
		Long: `List your account's workspaces, map a repository to one of them, or bind
this login to another of them.

A command runs in, and bills, the first of: --workspace, $SLOPCOP_WORKSPACE,
the workspace this machine maps the checkout's repository to ('slopcop
workspace map', or 'slopcop enable'), and the workspace the login is bound
to. The login's is the one active in the browser when the login was
approved, until 'slopcop workspace use' moves it; moving it changes this
login only, never the browser. 'slopcop status' shows which one a checkout
gets and why.

Pull request checks run in the workspace that turned Check pull requests on
for the repository first, whatever a checkout checks in. 'slopcop workspace
move' moves them.`,
		Args: cobra.NoArgs,
	}
	command.AddCommand(
		newWorkspaceListCommand(serviceURL, version),
		newWorkspaceUseCommand(serviceURL, version),
		newWorkspaceMapCommand(serviceURL, version),
		newWorkspaceUnmapCommand(serviceURL),
		newWorkspaceMoveCommand(serviceURL, version),
		newWorkspaceMappingsCommand(serviceURL, version),
	)
	return command
}

func newWorkspaceListCommand(serviceURL *string, version string) *cobra.Command {
	format := ""
	command := &cobra.Command{
		Use:   "list",
		Short: "List the account's workspaces; * marks this login's",
		Args:  cobra.NoArgs,
		RunE: func(cmd *cobra.Command, _ []string) error {
			if err := checkFormat(format); err != nil {
				return err
			}
			client, err := accountClient(cmd, *serviceURL, version)
			if err != nil {
				return err
			}
			whoami, err := client.Whoami(cmd.Context())
			if err != nil {
				return serviceFailure(cmd, err)
			}
			out := cmd.OutOrStdout()
			if format == "json" {
				return writeJSON(out, struct {
					Workspaces []service.Workspace `json:"workspaces"`
				}{whoami.Workspaces})
			}
			table := tabwriter.NewWriter(out, 0, 0, 2, ' ', 0)
			for _, workspace := range whoami.Workspaces {
				marker := " "
				if workspace.Current {
					marker = "*"
				}
				fmt.Fprintf(table, "%s %s\t%s\t%s\t%s\n", marker, workspace.Name, workspace.Kind, workspace.Role, workspace.ID)
			}
			return table.Flush()
		},
	}
	addFormatFlag(command, &format)
	return command
}

func newWorkspaceUseCommand(serviceURL *string, version string) *cobra.Command {
	format := ""
	command := &cobra.Command{
		Use:   "use <name|id>",
		Short: "Bind this login to another workspace of the account",
		Long: `Bind this login to another workspace of your account, by name or id, so
its checks and ignores run in, and bill, that workspace. The browser's
workspace does not change.

Every agent and script using this login moves with it, so this asks whoever
runs it to confirm, and refuses when stdin is not a terminal. To check in
another workspace once, pass --workspace to that command instead.`,
		Args: cobra.ExactArgs(1),
		RunE: func(cmd *cobra.Command, args []string) error {
			if err := checkFormat(format); err != nil {
				return err
			}
			client, err := accountClient(cmd, *serviceURL, version)
			if err != nil {
				return err
			}
			whoami, err := client.Whoami(cmd.Context())
			if err != nil {
				return serviceFailure(cmd, err)
			}
			workspace, err := findWorkspace(whoami.Workspaces, args[0])
			if err != nil {
				return err
			}
			if !workspace.Current {
				question := fmt.Sprintf("Every agent and script using this login will then check in, and bill, %q. Bind it there?", workspace.Name)
				yes, err := confirmYes(cmd, question)
				if errors.Is(err, errNotATerminal) {
					return fmt.Errorf("workspace use moves every agent using this login, so it must be confirmed at a terminal; to check in %q once, pass --workspace %q to that command", workspace.Name, workspace.Name)
				}
				if err != nil {
					return err
				}
				if !yes {
					return fmt.Errorf("this login still checks in %q", whoami.Workspace.Name)
				}
			}
			if err := client.UseWorkspace(cmd.Context(), workspace.ID); err != nil {
				return serviceFailure(cmd, err)
			}
			forgetWorkspaceNotices()
			markLoginMoved()
			workspace.Current = true
			if format == "json" {
				return writeJSON(cmd.OutOrStdout(), struct {
					Workspace service.Workspace `json:"workspace"`
				}{workspace})
			}
			fmt.Fprintf(cmd.OutOrStdout(), "slopcop: this login now checks in, and bills, %s (%s)\n", workspace.Name, workspace.Kind)
			return nil
		},
	}
	addFormatFlag(command, &format)
	return command
}

// findWorkspace picks a workspace by id, or else by name, ignoring case. Two
// workspaces with the name need the id.
func findWorkspace(workspaces []service.Workspace, wanted string) (service.Workspace, error) {
	wanted = strings.TrimSpace(wanted)
	var named []service.Workspace
	for _, workspace := range workspaces {
		if strings.EqualFold(workspace.ID, wanted) {
			return workspace, nil
		}
		if strings.EqualFold(workspace.Name, wanted) {
			named = append(named, workspace)
		}
	}
	switch len(named) {
	case 1:
		return named[0], nil
	case 0:
		return service.Workspace{}, fmt.Errorf("no workspace of your account is named %q; run 'slopcop workspace list'", wanted)
	default:
		ids := make([]string, len(named))
		for index, workspace := range named {
			ids[index] = workspace.ID
		}
		return service.Workspace{}, fmt.Errorf("%d workspaces are named %q; use the id of one: %s", len(named), wanted, strings.Join(ids, ", "))
	}
}

func newRepoCommand(serviceURL *string, version string) *cobra.Command {
	command := &cobra.Command{
		Use:   "repo",
		Short: "List, enable or disable the workspace's repositories",
		Long: `List the repositories of this login's workspace, or of the one --workspace
names, or enable or disable one.

Repositories are free; checks are paid for by the workspace's plan, and
'slopcop status' says what it has left. A disabled repository is not checked, and keeps its reports,
findings and settings. Only the workspace's owner enables or disables. A check adds a
repository the workspace has never added; 'slopcop enable' turns a disabled
one back on.`,
		Args: cobra.NoArgs,
	}
	workspace := ""
	addWorkspaceFlag(command, true, &workspace)
	command.AddCommand(
		newRepoListCommand(serviceURL, &workspace, version),
		newRepoStateCommand(serviceURL, &workspace, version, true),
		newRepoStateCommand(serviceURL, &workspace, version, false),
	)
	return command
}

// repositoryState is how a repository reads in a listing.
func repositoryState(repository service.Repository) string {
	switch {
	case repository.Active:
		return "active"
	case repository.Enabled:
		// Enabled, but past the workspace's active limit.
		return "enabled, over the limit"
	default:
		return "disabled"
	}
}

func newRepoListCommand(serviceURL, workspace *string, version string) *cobra.Command {
	format := ""
	command := &cobra.Command{
		Use:   "list",
		Short: "List the workspace's repositories and whether each is active",
		Args:  cobra.NoArgs,
		RunE: func(cmd *cobra.Command, _ []string) error {
			if err := checkFormat(format); err != nil {
				return err
			}
			client, err := accountClient(cmd, *serviceURL, version)
			if err != nil {
				return err
			}
			if err := useWorkspace(cmd.Context(), client, chooseWorkspaceAt(*workspace, client.BaseURL, ".")); err != nil {
				return serviceFailure(cmd, err)
			}
			listed, err := client.Repositories(cmd.Context())
			if err != nil {
				return serviceFailure(cmd, err)
			}
			out := cmd.OutOrStdout()
			if format == "json" {
				return writeJSON(out, listed)
			}
			if len(listed.Repositories) == 0 {
				fmt.Fprintln(out, "slopcop: this workspace has no repositories yet; a check in a checkout adds its repository")
				return nil
			}
			table := tabwriter.NewWriter(out, 0, 0, 2, ' ', 0)
			for _, repository := range listed.Repositories {
				fmt.Fprintf(table, "%s\t%s\t%s\t%s\n", repository.FullName, repository.Provider, repositoryState(repository), repository.ID)
			}
			if err := table.Flush(); err != nil {
				return err
			}
			if listed.ActiveRepositoryLimit != nil {
				fmt.Fprintf(out, "%d of %d active.\n", listed.ActiveRepositories, *listed.ActiveRepositoryLimit)
			}
			return nil
		},
	}
	addFormatFlag(command, &format)
	return command
}

func newRepoStateCommand(serviceURL, workspace *string, version string, enable bool) *cobra.Command {
	format := ""
	use, short := "disable", "Disable repositories: they are not checked"
	if enable {
		use, short = "enable", "Enable repositories, within the workspace's active limit"
	}
	command := &cobra.Command{
		Use:   use + " <owner/name|id>...",
		Short: short,
		Long: short + `.

Name one repository or several. The service cannot tell a person from an agent
using the same login, so this asks whoever runs it one y/N question that names
the repositories and the workspace, and refuses when stdin is not a terminal.
A name that matches no repository is reported and the rest are still asked
about. Each repository is then changed in turn: one that fails is reported,
and the rest are still changed. With several, --format json writes a list.`,
		Args: cobra.MinimumNArgs(1),
		RunE: func(cmd *cobra.Command, args []string) error {
			if err := checkFormat(format); err != nil {
				return err
			}
			client, err := accountClient(cmd, *serviceURL, version)
			if err != nil {
				return err
			}
			if err := useWorkspace(cmd.Context(), client, chooseWorkspaceAt(*workspace, client.BaseURL, ".")); err != nil {
				return serviceFailure(cmd, err)
			}
			listed, err := client.Repositories(cmd.Context())
			if err != nil {
				return serviceFailure(cmd, err)
			}
			repositories, unmatched := findRepositories(listed.Repositories, args)
			if len(repositories) == 0 && len(unmatched) == 1 {
				return unmatched[0]
			}
			for _, err := range unmatched {
				fmt.Fprintf(cmd.ErrOrStderr(), "slopcop: %v\n", err)
			}
			if len(repositories) == 0 {
				return silentExit{service.ExitIncomplete}
			}
			if err := confirmRepoState(cmd, listed.Repositories, repositories, repoWorkspaceName(cmd, client, listed.WorkspaceID), enable); err != nil {
				return err
			}
			err = setRepositoryStates(cmd, client, listed.Repositories, repositories, enable, format, len(args) > 1)
			if err == nil && len(unmatched) > 0 {
				return silentExit{service.ExitIncomplete}
			}
			return err
		},
	}
	addFormatFlag(command, &format)
	return command
}

// findRepositories picks each repository named, once, in the order named,
// and says why each name that matches none, or more than one, was left out.
func findRepositories(repositories []service.Repository, wanted []string) ([]service.Repository, []error) {
	var found []service.Repository
	var unmatched []error
	seen := map[string]bool{}
	for _, name := range wanted {
		repository, err := findRepository(repositories, name)
		if err != nil {
			unmatched = append(unmatched, err)
			continue
		}
		if !seen[repository.ID] {
			seen[repository.ID] = true
			found = append(found, repository)
		}
	}
	return found, unmatched
}

// repoWorkspaceName is the quoted name of the workspace a repository listing
// came from, for the question; its id when the name cannot be read, so the
// person can still tell which workspace changes.
func repoWorkspaceName(cmd *cobra.Command, client *service.Client, workspaceID string) string {
	if whoami, err := client.Whoami(cmd.Context()); err == nil {
		for _, workspace := range whoami.Workspaces {
			if strings.EqualFold(workspace.ID, workspaceID) && workspace.Name != "" {
				return workspaceName(workspace.Name, true)
			}
		}
	}
	if workspaceID != "" {
		return "workspace " + workspaceID
	}
	return workspaceName("", false)
}

// repositoryLabel is a repository's owner/name for the question, with its
// provider and id when another repository of the listing has the same name.
func repositoryLabel(listed []service.Repository, repository service.Repository) string {
	for _, other := range listed {
		if other.ID != repository.ID && strings.EqualFold(other.FullName, repository.FullName) {
			return fmt.Sprintf("%s (%s %s)", repository.FullName, repository.Provider, repository.ID)
		}
	}
	return repository.FullName
}

// confirmRepoState asks the person at the terminal, once, before 'repo
// enable' or 'repo disable' changes the repositories named. Agents and CI run
// with the person's own login, so changing what the workspace checks stays a
// step the person takes.
func confirmRepoState(cmd *cobra.Command, listed, repositories []service.Repository, workspace string, enable bool) error {
	action, after := "Disable", "will not be checked there"
	if enable {
		action, after = "Enable", "will be checked there, within its active limit"
	}
	var question string
	if len(repositories) == 1 {
		question = fmt.Sprintf("%s %s in %s? It %s.", action, repositoryLabel(listed, repositories[0]), workspace, after)
	} else {
		names := make([]string, len(repositories))
		for index, repository := range repositories {
			names[index] = "  " + repositoryLabel(listed, repository)
		}
		question = fmt.Sprintf("%s these %d repositories in %s? They %s.\n%s\n%s all %d?",
			action, len(repositories), workspace, after, strings.Join(names, "\n"), action, len(repositories))
	}
	yes, err := confirmYes(cmd, question)
	if errors.Is(err, errNotATerminal) {
		return fmt.Errorf("repo %s must be confirmed at a terminal; run it yourself, or change it on the Repositories page in SlopCop", strings.ToLower(action))
	}
	if err != nil {
		return err
	}
	if !yes {
		return errors.New("nothing was changed")
	}
	return nil
}

// setRepositoryStates changes each repository in turn and reports each. A
// failure is reported and the rest are still changed, except when the login
// may not change any of the workspace's repositories. Any failure makes the
// command fail once all are done.
func setRepositoryStates(cmd *cobra.Command, client *service.Client, listed, repositories []service.Repository, enable bool, format string, several bool) error {
	done, action := "disabled", "disable"
	if enable {
		done, action = "enabled", "enable"
	}
	out, stderr := cmd.OutOrStdout(), cmd.ErrOrStderr()
	states := []service.RepositoryState{}
	failed := false
	for index, repository := range repositories {
		state, err := client.SetRepositoryEnabled(cmd.Context(), repository.ID, enable)
		if err != nil {
			failed = true
			if several {
				fmt.Fprintf(stderr, "slopcop: could not %s %s:\n", action, repositoryLabel(listed, repository))
			}
			var serviceError *service.Error
			if !errors.As(err, &serviceError) {
				fmt.Fprintf(stderr, "slopcop: %v\n", err)
				continue
			}
			fmt.Fprintln(stderr, remedyText(serviceError))
			if serviceError.Body.Code == "owner_required" && index+1 < len(repositories) {
				rest := make([]string, 0, len(repositories)-index-1)
				for _, skipped := range repositories[index+1:] {
					rest = append(rest, repositoryLabel(listed, skipped))
				}
				fmt.Fprintf(stderr, "slopcop: did not try %s\n", strings.Join(rest, ", "))
				break
			}
			continue
		}
		if state.FullName == "" {
			state.FullName = repository.FullName
		}
		states = append(states, state)
		if format == "json" {
			continue
		}
		suffix := ""
		if state.Enabled && !state.Active {
			suffix = ", but it is past the workspace's active limit"
		}
		fmt.Fprintf(out, "slopcop: %s %s%s\n", done, repositoryLabel(listed, repository), suffix)
	}
	if format == "json" {
		var err error
		switch {
		case several:
			err = writeJSON(out, states)
		case len(states) == 1:
			err = writeJSON(out, states[0])
		}
		if err != nil {
			return err
		}
	}
	if failed {
		return silentExit{service.ExitIncomplete}
	}
	return nil
}

// findRepository picks a repository by id, or else by owner/name, ignoring
// case. The same name with two providers needs the id.
func findRepository(repositories []service.Repository, wanted string) (service.Repository, error) {
	wanted = strings.TrimSpace(wanted)
	var named []service.Repository
	for _, repository := range repositories {
		if strings.EqualFold(repository.ID, wanted) {
			return repository, nil
		}
		if strings.EqualFold(repository.FullName, wanted) {
			named = append(named, repository)
		}
	}
	switch len(named) {
	case 1:
		return named[0], nil
	case 0:
		return service.Repository{}, fmt.Errorf("this workspace has no repository %q; run 'slopcop repo list'", wanted)
	default:
		choices := make([]string, len(named))
		for index, repository := range named {
			choices[index] = repository.Provider + " " + repository.ID
		}
		return service.Repository{}, fmt.Errorf("%d repositories are named %q; use the id of one: %s", len(named), wanted, strings.Join(choices, ", "))
	}
}

// confirmInput is where a confirmation is read from: stdin, and only when
// it is a terminal. A pipe, a file, or the null device, which an agent's
// shell often gives its commands, is not one, so nothing is asked there. A
// variable so tests can stand in.
var confirmInput = func(cmd *cobra.Command) (io.Reader, bool) {
	file, ok := cmd.InOrStdin().(*os.File)
	if !ok || !term.IsTerminal(int(file.Fd())) {
		return nil, false
	}
	return file, true
}
