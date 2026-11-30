package cli

import (
	"context"
	"errors"
	"fmt"
	"strings"

	"github.com/spf13/cobra"

	"github.com/BrokkAi/slopcop/internal/service"
)

func newWorkspaceMoveCommand(serviceURL *string, version string) *cobra.Command {
	root := ""
	command := &cobra.Command{
		Use:   "move <name|id>",
		Short: "Check this checkout's repository's pull requests in one workspace of the account",
		Long: `Make the workspace named the one that checks, and pays for, the pull requests
of this checkout's GitHub repository, then offer to map the checkout there
too, as 'slopcop workspace map' does, so local checks give the same answer.

Each workspace has its own Check pull requests setting for a repository, and
the first workspace to turn it on checks the pull requests. So this turns the
setting on in the workspace named, then off in every other workspace of your
account that has it on. The pull requests stay checked throughout: the
workspace that checked them keeps doing so until its setting goes off.

The repository must already be added to the workspace named, and active
there ('slopcop enable -w <name>'). It turns the setting on there even when
it is on already, so the service checks that workspace can deliver the pull
requests before any other workspace's setting goes off. Turning the setting on or off takes a manager or owner of
each workspace it changes. A workspace your account is not in can only be
changed by its own managers, so if it turned the setting on first, it still
checks the pull requests afterwards; this says so. It exits 2 when the move is not
finished: another workspace still checks the pull requests, or still has the
setting on, or could not be asked.

It decides which workspace pays, so it asks whoever runs it to confirm, and
refuses when stdin is not a terminal.`,
		Args: cobra.ExactArgs(1),
		RunE: func(cmd *cobra.Command, args []string) error {
			return runWorkspaceMove(cmd, *serviceURL, version, root, args[0])
		},
	}
	command.Flags().StringVar(&root, "root", ".", "repository path")
	return command
}

func runWorkspaceMove(cmd *cobra.Command, serviceFlag, version, root, wanted string) error {
	repoURL, err := rootRepoURL(root)
	if err != nil {
		return err
	}
	name := repositoryName(repoURL)
	if localRepository(repoURL).Provider != "github" {
		return fmt.Errorf("SlopCop checks pull requests on GitHub only, and %s is not on github.com", name)
	}
	client, err := accountClient(cmd, serviceFlag, version)
	if err != nil {
		return err
	}
	ctx := cmd.Context()
	whoami, err := client.Whoami(ctx)
	if err != nil {
		return serviceFailure(cmd, err)
	}
	target, err := findWorkspace(whoami.Workspaces, wanted)
	if err != nil {
		return err
	}
	plan, err := planMove(ctx, client, whoami.Workspaces, repoURL, target)
	if err != nil {
		return serviceFailure(cmd, err)
	}
	out, stderr := cmd.OutOrStdout(), cmd.ErrOrStderr()
	for _, unasked := range plan.unasked {
		fmt.Fprintf(stderr, "slopcop: could not ask %q whether it has Check pull requests on for %s, so this cannot turn it off there: %s\n", unasked.Workspace.Name, name, failureText(unasked.Err))
	}
	if plan.done() {
		fmt.Fprintf(out, "slopcop: pull requests of %s are already checked in %q\n", name, target.Name)
		if len(plan.unasked) > 0 {
			return silentExit{service.ExitIncomplete}
		}
		return offerMapping(cmd, client.BaseURL, repoURL, target)
	}

	question := fmt.Sprintf("Pull requests of %s will then be checked in, and billed to, %q", name, target.Name)
	if len(plan.sources) > 0 {
		question += fmt.Sprintf(", and Check pull requests goes off in %s", joinWorkspaceNames(plan.sourceWorkspaces()))
	}
	yes, err := confirmYes(cmd, question+". Move them?")
	if errors.Is(err, errNotATerminal) {
		return fmt.Errorf("workspace move decides which workspace checks and pays for %s's pull requests, so it must be confirmed at a terminal", name)
	}
	if err != nil {
		return err
	}
	if !yes {
		return errors.New("nothing was moved")
	}

	winner, failures, err := plan.run(ctx, client)
	if err != nil {
		// Turning the setting on in the target failed, so nothing changed.
		return serviceFailure(cmd, err)
	}
	for _, failure := range failures {
		fmt.Fprintf(stderr, "slopcop: Check pull requests could not be turned off in %q: %s\n", failure.workspace.Name, failureText(failure.err))
	}
	checks := resolvePullRequestChecks(winner, target.ID, whoami.Workspaces)
	if checks == nil || !checks.On || !checks.SameWorkspace {
		fmt.Fprintln(stderr, movedNotWonText(name, target, checks))
		return silentExit{service.ExitIncomplete}
	}
	fmt.Fprintf(out, "slopcop: pull requests of %s are now checked in %q\n", name, target.Name)
	if len(failures) > 0 || len(plan.unasked) > 0 {
		// A workspace whose setting stays on takes over again if the
		// target's goes off, so the move is not finished.
		fmt.Fprintf(stderr, "slopcop: Check pull requests is still on in a workspace named above, so it checks the pull requests of %s again if %q turns its setting off\n", name, target.Name)
		return silentExit{service.ExitIncomplete}
	}
	return offerMapping(cmd, client.BaseURL, repoURL, target)
}

// movePlan is what moving a repository's pull request checks to target
// changes: the setting on in target, and off in sources, the account's other
// workspaces that have it on. unasked are the workspaces the service would
// not list, whose setting is not known.
type movePlan struct {
	target   service.Workspace
	targetID string
	targetOn bool
	// winner is the workspace that checks the pull requests now.
	winner  pullRequestOwner
	sources []workspaceRepository
	unasked []workspaceRepository
}

// planMove lists the repository in every workspace of the account to find
// what moving its pull request checks to target changes.
func planMove(ctx context.Context, client *service.Client, workspaces []service.Workspace, repoURL string, target service.Workspace) (movePlan, error) {
	plan := movePlan{target: target}
	name := repositoryName(repoURL)
	found := false
	for _, asked := range repositoryElsewhere(ctx, client, workspaces, repoURL, "") {
		if !strings.EqualFold(asked.Workspace.ID, target.ID) {
			switch {
			case asked.Err != nil:
				plan.unasked = append(plan.unasked, asked)
			case asked.Repository.PullRequestChecksEnabled != nil && *asked.Repository.PullRequestChecksEnabled:
				plan.sources = append(plan.sources, asked)
			}
			continue
		}
		found = true
		if asked.Err != nil {
			return plan, asked.Err
		}
		if !asked.held() {
			return plan, fmt.Errorf("%s is not added to %q yet; run `slopcop enable -w %q` in the checkout first", name, target.Name, workspaceSelector(workspaces, target))
		}
		if asked.State != statusActive {
			// A repository the workspace does not check gets no pull request
			// checks there either, whatever its setting.
			return plan, fmt.Errorf("%s is %s in %q, so its pull requests would not be checked there; only a person can change which repositories the workspace checks", name, statusText(asked.Repository), target.Name)
		}
		if asked.Repository.PullRequestChecksEnabled == nil {
			return plan, fmt.Errorf("this SlopCop service cannot change Check pull requests from the CLI yet; turn it on in %q and off in the other workspaces in the repository's Settings in the web app", target.Name)
		}
		plan.targetID, plan.targetOn, plan.winner = asked.Repository.ID, *asked.Repository.PullRequestChecksEnabled, asked.PullRequests
	}
	if !found {
		return plan, fmt.Errorf("could not ask %q about %s", target.Name, name)
	}
	return plan, nil
}

// done reports whether target already checks the pull requests and no other
// workspace of the account has the setting on.
func (p movePlan) done() bool {
	return p.targetOn && len(p.sources) == 0 && p.winner.known && p.winner.workspace != nil &&
		strings.EqualFold(p.winner.workspace.WorkspaceID, p.target.ID)
}

func (p movePlan) sourceWorkspaces() []service.Workspace {
	workspaces := make([]service.Workspace, len(p.sources))
	for index, source := range p.sources {
		workspaces[index] = source.Workspace
	}
	return workspaces
}

// moveFailure is a workspace whose setting could not be turned off.
type moveFailure struct {
	workspace service.Workspace
	err       error
}

// run turns the setting on in the target, then off in each source, so the
// pull requests stay checked throughout. It turns it on even when it is on
// already: the service then checks again that the target can deliver the
// pull requests, and keeps the time it was first turned on, so the target
// does not lose its place. err is set only when turning it on failed, which
// leaves everything as it was. winner is the workspace that checks the pull
// requests after the last change that went through.
func (p movePlan) run(ctx context.Context, client *service.Client) (winner pullRequestOwner, failures []moveFailure, err error) {
	winner = p.winner
	other := *client
	other.WorkspaceRefusal = nil
	other.Workspace = p.target.ID
	setting, err := other.SetPullRequestChecks(ctx, p.targetID, true)
	if err != nil {
		return winner, nil, err
	}
	winner.workspace, winner.known = setting.PullRequestCheckWorkspace()
	for _, source := range p.sources {
		other.Workspace = source.Workspace.ID
		setting, err := other.SetPullRequestChecks(ctx, source.Repository.ID, false)
		if err != nil {
			failures = append(failures, moveFailure{workspace: source.Workspace, err: err})
			continue
		}
		winner.workspace, winner.known = setting.PullRequestCheckWorkspace()
	}
	return winner, failures, nil
}

// failureText is a failed change's message and remedy on one line.
func failureText(err error) string {
	var serviceError *service.Error
	if errors.As(err, &serviceError) {
		return strings.ReplaceAll(serviceError.RemedyText(), "\n", " ")
	}
	return err.Error()
}

// movedNotWonText says that the setting is on in target but that target does
// not check the pull requests, and why.
func movedNotWonText(name string, target service.Workspace, checks *statusPullRequestChecks) string {
	prefix := fmt.Sprintf("slopcop: Check pull requests is on in %q, but ", target.Name)
	switch {
	case checks == nil:
		return prefix + fmt.Sprintf("the service did not say which workspace checks the pull requests of %s; `slopcop status` names it", name)
	case !checks.On:
		return prefix + fmt.Sprintf("no workspace checks the pull requests of %s yet; `slopcop status` says why", name)
	case checks.Member:
		return prefix + fmt.Sprintf("pull requests of %s are still checked in %s, which turned it on first; a manager of that workspace can turn it off there", name, checks.workspaceText())
	default:
		return prefix + fmt.Sprintf("pull requests of %s are still checked in %s, which turned it on first; only that workspace's managers can turn it off", name, checks.workspaceText())
	}
}
