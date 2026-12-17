// Package cli implements the slopcop command surface.
package cli

import (
	"context"
	"errors"
	"fmt"
	"io"
	"os"
	"os/signal"
	"strings"
	"syscall"
	"time"

	"github.com/spf13/cobra"

	"github.com/BrokkAi/slopcop/internal/service"
)

// silentExit ends the process with a specific exit code and no extra message;
// the report or service failure has already been printed.
type silentExit struct{ code int }

func (e silentExit) Error() string { return fmt.Sprintf("exit %d", e.code) }

// Execute runs the CLI and returns the process exit code: 0 clean, 1 a new
// finding at or above the fail-on level, 2 incomplete or failed, 3 still
// running when --timeout ran out, 130 interrupted before the check answered.
func Execute(args []string, version string) int {
	ctx, cancel := context.WithCancelCause(context.Background())
	defer cancel(nil)
	signals := make(chan os.Signal, 1)
	signal.Notify(signals, os.Interrupt, syscall.SIGTERM)
	defer signal.Stop(signals)
	go func() {
		select {
		case received := <-signals:
			// A second signal gets the default behavior and ends the
			// process at once.
			signal.Stop(signals)
			cancel(interrupt{received})
		case <-ctx.Done():
		}
	}()
	return execute(ctx, args, version, os.Stdout, os.Stderr)
}

// interrupt is the cause of a context that a signal canceled.
type interrupt struct{ signal os.Signal }

func (i interrupt) Error() string { return "interrupted by " + i.signal.String() }

// interruptCode is the exit code for a command a signal stopped: the shell's
// 128 plus the signal number, so 130 for Ctrl-C and 143 for SIGTERM.
func interruptCode(ctx context.Context) int {
	var cause interrupt
	if errors.As(context.Cause(ctx), &cause) {
		if number, ok := cause.signal.(syscall.Signal); ok {
			return 128 + int(number)
		}
	}
	return service.ExitInterrupted
}

func execute(ctx context.Context, args []string, version string, stdout, stderr io.Writer) int {
	root := newRoot(version)
	root.SetArgs(args)
	root.SetOut(stdout)
	root.SetErr(stderr)
	ctx, updates := withUpdaters(ctx)
	err := root.ExecuteContext(ctx)
	// The report is written; a newer release replaces the binary now.
	updates.finish(ctx)
	if err == nil {
		return 0
	}
	var exit silentExit
	if errors.As(err, &exit) {
		return exit.code
	}
	var coded codedError
	if errors.As(err, &coded) {
		fmt.Fprintf(stderr, "slopcop: %v\n", coded.err)
		return coded.code
	}
	fmt.Fprintf(stderr, "slopcop: %v\n", err)
	if isUsageError(err) {
		fmt.Fprintln(stderr, "Run 'slopcop --help' for usage.")
	}
	return 2
}

func newRoot(version string) *cobra.Command {
	opts := &checkOptions{}
	serviceURL := ""
	root := &cobra.Command{
		Use:   "slopcop",
		Short: "Check a change with static analysis and local LLM review",
		Long: `SlopCop checks a working-tree change with the hosted static analyzer and local LLM reviewers.
Running slopcop with no subcommand runs the check.`,
		Version:       version,
		Args:          cobra.NoArgs,
		SilenceUsage:  true,
		SilenceErrors: true,
		RunE: func(cmd *cobra.Command, _ []string) error {
			return runCheck(cmd, opts, serviceURL, version)
		},
	}
	root.SetVersionTemplate("slopcop version {{.Version}}\n")
	root.PersistentFlags().StringVar(&serviceURL, "service", "", "SlopCop check service URL (also $SLOPCOP_SERVICE)")
	registerCheckFlags(root, opts)
	root.AddCommand(
		newCheckCommand(opts, &serviceURL, version),
		newAuditCommand(&serviceURL, version),
		newEnableCommand(&serviceURL, version),
		newStatusCommand(&serviceURL, version),
		newHealthCommand(&serviceURL, version),
		newIgnoreCommand(&serviceURL, version),
		newUnignoreCommand(&serviceURL, version),
		newIgnoredCommand(&serviceURL, version),
		newDictionaryCommand(&serviceURL, version),
		newInitCommand(version),
		newSyncSkillsCommand(version),
		newDoctorCommand(&serviceURL, version),
		newGateCommand(),
		newOverrideCommand(&serviceURL, version),
		newReviewCommand(),
		newCommentCommand(&serviceURL, version),
		newHookCommand(&serviceURL, version),
		newLoginCommand(&serviceURL, version),
		newLogoutCommand(&serviceURL, version),
		newServiceCommand(),
		newVersionCommand(version),
		newUpdateCommand(version),
		newUninstallCommand(&serviceURL, version),
		newWhoamiCommand(&serviceURL, version),
		newWorkspaceCommand(&serviceURL, version),
		newRepoCommand(&serviceURL, version),
		newConfigCommand(),
		newReviewAgentCommand(),
	)
	return root
}

func newCheckCommand(opts *checkOptions, serviceURL *string, version string) *cobra.Command {
	command := &cobra.Command{
		Use:   "check",
		Short: "Check the working tree with static analysis and local LLM review",
		Args:  cobra.NoArgs,
		RunE: func(cmd *cobra.Command, _ []string) error {
			return runCheck(cmd, opts, *serviceURL, version)
		},
	}
	registerCheckFlags(command, opts)
	return command
}

type checkOptions struct {
	root             string
	mode             string
	static           bool
	ai               bool
	intent           string
	reviewTimeout    time.Duration
	base             string
	baseExact        string
	policyIDs        []string
	policyPacks      []string
	policyCategories []string
	format           string
	// sarifFile, when set, also writes the report as SARIF to this path.
	sarifFile    string
	failOn       string
	certainty    string
	policies     []string
	noDiscovery  bool
	verbose      bool
	showExisting bool
	timeout      time.Duration
	workspace    string
	// addRepository is accepted and ignored: a check now adds a repository
	// the workspace has never added by itself.
	addRepository bool
	// ifEnabled makes an automatic check skip, rather than refuse, a
	// repository the workspace has disabled or has past its active limit.
	ifEnabled bool
	// include exempts selected paths/globs from the large-data filter.
	include []string
	// enable is set on the first check 'enable' runs, after a person
	// confirmed adding the repository at a terminal.
	enable *enableCheck
}

func registerCheckFlags(command *cobra.Command, opts *checkOptions) {
	flags := command.Flags()
	flags.StringVar(&opts.root, "root", ".", "repository path to check")
	flags.StringVar(&opts.mode, "mode", "", "check mode: both, static, or ai")
	flags.BoolVar(&opts.static, "static", false, "run only the hosted static check")
	flags.BoolVar(&opts.ai, "ai", false, "run only the local LLM review")
	flags.StringVar(&opts.intent, "intent", "", "agent-supplied intent when no user transcript is available")
	flags.DurationVar(&opts.reviewTimeout, "review-timeout", 0, "reviewer timeout (0 uses config or default)")
	flags.StringVar(&opts.base, "base", "", "branch or revision the change started from; the base is its merge base with HEAD (default: merge base with the upstream branch)")
	flags.StringVar(&opts.baseExact, "base-exact", "", "exact base commit or revision, used without taking a merge base")
	flags.StringArrayVar(&opts.policyIDs, "policy-id", nil, "built-in policy ID (repeatable)")
	flags.StringArrayVar(&opts.policyPacks, "policy-pack", nil, "policy pack (repeatable)")
	flags.StringArrayVar(&opts.policyCategories, "policy-category", nil, "policy category (repeatable)")
	flags.StringVar(&opts.format, "format", "human", "report format: human, json, or sarif")
	flags.StringVar(&opts.sarifFile, "sarif-file", "", "also write the report as SARIF to this file, for a code scanning upload")
	flags.StringVar(&opts.failOn, "fail-on", "", "exit 1 when a new finding is at or above this level: never, finding, note, warning, or error (default: the repository's [check] fail_on, else finding)")
	flags.StringVar(&opts.certainty, "certainty", certaintyDefinite, "which findings to report and fail on: definite (proven at their location) or all (also possible and heuristic ones)")
	flags.BoolVar(&opts.showExisting, "show-existing", false, "also list the findings that were already in the code (they never fail the check)")
	// The service stopped listing findings outside the changed lines; it
	// counts them in summary.existingFindings, which every format prints.
	// The flag stays, hidden, so scripts that pass it keep working. Cobra's
	// own deprecation notice goes to stdout, where it would break --format
	// json, so runCheck says it on stderr instead.
	_ = flags.MarkHidden("show-existing")
	flags.StringArrayVar(&opts.policies, "policy", nil, "repository-relative .rqlp policy file to evaluate (repeatable)")
	flags.BoolVar(&opts.noDiscovery, "no-policy-discovery", false, "do not include .slopcop/policies rules automatically")
	flags.BoolVar(&opts.verbose, "verbose", false, "print a summary of the request, not the patch, to stderr")
	flags.StringArrayVar(&opts.include, "include", nil, "repository-relative path or glob to check even above the 500,000-byte data-file limit, or though .bifrostignore or [check] exclude keeps it out of checks, or an uncommitted file that looks like it holds credentials (.env, *.pem, id_rsa) is left out; the hosted check reads it as a gitignore line, as [check] exclude is written (repeatable, at most 64)")
	flags.DurationVar(&opts.timeout, "timeout", 10*time.Minute, "how long to wait for the result; a check still running then exits 3")
	addWorkspaceFlag(command, false, &opts.workspace)
	// A check adds a repository the workspace has never added by itself, so
	// --add-repository is no longer needed. It stays, hidden, so scripts and
	// older skills that pass it keep working.
	flags.BoolVar(&opts.addRepository, "add-repository", false, "no longer needed: a check adds a repository the workspace has never added")
	_ = flags.MarkHidden("add-repository")
	flags.BoolVar(&opts.ifEnabled, "if-enabled", false, "skip a repository the workspace has disabled or has past its active limit, exiting 0 without sending a check; one it has never added is added")
}

func newVersionCommand(version string) *cobra.Command {
	return &cobra.Command{
		Use:   "version",
		Short: "Print the version",
		Args:  cobra.NoArgs,
		Run: func(cmd *cobra.Command, _ []string) {
			fmt.Fprintf(cmd.OutOrStdout(), "slopcop version %s\n", version)
		},
	}
}

func isUsageError(err error) bool {
	message := err.Error()
	return strings.Contains(message, "unknown flag") ||
		strings.Contains(message, "unknown shorthand flag") ||
		strings.Contains(message, "unknown command") ||
		strings.Contains(message, "unknown agent") ||
		strings.Contains(message, "invalid argument")
}
