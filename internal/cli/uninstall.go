package cli

import (
	"context"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"os"
	"path/filepath"
	"runtime"
	"strings"

	"github.com/spf13/cobra"

	"github.com/BrokkAi/slopcop/internal/config"
	agenthooks "github.com/BrokkAi/slopcop/internal/hooks"
	"github.com/BrokkAi/slopcop/internal/update"
)

// installerPathBlock is what install.sh appends to a shell profile to put
// dir on PATH, formatted with dir. Uninstall removes exactly this text.
const installerPathBlock = "\n# Added by slopcop installer\nexport PATH=\"%s:$PATH\"\n"

// uninstallOptions are the flags of `slopcop uninstall`.
type uninstallOptions struct {
	yes, dryRun, keepBinary, keepConfig bool
}

// uninstallSource is what runUninstall reads and changes outside the user's
// home, so a test can stand in for the running binary and the package
// manager.
type uninstallSource struct {
	executable string
	run        programRunner
	// removeBinary deletes a binary no package manager owns, and names where
	// it went when it could only be moved aside.
	removeBinary func(executable string) (string, error)
	// profiles are the shell profiles install.sh may have added a PATH line
	// to.
	profiles []string
}

// uninstallPlan is everything uninstall would remove, found by reading files
// only.
type uninstallPlan struct {
	// hooks names, by title, the harnesses whose settings hold a SlopCop
	// handler.
	hooks []string
	// legacyRepo is the checkout uninstall runs in, when it holds, or may
	// hold, hooks from the releases that installed per repository.
	legacyRepo  string
	legacyFiles []string
	// legacyUnreadable are settings files in legacyRepo that cannot be read,
	// so they may hold such a hook. The cleanup tries them and names what is
	// wrong.
	legacyUnreadable []string
	// skills are the skill folders slopcop wrote and nobody has edited.
	skills []string
	// editedSkills hold local edits, so they stay.
	editedSkills []string
	// trackedSkills are in a Git repository that tracks them, such as a home
	// directory kept in Git, so they stay too.
	trackedSkills []string
	// linkedSkills are symbolic links someone made to a skill folder, so
	// they stay.
	linkedSkills []string
	// sortedSkills maps each skill folder planned, symlinks resolved, to
	// whether it stays.
	sortedSkills map[string]bool
	// skillRecords are the files that record which skills a directory was
	// offered.
	skillRecords []string
	// configDir and cacheDir are SlopCop's own folders, when they exist.
	configDir, cacheDir string
	// skillBackups holds copies of skills with local edits that updates
	// replaced. It may be the only copy of those edits, so it stays.
	skillBackups string
	// logins are the services with a stored credential, revoked first.
	logins []string
	// cfg is the configuration the logins come from.
	cfg config.Config
	// configErr says the configuration could not be read, so nothing can be
	// revoked.
	configErr error
	binary    binaryPlan
}

// binaryPlan is what uninstall does about the running binary.
type binaryPlan struct {
	executable string
	// argv is the package manager's uninstall command.
	argv []string
	// remove says the binary is deleted directly: the install script's, or
	// one put in place by hand.
	remove bool
	// pathDir is the folder install.sh put on PATH, when it holds nothing
	// but this binary, so the PATH line it added goes too.
	pathDir      string
	pathProfiles []string
	// skip says why the binary stays, when it does.
	skip string
	// problem says why it cannot be removed here, and how to by hand. It
	// makes the command fail once everything else is done.
	problem error
}

func newUninstallCommand(serviceURL *string, version string) *cobra.Command {
	var opts uninstallOptions
	command := &cobra.Command{
		Use:   "uninstall",
		Short: "Remove SlopCop's hooks, skills, configuration and binary",
		Long: `Remove what SlopCop put on this machine, in this order:

  1. the Stop hooks and push gates slopcop init installed in each agent
     harness, and any hooks an earlier release wrote into this checkout
  2. the agent skills slopcop init installed. A skill with local edits stays,
     and uninstall names it
  3. the stored logins, each revoked on its service first, and SlopCop's
     configuration and cache folders
  4. the slopcop binary, through the tool that installed it: npm uninstall
     --global, pipx uninstall, uv tool uninstall, or the owning Python's -m pip
     uninstall. From another pipx tool's environment it is uninjected; from
     another uv tool's, the command to run is named. A binary from the install script is deleted, and the PATH line
     the script added to your shell profile goes too when its folder is left
     empty. An npx copy is npm's cache, a project's npm dependency is the
     project's to remove, and a build that is not a release is yours, so
     those stay.

Uninstall lists what it will remove and asks before it starts. Without a
terminal it needs --yes. --dry-run only lists. --keep-config keeps the logins
and configuration, and --keep-binary keeps the binary, for a reinstall.

Repositories on slopcop.com, and SlopCop's checks on pull requests, are not
touched: remove those from the website.`,
		Args: cobra.NoArgs,
		RunE: func(cmd *cobra.Command, _ []string) error {
			executable, err := update.Executable()
			if err != nil && !opts.keepBinary {
				return err
			}
			home, _ := os.UserHomeDir()
			var profiles []string
			if home != "" {
				for _, name := range []string{".bashrc", ".zshrc", ".profile"} {
					profiles = append(profiles, filepath.Join(home, name))
				}
			}
			return runUninstall(cmd, opts, *serviceURL, version, uninstallSource{
				executable:   executable,
				run:          runProgram,
				removeBinary: update.RemoveBinary,
				profiles:     profiles,
			})
		},
	}
	command.Flags().BoolVarP(&opts.yes, "yes", "y", false, "do not ask before removing")
	command.Flags().BoolVar(&opts.dryRun, "dry-run", false, "list what would be removed, and remove nothing")
	command.Flags().BoolVar(&opts.keepBinary, "keep-binary", false, "leave the slopcop binary installed")
	command.Flags().BoolVar(&opts.keepConfig, "keep-config", false, "leave the logins, configuration and cache in place")
	command.MarkFlagsMutuallyExclusive("yes", "dry-run")
	return command
}

func runUninstall(cmd *cobra.Command, opts uninstallOptions, serviceURL, version string, source uninstallSource) error {
	out := cmd.OutOrStdout()
	plan, err := planUninstall(opts, source, version)
	if err != nil {
		return err
	}
	if !plan.describe(out) {
		fmt.Fprintln(out, "slopcop: nothing of SlopCop's is installed here")
		return plan.binary.problem
	}
	if opts.dryRun {
		return nil
	}
	if !opts.yes {
		yes, err := confirmYes(cmd, "Remove these?")
		if errors.Is(err, errNotATerminal) {
			return errors.New("uninstall asks before it removes anything, and stdin is not a terminal: run it with --yes, or --dry-run to only list")
		}
		if err != nil {
			return err
		}
		if !yes {
			fmt.Fprintln(out, "slopcop: nothing removed")
			return nil
		}
	}
	return plan.apply(cmd.Context(), out, cmd.ErrOrStderr(), serviceURL, version, source)
}

// planUninstall finds what uninstall would remove. It only reads.
func planUninstall(opts uninstallOptions, source uninstallSource, version string) (uninstallPlan, error) {
	var plan uninstallPlan
	for _, name := range agenthooks.Holding() {
		plan.hooks = append(plan.hooks, harnessTitles[name])
	}
	if repo := legacyRepoRoot(""); repo != "" {
		plan.legacyFiles, plan.legacyUnreadable = agenthooks.LegacyRepositoryHooks(repo, func(path string) bool { return gitTracked(repo, path) })
		if len(plan.legacyFiles)+len(plan.legacyUnreadable) > 0 {
			plan.legacyRepo = repo
		}
		// A legacy skill is sorted like a user-level one: edited, it stays.
		for _, dir := range legacyRepositorySkills(repo) {
			if _, err := plan.sortSkill(dir); err != nil {
				return plan, err
			}
		}
	}
	if err := plan.findSkills(); err != nil {
		return plan, err
	}
	if !opts.keepConfig {
		if path, err := config.Path(); err == nil && isDirectory(filepath.Dir(path)) {
			plan.configDir = filepath.Dir(path)
		}
		if backups, err := config.SkillBackupDir(); err == nil && plan.configDir != "" {
			if entries, err := os.ReadDir(backups); err == nil && len(entries) > 0 {
				plan.skillBackups = backups
			}
		}
		if cache, err := os.UserCacheDir(); err == nil && isDirectory(filepath.Join(cache, "slopcop")) {
			plan.cacheDir = filepath.Join(cache, "slopcop")
		}
		plan.cfg, plan.configErr = config.Load()
		if plan.configErr == nil {
			plan.logins = plan.cfg.SignedIn()
		}
	}
	if opts.keepBinary {
		plan.binary.skip = "--keep-binary"
	} else {
		plan.binary = planBinary(source, version)
	}
	return plan, nil
}

// findSkills sorts the bundled skills in each user-level skills directory
// into those slopcop wrote, which go, and those with local edits, which stay.
func (plan *uninstallPlan) findSkills() error {
	roots, err := skillRoots()
	if err != nil {
		return err
	}
	for _, root := range roots {
		kept := false
		for _, name := range bundledSkillNames {
			dir := filepath.Join(root.dir, name)
			if _, err := os.Stat(filepath.Join(dir, skillFileName)); errors.Is(err, fs.ErrNotExist) {
				continue
			} else if err != nil {
				return fmt.Errorf("stat %s: %w", dir, err)
			}
			stays, err := plan.sortSkill(dir)
			if err != nil {
				return err
			}
			kept = kept || stays
		}
		// While a skill stays, the record keeps the others removed: without
		// it, the next sync would take them for new and reinstall them
		// beside it.
		record := filepath.Join(root.dir, skillRecordName)
		if _, err := os.Lstat(record); err == nil && !kept {
			plan.skillRecords = append(plan.skillRecords, record)
		}
	}
	return nil
}

// sortSkill plans the skill in dir, and reports whether it stays. It goes
// when slopcop wrote it as it is. It stays when it has local edits, when it
// is a link someone made, or when a Git repository tracks it, as a skill
// sync leaves it. A folder already planned, as when the checkout uninstall
// runs in is the home directory, is planned once.
func (plan *uninstallPlan) sortSkill(dir string) (stays bool, err error) {
	real, err := filepath.EvalSymlinks(dir)
	if err != nil {
		return false, err
	}
	if prior, seen := plan.sortedSkills[real]; seen {
		return prior, nil
	}
	if plan.sortedSkills == nil {
		plan.sortedSkills = map[string]bool{}
	}
	defer func() {
		if err == nil {
			plan.sortedSkills[real] = stays
		}
	}()
	if info, err := os.Lstat(dir); err == nil && info.Mode()&fs.ModeSymlink != 0 {
		plan.linkedSkills = append(plan.linkedSkills, dir)
		return true, nil
	}
	// Git names its checkout with symlinks resolved, as when ~/.claude
	// links into a dotfiles repository, so the resolved folder is asked.
	if trackedByCheckout(legacyRepoRoot(real), real) {
		plan.trackedSkills = append(plan.trackedSkills, dir)
		return true, nil
	}
	present, err := readSkillDir(dir)
	if err != nil {
		return false, err
	}
	stamp, stamped := readSkillStamp(dir)
	if _, edited := skillOrigin(present, stamp, stamped); edited {
		plan.editedSkills = append(plan.editedSkills, dir)
		return true, nil
	}
	plan.skills = append(plan.skills, dir)
	return false, nil
}

// planBinary decides how the running binary of version is removed.
func planBinary(source uninstallSource, version string) binaryPlan {
	executable := source.executable
	switch update.ChannelOf(executable) {
	case update.NPX:
		return binaryPlan{skip: "it is a copy in npx's cache, which npm clears by itself"}
	case update.Unmanaged:
		if !update.SelfManaged(executable) || !update.IsRelease(version) {
			// A build of one's own, such as a go install: not ours to delete.
			return binaryPlan{skip: "it is not a released slopcop binary, so it stays where you put it"}
		}
		plan := binaryPlan{executable: executable, remove: true}
		if runtime.GOOS != "windows" && onlyFileIn(executable) {
			dir := filepath.Dir(executable)
			for _, profile := range source.profiles {
				data, err := os.ReadFile(profile)
				if err == nil && strings.Contains(string(data), fmt.Sprintf(installerPathBlock, dir)) {
					plan.pathProfiles = append(plan.pathProfiles, profile)
				}
			}
			if len(plan.pathProfiles) > 0 {
				plan.pathDir = dir
			}
		}
		return plan
	default:
		argv, err := update.PackageUninstall(executable)
		if err != nil {
			return binaryPlan{problem: err}
		}
		return binaryPlan{argv: argv}
	}
}

// onlyFileIn reports whether executable is all its folder holds, besides
// files an earlier install or update of slopcop left there.
func onlyFileIn(executable string) bool {
	entries, err := os.ReadDir(filepath.Dir(executable))
	if err != nil {
		return false
	}
	for _, entry := range entries {
		name := entry.Name()
		if name == filepath.Base(executable) || strings.HasPrefix(name, ".slopcop-") {
			continue
		}
		return false
	}
	return true
}

// describe prints the plan, and reports whether it removes anything.
func (plan uninstallPlan) describe(out io.Writer) bool {
	var lines []string
	if len(plan.hooks) > 0 {
		lines = append(lines, "the hooks and push gates in "+strings.Join(plan.hooks, ", "))
	}
	for _, path := range plan.legacyFiles {
		lines = append(lines, "the legacy repository hook in "+path)
	}
	for _, path := range plan.legacyUnreadable {
		lines = append(lines, "any legacy repository hook in "+path+", which cannot be read")
	}
	for _, dir := range plan.skills {
		lines = append(lines, "the skill at "+dir)
	}
	if len(plan.logins) > 0 {
		lines = append(lines, "the logins to "+strings.Join(plan.logins, ", ")+", revoked on each service first")
	}
	if plan.configDir != "" {
		lines = append(lines, "the configuration in "+plan.configDir)
	}
	if plan.cacheDir != "" {
		lines = append(lines, "the cache in "+plan.cacheDir)
	}
	switch {
	case plan.binary.argv != nil:
		lines = append(lines, "the slopcop package: "+update.CommandLine(plan.binary.argv))
	case plan.binary.remove:
		lines = append(lines, "the slopcop binary at "+plan.binary.executable)
		for _, profile := range plan.binary.pathProfiles {
			lines = append(lines, fmt.Sprintf("the line that puts %s on PATH in %s", plan.binary.pathDir, profile))
		}
	}
	if len(lines) > 0 {
		fmt.Fprintln(out, "slopcop uninstall removes:")
		for _, line := range lines {
			fmt.Fprintf(out, "  - %s\n", line)
		}
	}
	for _, dir := range plan.editedSkills {
		fmt.Fprintf(out, "slopcop: the skill at %s has local edits, so it stays; delete it yourself if you do not want it\n", dir)
	}
	for _, dir := range plan.linkedSkills {
		fmt.Fprintf(out, "slopcop: the skill at %s is a link someone made, so it stays; remove it yourself if you do not want it\n", dir)
	}
	for _, dir := range plan.trackedSkills {
		fmt.Fprintf(out, "slopcop: the skill at %s is tracked by Git, so it stays; remove it from that repository yourself if you do not want it\n", dir)
	}
	if plan.skillBackups != "" {
		fmt.Fprintf(out, "slopcop: the backups of skills with local edits in %s stay; delete them yourself if you do not want them\n", plan.skillBackups)
	}
	if plan.configErr != nil {
		fmt.Fprintf(out, "slopcop: the configuration cannot be read (%v), so its logins cannot be revoked; revoke them on the website\n", plan.configErr)
	}
	if plan.binary.skip != "" && plan.binary.skip != "--keep-binary" {
		fmt.Fprintf(out, "slopcop: the binary stays: %s\n", plan.binary.skip)
	}
	if plan.binary.problem != nil {
		fmt.Fprintf(out, "slopcop: the binary cannot be removed from here: %v\n", plan.binary.problem)
	}
	return len(lines) > 0
}

// apply removes what the plan lists, in order. A step that fails is
// reported and the rest still run; the binary goes last, since a package
// manager deletes the program that is running this.
func (plan uninstallPlan) apply(ctx context.Context, out, errOut io.Writer, serviceURL, version string, source uninstallSource) error {
	var errs []error
	// Run even when no hook was found: a settings file that cannot be read
	// may still hold one, and Remove names it.
	{
		result, err := agenthooks.Remove()
		for _, path := range result.ChangedPaths {
			fmt.Fprintf(out, "slopcop: removed the hooks from %s\n", path)
		}
		if err != nil {
			errs = append(errs, err)
		}
	}
	if plan.legacyRepo != "" {
		if err := cleanupLegacyRepository(plan.legacyRepo, true, false, out); err != nil {
			errs = append(errs, err)
		}
	}
	for _, dir := range plan.skills {
		if err := os.RemoveAll(dir); err != nil {
			errs = append(errs, err)
			continue
		}
		fmt.Fprintf(out, "slopcop: removed the skill at %s\n", dir)
	}
	for _, record := range plan.skillRecords {
		if err := os.Remove(record); err != nil && !errors.Is(err, fs.ErrNotExist) {
			errs = append(errs, err)
		}
	}
	for _, origin := range plan.logins {
		token := strings.TrimSpace(plan.cfg.Logins[origin].Token)
		if token == "" {
			continue
		}
		if err := revokeLogin(ctx, serviceAt(plan.cfg, serviceURL, origin), token, version); err != nil {
			unrevoked(errOut, origin, err)
		}
	}
	for _, dir := range []string{plan.configDir, plan.cacheDir} {
		if dir == "" {
			continue
		}
		if err := removeAllBut(dir, plan.skillBackups); err != nil {
			errs = append(errs, err)
			continue
		}
		fmt.Fprintf(out, "slopcop: removed %s\n", dir)
	}
	if err := plan.binary.apply(ctx, out, errOut, source); err != nil {
		errs = append(errs, err)
	}
	if len(errs) == 0 {
		fmt.Fprintln(out, "slopcop: uninstalled")
	}
	return errors.Join(errs...)
}

// apply removes the binary as planned.
func (plan binaryPlan) apply(ctx context.Context, out, errOut io.Writer, source uninstallSource) error {
	executable := source.executable
	switch {
	case plan.problem != nil:
		return plan.problem
	case plan.remove:
		aside, err := source.removeBinary(executable)
		if err != nil {
			return fmt.Errorf("could not remove %s (%v); delete it by hand, with the permissions it needs", executable, err)
		}
		if aside != "" {
			fmt.Fprintf(out, "slopcop: moved the running binary to %s; delete it once slopcop has exited\n", aside)
		} else {
			fmt.Fprintf(out, "slopcop: removed %s\n", executable)
		}
		if runtime.GOOS == "windows" {
			fmt.Fprintf(out, "slopcop: the installer may have put %s on your user Path; remove it there if so\n", filepath.Dir(executable))
		}
		return plan.removePathLines(out)
	case plan.argv != nil:
		command := update.CommandLine(plan.argv)
		env, aside, finish, err := update.ReleaseRunningAside(executable)
		if err != nil {
			return fmt.Errorf("the running slopcop could not be moved out of the package's way (%v). Run it by hand once slopcop has exited: %s", err, command)
		}
		removed := false
		defer func() { finish(removed) }()
		fmt.Fprintf(out, "slopcop: running %s\n", command)
		if err := source.run(ctx, out, errOut, env, plan.argv); err != nil {
			if ctx.Err() != nil {
				return ctx.Err()
			}
			return fmt.Errorf("%s failed (%v). Run it by hand, with the permissions it needs: %s", plan.argv[0], err, command)
		}
		removed = true
		if aside != "" {
			// Windows will not delete a running program, so the copy moved
			// out of the package's way waits for slopcop to exit.
			fmt.Fprintf(out, "slopcop: moved the running binary to %s; delete it once slopcop has exited\n", aside)
			return nil
		}
		if _, err := os.Lstat(executable); err == nil {
			return fmt.Errorf("%s ran, but slopcop is still at %s; it may have removed another install. Remove this one by hand", plan.argv[0], executable)
		}
		return nil
	}
	return nil
}

// removePathLines takes out the PATH line install.sh added for a folder
// that is now empty, and the folder.
func (plan binaryPlan) removePathLines(out io.Writer) error {
	if plan.pathDir == "" {
		return nil
	}
	var errs []error
	block := fmt.Sprintf(installerPathBlock, plan.pathDir)
	for _, profile := range plan.pathProfiles {
		info, err := os.Stat(profile)
		if err != nil {
			errs = append(errs, err)
			continue
		}
		data, err := os.ReadFile(profile)
		if err != nil {
			errs = append(errs, err)
			continue
		}
		updated := strings.ReplaceAll(string(data), block, "")
		if updated == string(data) {
			continue
		}
		if err := os.WriteFile(profile, []byte(updated), info.Mode().Perm()); err != nil {
			errs = append(errs, err)
			continue
		}
		fmt.Fprintf(out, "slopcop: removed the line that puts %s on PATH from %s\n", plan.pathDir, profile)
	}
	// What an interrupted install or update left goes with it.
	if leftovers, err := filepath.Glob(filepath.Join(plan.pathDir, ".slopcop-*")); err == nil {
		for _, leftover := range leftovers {
			_ = os.Remove(leftover)
		}
	}
	// Only an empty folder goes: whatever arrived since the plan keeps it.
	if err := os.Remove(plan.pathDir); err == nil {
		fmt.Fprintf(out, "slopcop: removed the empty folder %s\n", plan.pathDir)
	}
	return errors.Join(errs...)
}

// removeAllBut removes dir and everything in it, except keep, a folder
// directly in it, when keep is set: then dir stays to hold it.
func removeAllBut(dir, keep string) error {
	if keep == "" || filepath.Dir(keep) != dir {
		return os.RemoveAll(dir)
	}
	entries, err := os.ReadDir(dir)
	if err != nil {
		return err
	}
	var errs []error
	for _, entry := range entries {
		path := filepath.Join(dir, entry.Name())
		if path == keep {
			continue
		}
		if err := os.RemoveAll(path); err != nil {
			errs = append(errs, err)
		}
	}
	return errors.Join(errs...)
}
