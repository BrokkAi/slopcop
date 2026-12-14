package cli

import (
	"context"
	"errors"
	"fmt"
	"io"
	"os"
	"os/exec"
	"strings"
	"sync"
	"time"

	"github.com/spf13/cobra"

	"github.com/BrokkAi/slopcop/internal/config"
	"github.com/BrokkAi/slopcop/internal/service"
	"github.com/BrokkAi/slopcop/internal/update"
)

// updateWait bounds the download of a newer release after a command.
const updateWait = 2 * time.Minute

// updaters collects the notifiers of one command run, so execute can let
// each update the binary once the command's own work is done.
type updaters struct {
	mu   sync.Mutex
	list []*update.Notifier
}

type updatersKey struct{}

func withUpdaters(ctx context.Context) (context.Context, *updaters) {
	collected := &updaters{}
	return context.WithValue(ctx, updatersKey{}, collected), collected
}

// finish updates the binary when a notifier heard of a newer release. An
// interrupted command updates nothing.
func (u *updaters) finish(ctx context.Context) {
	if ctx.Err() != nil {
		return
	}
	ctx, cancel := context.WithTimeout(ctx, updateWait)
	defer cancel()
	u.mu.Lock()
	defer u.mu.Unlock()
	for _, notifier := range u.list {
		notifier.Finish(ctx)
	}
}

// noticeUpdates has client act when the service reports a release newer than
// this one: a binary slopcop manages replaces itself once the command is
// done, and any other says on stderr, at most once a day, how to upgrade.
// Stdout stays the report.
func noticeUpdates(cmd *cobra.Command, client *service.Client, version string) {
	// Without a stamp path the notice still prints, once per process.
	stamp, _ := config.NoticePath()
	notifier := update.New(cmd.ErrOrStderr(), version, stamp)
	client.LatestVersion = notifier.Notify
	if notifier == nil || cmd.Context() == nil {
		return
	}
	if collected, ok := cmd.Context().Value(updatersKey{}).(*updaters); ok {
		collected.mu.Lock()
		collected.list = append(collected.list, notifier)
		collected.mu.Unlock()
	}
}

// updateAvailable is the exit code of `slopcop update --check` when a newer
// release is out: distinct from 0 (up to date) and 2 (the check failed).
const updateAvailable = 1

func newUpdateCommand(version string) *cobra.Command {
	var check bool
	command := &cobra.Command{
		Use:   "update",
		Short: "Update slopcop to the latest release",
		Long: `Update slopcop to the latest release.

A slopcop installed by the install script replaces its own binary, after
checking the download against the release's checksums. It also does this by
itself after a command when the service reports a newer release, and when a
check stops at a config key a newer release may have added, unless
$` + update.AutoDisableEnv + ` or $CI is set.

A slopcop installed through npm, pipx, uv or pip is upgraded by running that
tool, with its output shown as it goes: npm install --global, pipx upgrade,
uv tool upgrade, or the owning Python's -m pip install --upgrade. When the
tool fails, the command exits non-zero and names the command to run by hand,
for example with sudo; when npm or PyPI does not have the release yet, it
says so instead. When that tool would install somewhere other than
where this slopcop lives (a pip --target folder or $PYTHONPATH copy, or a
pipx home or uv tool directory other than the one configured), it is not
run: the command exits non-zero and names the one that upgrades this copy.
A slopcop added to another pipx or uv tool's environment is upgraded without
that tool, or the command that does so is named.
An npx run always fetches the latest release, so it has nothing to update.

Either way the agent skills slopcop init installed are then brought to the
release that is now installed: changed skills are updated, and a skill the
release adds is installed next to them. A machine with none of the skills
gets none. When slopcop is already up to date, update does only this.

With --check it only reports and never installs: it exits 0 when up to date,
1 when a newer release is available, and 2 when the latest release could not
be read or this is not a release build.`,
		Args: cobra.NoArgs,
		RunE: func(cmd *cobra.Command, _ []string) error {
			executable, err := update.Executable()
			if err != nil {
				return err
			}
			return runUpdate(cmd.Context(), cmd.OutOrStdout(), cmd.ErrOrStderr(), version, check, updateSource{
				executable: executable,
				latest:     update.Latest,
				apply:      update.Apply,
				run:        runProgram,
				// As in a check run here, the copies this checkout tracks are
				// left alone.
				syncSkills: func(out, errOut io.Writer) { syncSkillAndReport(out, errOut, skillRepoRoot("."), version) },
			})
		},
	}
	command.Flags().BoolVar(&check, "check", false, "only report whether a newer release is available: exit 0 when up to date, 1 when one is, 2 on failure or a non-release build; never install")
	return command
}

// updateSource is what runUpdate reads and changes, so a test can stand in
// for the running binary, the release server and the package manager.
type updateSource struct {
	executable string
	latest     func(ctx context.Context) (string, error)
	apply      func(ctx context.Context, tag, executable string) error
	run        programRunner
	// syncSkills brings the installed skills to this binary's, when this
	// binary is already the latest release. Nil syncs nothing.
	syncSkills func(out, errOut io.Writer)
}

func runUpdate(ctx context.Context, out, errOut io.Writer, version string, check bool, source updateSource) error {
	if !update.IsRelease(version) {
		if check {
			// Not up to date and not behind: a script must not read it as either.
			return fmt.Errorf("%s is not a release build, so it cannot be compared with the latest release", version)
		}
		fmt.Fprintf(out, "slopcop: %s is not a release build, so it is left as it is\n", version)
		return nil
	}
	channel := update.ChannelOf(source.executable)
	if channel == update.NPX && !check {
		// --check still compares, since an npx run can name an older release.
		fmt.Fprintln(out, "slopcop: npx @brokkai/slopcop@latest always runs the latest release, so there is nothing to update")
		// The installed skills may still be an earlier release's.
		if source.syncSkills != nil {
			source.syncSkills(out, errOut)
		}
		return nil
	}
	selfManaged := update.SelfManaged(source.executable)
	upgrade := upgradeWith(source.executable)
	lookup, cancel := context.WithTimeout(ctx, updateWait)
	defer cancel()
	latest, err := source.latest(lookup)
	if err != nil {
		if !selfManaged && !check {
			return fmt.Errorf("%w. Upgrade: %s", err, upgrade)
		}
		return err
	}
	if !update.Newer(latest, version) {
		fmt.Fprintf(out, "slopcop: %s is up to date (latest release %s)\n", version, latest)
		// A release that arrived another way, such as by the update after a
		// command or by the package manager run by hand, has not run a check
		// yet, so its skills may not be installed.
		if !check && source.syncSkills != nil {
			source.syncSkills(out, errOut)
		}
		return nil
	}
	// A project's npm dependency is pinned by the project, so changing it is
	// the project's call.
	if check || channel == update.NPMProject || channel == update.Unmanaged && !selfManaged {
		fmt.Fprintf(out, "slopcop: %s → %s available. Upgrade: %s\n", version, latest, upgrade)
		if check {
			return silentExit{updateAvailable}
		}
		return nil
	}
	if channel != update.Unmanaged {
		// A package manager's install can take minutes, and shows its own
		// progress, so it is not held to the download's bound.
		return updateThroughPackageManager(ctx, out, errOut, source.executable, version, latest, source.run)
	}
	if err := source.apply(lookup, latest, source.executable); err != nil {
		return errors.New("updating to " + latest + " failed: " + err.Error())
	}
	fmt.Fprintf(out, "slopcop: updated from %s to %s\n", version, latest)
	syncUpdatedSkills(ctx, out, errOut, source.executable, source.run)
	return nil
}

// upgradeWith names what upgrades the binary at executable: slopcop itself
// when it manages the binary, else the command of the channel that installed
// it.
func upgradeWith(executable string) string {
	if update.SelfManaged(executable) {
		return "slopcop update"
	}
	return update.UpgradeCommand(executable)
}

// syncUpdatedSkills has the slopcop just installed at executable bring the
// installed skills to its own. This binary cannot: it carries the skills of
// the release it was, not of the one it downloaded. A failure costs nothing
// but time, since the new binary's first check syncs them as well.
func syncUpdatedSkills(ctx context.Context, out, errOut io.Writer, executable string, run programRunner) {
	if err := run(ctx, out, errOut, nil, []string{executable, syncSkillsCommandName}); err != nil && ctx.Err() == nil {
		fmt.Fprintf(errOut, "slopcop: the installed skills were not brought up to date (%v); the next slopcop check does that\n", err)
	}
}

// programRunner runs argv to completion, with env added to its environment,
// writing its output to stdout and stderr.
type programRunner func(ctx context.Context, stdout, stderr io.Writer, env, argv []string) error

func runProgram(ctx context.Context, stdout, stderr io.Writer, env, argv []string) error {
	// On Windows npm is npm.cmd, which CreateProcess runs through cmd by
	// itself, with Go quoting each argument.
	command := exec.CommandContext(ctx, argv[0], argv[1:]...)
	command.Stdin = os.Stdin
	command.Stdout = stdout
	command.Stderr = stderr
	if len(env) > 0 {
		command.Env = append(os.Environ(), env...)
	}
	return command.Run()
}

// updateThroughPackageManager upgrades the binary at executable to latest
// with the package manager that installed it, then asks the binary for its
// version to confirm the upgrade reached this install. A failure names the
// command to run by hand, unless the registry does not have latest yet, when
// running it again would fail the same way.
func updateThroughPackageManager(ctx context.Context, out, errOut io.Writer, executable, version, latest string, run programRunner) error {
	argv, err := update.PackageUpgrade(executable, latest)
	if err != nil {
		return err
	}
	command := update.CommandLine(argv)
	fmt.Fprintf(out, "slopcop: updating from %s to %s: %s\n", version, latest, command)
	env, finish, err := update.ReleaseRunning(executable)
	if err != nil {
		return fmt.Errorf("the running slopcop could not be moved out of the package's way (%v). Run it by hand once slopcop has exited: %s", err, command)
	}
	updated := false
	defer func() { finish(updated) }()
	// The tool's errors are shown as they come, and kept to tell why it failed.
	var stderr strings.Builder
	if err := run(ctx, out, io.MultiWriter(errOut, &stderr), env, argv); err != nil {
		if ctx.Err() != nil {
			return ctx.Err()
		}
		if registry := update.MissingFrom(executable, latest, stderr.String()); registry != "" {
			// A mirror the tool is set up to use can lack what the registry has.
			return fmt.Errorf("%s is not on %s yet; try again later. If this machine installs from a mirror, check that the mirror has it", latest, registry)
		}
		return fmt.Errorf("%s failed (%v). Run it by hand, with the permissions it needs: %s", argv[0], err, command)
	}
	var printed strings.Builder
	if err := run(ctx, &printed, io.Discard, nil, []string{executable, "--version"}); err != nil {
		return fmt.Errorf("%s ran, but the updated slopcop at %s did not run (%v). Run it by hand: %s", argv[0], executable, err, command)
	}
	fields := strings.Fields(printed.String())
	installed := ""
	if len(fields) > 0 {
		installed = fields[len(fields)-1]
	}
	if !update.IsRelease(installed) || update.Newer(latest, installed) {
		return fmt.Errorf("%s ran, but the slopcop at %s is %s, not %s; the registry may not have it yet, or the command upgraded another install. Run it by hand: %s", argv[0], executable, strings.TrimSpace(printed.String()), latest, command)
	}
	updated = true
	fmt.Fprintf(out, "slopcop: updated from %s to %s\n", version, installed)
	syncUpdatedSkills(ctx, out, errOut, executable, run)
	return nil
}
