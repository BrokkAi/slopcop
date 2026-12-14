package cli

import (
	"context"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strings"
	"time"

	"github.com/spf13/cobra"

	"github.com/BrokkAi/slopcop/internal/config"
	"github.com/BrokkAi/slopcop/internal/gitx"
	agenthooks "github.com/BrokkAi/slopcop/internal/hooks"
	"github.com/BrokkAi/slopcop/internal/report"
	"github.com/BrokkAi/slopcop/internal/review"
	"github.com/BrokkAi/slopcop/skills"
)

// skillName is the folder the check skill occupies: <skills directory>/slopcop/SKILL.md.
const skillName = "slopcop"

// auditSkillName is the folder of the skill that audits landed code by module.
const auditSkillName = "slopcop-audit"

// buildOrAdoptSkillName is the folder of the planning-time skill that weighs
// an existing library or tool against writing new code.
const buildOrAdoptSkillName = "slopcop-build-or-adopt"

// bundledSkillNames are the skills this binary carries, each a folder in
// skills.Files, installed and kept current side by side.
var bundledSkillNames = []string{skillName, auditSkillName, buildOrAdoptSkillName}

// skillFileName is the file every harness looks for inside that folder.
const skillFileName = "SKILL.md"

// skillRoot is one well-known skills directory, plus the harness directory
// whose presence means the harness is installed on this machine.
type skillRoot struct {
	marker string
	dir    string
	// neutral marks the vendor-neutral directory, which init uses when no
	// harness directory is present.
	neutral bool
	// codex marks the Codex-specific directory. init uses the shared neutral
	// directory for Codex so the same skill is not listed twice.
	codex bool
}

// skillRoots are the well-known places the agent harnesses read skills from:
//
//	~/.agents/skills             the vendor-neutral directory, read by Codex, opencode, Cursor and others
//	~/.claude/skills             Claude Code personal skills, also read by opencode
//	$CODEX_HOME/skills           the Codex home, or ~/.codex/skills when unset
func skillRoots() ([]skillRoot, error) {
	home, err := os.UserHomeDir()
	if err != nil {
		return nil, fmt.Errorf("locate the user home directory: %w", err)
	}
	codexHome := os.Getenv("CODEX_HOME")
	if codexHome = strings.TrimSpace(codexHome); codexHome == "" {
		codexHome = filepath.Join(home, ".codex")
	}
	agents := filepath.Join(home, ".agents")
	claude := strings.TrimSpace(os.Getenv("CLAUDE_CONFIG_DIR"))
	if claude == "" {
		claude = filepath.Join(home, ".claude")
	}
	return []skillRoot{
		{marker: agents, dir: filepath.Join(agents, "skills"), neutral: true},
		{marker: claude, dir: filepath.Join(claude, "skills")},
		{marker: codexHome, dir: filepath.Join(codexHome, "skills"), codex: true},
	}, nil
}

// skillTargets are the user-level skills directories init writes. Claude Code
// uses its own directory. Codex, opencode, Cursor, Grok and other agents share
// ~/.agents/skills; init never writes a second Codex copy because Codex lists
// duplicate skills rather than choosing one.
func skillTargets() ([]skillRoot, error) {
	roots, err := skillRoots()
	if err != nil {
		return nil, err
	}
	var targets []skillRoot
	for _, root := range roots {
		switch {
		case root.neutral:
			targets = append(targets, root)
		case root.codex:
			// Codex uses the shared agent directory below.
		case isDirectory(root.marker):
			targets = append(targets, root)
		}
	}
	return targets, nil
}

// skillInstall is what one install pass did, as skill directories.
type skillInstall struct {
	// installed are the directories that received the bundled skill.
	installed []string
	// present are the directories that already held a skill, which is left as
	// it is.
	present []string
}

// installBundledSkill writes the bundled skill into every well-known skills
// directory whose harness is installed here. A skill that is already in place
// is never rewritten, so local edits survive.
//
// Unlike the sync an ordinary run does, this is not limited to release
// builds: a developer who runs `slopcop init` from a build of their own asked
// for that build's skill. The copy is stamped with the build's version, so
// the next release's check replaces it (see syncSkillAt).
//
// It then records the whole bundle as offered to each directory, since init
// leaves every bundled skill there: one the user removes afterwards is left
// out by the sync (see syncSkillsIn). The record is written last, once every
// skill is in place: after a failed init the sync still takes a missing skill
// for new.
func installBundledSkill(version string) (skillInstall, error) {
	var result skillInstall
	targets, err := skillTargets()
	if err != nil {
		return result, err
	}
	bundle, err := bundledSkills()
	if err != nil {
		return result, err
	}
	for _, skill := range bundle {
		for _, root := range targets {
			dir := filepath.Join(root.dir, skill.name)
			written, err := installSkillAt(root.dir, skill.name, skill.files, version)
			if err != nil {
				return result, err
			}
			if written {
				result.installed = append(result.installed, dir)
				continue
			}
			result.present = append(result.present, dir)
		}
	}
	for _, root := range targets {
		state, err := readInstalledSkills(root.dir)
		if err != nil {
			return result, err
		}
		if err := recordOffered(root.dir, state, bundledSkillNames); err != nil {
			return result, err
		}
	}
	return result, nil
}

// recordOffered adds names to what skillsDir has been offered, and writes
// the record when that changes it. The record is read again first, so that
// what another run of slopcop recorded since state was read is kept.
func recordOffered(skillsDir string, state installedSkills, names []string) error {
	current, _, err := readSkillRecord(skillsDir)
	if err != nil {
		return err
	}
	for _, name := range slices.Concat(names, current) {
		state.offered[name] = true
	}
	offered := sortedNames(state.offered)
	if slices.Equal(current, offered) {
		return nil
	}
	return writeSkillRecord(skillsDir, offered)
}

// installSkillAt writes the bundled skill name into a skills directory unless
// a skill is already there. The boolean reports whether it wrote.
func installSkillAt(root, name string, files []skillFile, version string) (bool, error) {
	dir := filepath.Join(root, name)
	if _, err := os.Stat(filepath.Join(dir, skillFileName)); err == nil {
		return false, nil
	} else if !errors.Is(err, fs.ErrNotExist) {
		return false, fmt.Errorf("stat %s: %w", dir, err)
	}
	if err := writeSkill(dir, files, version); err != nil {
		return false, err
	}
	return true, nil
}

// writeSkill writes the bundled skill files into dir, and the stamp that
// records them as this version's.
func writeSkill(dir string, files []skillFile, version string) error {
	for _, file := range files {
		path := filepath.Join(dir, file.relative)
		if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
			return fmt.Errorf("create %s: %w", filepath.Dir(path), err)
		}
		if err := os.WriteFile(path, file.data, 0o644); err != nil {
			return fmt.Errorf("write %s: %w", path, err)
		}
	}
	return writeSkillStamp(dir, version, files)
}

// skillRepoRoot resolves the check's repository before syncing its installed
// skill copies. A failed lookup makes the best-effort sync a no-op.
func skillRepoRoot(path string) string {
	root, err := gitx.Toplevel(path)
	if err != nil {
		return ""
	}
	return root
}

// syncBundledSkill brings the installed skills to this binary's. It updates
// the copies that exist in user-level locations or, while migrating an older
// checkout, its repository-local directories, and backs up local edits before
// it replaces them. Tracked repository copies stay under the user's control.
//
// It also installs a bundled skill that is new to a user-level directory
// `slopcop init` writes and that already holds the skills: a release that
// adds a skill then reaches a machine set up before it, without init run
// again. A directory that holds none of the skills gets nothing, so a machine
// that never ran init, or ran it with --no-skill, stays as it is.
//
// Only a release build syncs. A build with any other version, such as the
// "dev" of a plain `go build` or a `git describe` string, carries a skill no
// release shipped, and a run of it for a test must not put that skill in
// front of every agent on the machine. A pre-release such as v1.2.3-rc.1
// counts as such a build: it leaves an installed skill alone, and
// `slopcop init` is how to install its skill on purpose.
func syncBundledSkill(repoRoot, version string) ([]report.SkillUpdate, error) {
	var updates []report.SkillUpdate
	if !releaseTag.MatchString(version) {
		return updates, nil
	}
	roots, err := skillRoots()
	if err != nil {
		return updates, err
	}
	bundle, err := bundledSkills()
	if err != nil {
		return updates, err
	}
	if repoRoot != "" {
		// Copies the per-repository releases wrote are only kept current
		// until init removes them.
		for _, harness := range []string{".claude", ".agents"} {
			updates, err = syncSkillsIn(updates, repoRoot, filepath.Join(repoRoot, harness, "skills"), bundle, version, false)
			if err != nil {
				return updates, err
			}
		}
	}
	for _, root := range roots {
		// init writes no Codex-specific copy (see skillTargets), so the sync
		// adds none either: Codex would list the new skill twice.
		updates, err = syncSkillsIn(updates, repoRoot, root.dir, bundle, version, !root.codex)
		if err != nil {
			return updates, err
		}
	}
	return updates, nil
}

// syncSkillsIn syncs the bundled skills in one skills directory and appends
// what it wrote to updates. Each existing, untracked copy is brought to the
// bundle's. With install, a bundled skill that is neither there nor on the
// directory's record of what it has been offered is new to it and is written
// too; one that is on the record was removed by the user and stays removed.
// The record then takes in the whole bundle.
//
// Nothing is installed into a directory that holds none of the bundled
// skills, or one with a copy the checked repository tracks, which the user
// keeps under their own control there, as for an update.
func syncSkillsIn(updates []report.SkillUpdate, repoRoot, skillsDir string, bundle []bundledSkill, version string, install bool) ([]report.SkillUpdate, error) {
	state, err := readInstalledSkills(skillsDir)
	if err != nil {
		return updates, err
	}
	var present []bundledSkill
	for _, skill := range bundle {
		if !state.present[skill.name] {
			continue
		}
		if trackedByCheckout(repoRoot, filepath.Join(skillsDir, skill.name)) {
			install = false
			continue
		}
		present = append(present, skill)
	}
	if len(present) == 0 {
		return updates, nil
	}
	if install {
		// A skill that is there has been offered, however it got there.
		offered := sortedNames(state.present)
		for _, skill := range bundle {
			if state.present[skill.name] || state.offered[skill.name] {
				continue
			}
			dir := filepath.Join(skillsDir, skill.name)
			// A folder of the skill's name that the checkout tracks is the
			// user's, with or without a skill in it.
			if trackedByCheckout(repoRoot, dir) {
				continue
			}
			update, installed, err := installNewSkill(dir, skill.files, version)
			if installed {
				updates = append(updates, update)
			}
			if err != nil {
				// The record is left as it was, so the next run takes the
				// skill for new again.
				return updates, err
			}
			offered = append(offered, skill.name)
		}
		if err := recordOffered(skillsDir, state, offered); err != nil {
			return updates, err
		}
	}
	for _, skill := range present {
		update, wrote, err := syncSkillAt(filepath.Join(skillsDir, skill.name), skill.files, version)
		if wrote {
			updates = append(updates, update)
		}
		if err != nil {
			return updates, err
		}
	}
	return updates, nil
}

// trackedByCheckout reports whether dir is inside the checked repository and
// holds a file its Git tracks.
//
// Whether it is inside is asked of the paths, not of their text: on Windows
// Git names the checkout with forward slashes and dir has backslashes, so a
// prefix of one is never a prefix of the other.
func trackedByCheckout(repoRoot, dir string) bool {
	if repoRoot == "" {
		return false
	}
	relative, err := filepath.Rel(repoRoot, dir)
	return err == nil && relative != "." && filepath.IsLocal(relative) && gitTracked(repoRoot, dir)
}

// installNewSkill writes a skill into dir, which holds none, and reports
// what it wrote and whether it did. The skill is written in a staging folder
// beside dir and moved into place whole, because checks run side by side, as
// an audit's do: a second one must find either no skill or all of it, never a
// half-written one that it would take for a skill with local edits. When
// another run puts the skill there first, this one has installed nothing.
//
// The staged skill sits one folder down, so that a run killed before the
// move leaves nothing a harness would list as a second skill.
func installNewSkill(dir string, files []skillFile, version string) (report.SkillUpdate, bool, error) {
	update := report.SkillUpdate{Dir: dir, To: version, Changed: changedSkillFiles(nil, files)}
	staging, err := os.MkdirTemp(filepath.Dir(dir), ".slopcop-install-")
	if err != nil {
		return update, false, fmt.Errorf("install %s: %w", dir, err)
	}
	defer os.RemoveAll(staging)
	staged := filepath.Join(staging, filepath.Base(dir))
	if err := writeSkill(staged, files, version); err != nil {
		return update, false, err
	}
	if os.Rename(staged, dir) == nil {
		return update, true, nil
	}
	if _, err := os.Stat(filepath.Join(dir, skillFileName)); err == nil {
		return update, false, nil
	}
	// A folder of that name without the skill is in the way of the move. It
	// gets the skill as an installed copy with local edits would: what it
	// holds is copied to the backup directory first.
	return syncSkillAt(dir, files, version)
}

// syncSkillAt brings the skill in dir to the bundled one. The boolean
// reports whether it wrote any skill file; a skill that already matches only
// has its stamp brought to this version.
//
// What is replaced does not depend on the version in the stamp: a skill a
// development build stamped is replaced like an older release's, so a machine
// left on one heals on its next release check. The stamp's file hashes decide
// only whether the copy has local edits, which are backed up first.
func syncSkillAt(dir string, files []skillFile, version string) (report.SkillUpdate, bool, error) {
	update := report.SkillUpdate{Dir: dir, To: version}
	present, err := readSkillDir(dir)
	if err != nil {
		return update, false, err
	}
	stamp, stamped := readSkillStamp(dir)
	update.Changed = changedSkillFiles(present, files)
	if len(update.Changed) == 0 {
		if stamped && stamp.Version == version {
			return update, false, nil
		}
		return update, false, writeSkillStamp(dir, version, files)
	}
	from, edited := skillOrigin(present, stamp, stamped)
	if _, ok := present[skillFileName]; ok {
		update.From = from
	}
	if edited {
		if update.Backup, err = backupSkill(dir, present); err != nil {
			return update, false, err
		}
	}
	if err := removeUnbundled(dir, present, files); err != nil {
		return update, true, err
	}
	return update, true, writeSkill(dir, files, version)
}

// syncSkillAndReport runs syncBundledSkill and says on out what it wrote,
// which it also returns for the machine reports. A failed install is reported
// on errOut and never fails the command that asked for it.
func syncSkillAndReport(out, errOut io.Writer, repoRoot, version string) []report.SkillUpdate {
	updates, err := syncBundledSkill(repoRoot, version)
	for _, update := range updates {
		fmt.Fprintln(out, skillNotice(update))
	}
	if err != nil {
		fmt.Fprintf(errOut, "slopcop: could not install the slopcop skills: %v\n", err)
	}
	return updates
}

// syncSkillsCommandName is the hidden command `slopcop update` runs in the
// binary it has just installed.
const syncSkillsCommandName = "sync-skills"

// newSyncSkillsCommand is the sync a check does, by itself. The binary that
// downloads a release does not carry that release's skills, so
// `slopcop update` has the new binary run this once it is in place.
func newSyncSkillsCommand(version string) *cobra.Command {
	return &cobra.Command{
		Use:    syncSkillsCommandName,
		Short:  "Bring the installed agent skills to this release's",
		Hidden: true,
		Args:   cobra.NoArgs,
		RunE: func(cmd *cobra.Command, _ []string) error {
			// As in a check run here, the copies this checkout tracks are
			// left alone.
			syncSkillAndReport(cmd.OutOrStdout(), cmd.ErrOrStderr(), skillRepoRoot("."), version)
			return nil
		},
	}
}

// skillNotice says what one sync wrote: the versions, the files, and where a
// copy of local edits went, so an agent that loaded the old skill knows to
// reread it. For a skill that was not there before, it says where to read
// what the skill is for.
func skillNotice(update report.SkillUpdate) string {
	name := filepath.Base(update.Dir)
	if update.From == "" {
		text := fmt.Sprintf("slopcop: installed the %s skill at %s: slopcop has added it since the skills here were installed. Read its %s to see when to use it.",
			name, update.Dir, skillFileName)
		if releaseTag.MatchString(update.To) {
			text += " Release notes: " + releaseNotesURL + update.To
		}
		if update.Backup != "" {
			text += fmt.Sprintf("\nslopcop: a folder of that name held other files; a copy is at %s", update.Backup)
		}
		return text
	}
	from := update.From
	if from == skillVersionUnknown {
		from = "an unrecognised version"
	}
	text := fmt.Sprintf("slopcop: updated the %s skill at %s from %s to %s (changed: %s). Reread it if you loaded the old one.",
		name, update.Dir, from, update.To, strings.Join(update.Changed, ", "))
	if releaseTag.MatchString(update.To) {
		text += " Release notes: " + releaseNotesURL + update.To
	}
	if update.Backup != "" {
		text += fmt.Sprintf("\nslopcop: the replaced skill had local edits; a copy is at %s", update.Backup)
	}
	return text
}

// skillFile is one file of the bundled skill, named relative to the skill
// folder.
type skillFile struct {
	relative string
	data     []byte
}

// bundledSkill is one skill this binary carries.
type bundledSkill struct {
	name  string
	files []skillFile
}

// bundledSkills are the skills compiled into this binary, in the order of
// bundledSkillNames.
func bundledSkills() ([]bundledSkill, error) {
	bundle := make([]bundledSkill, 0, len(bundledSkillNames))
	for _, name := range bundledSkillNames {
		files, err := bundledSkillFiles(name)
		if err != nil {
			return nil, err
		}
		bundle = append(bundle, bundledSkill{name: name, files: files})
	}
	return bundle, nil
}

// bundledSkillFiles is the skill name as compiled into this binary.
func bundledSkillFiles(name string) ([]skillFile, error) {
	var files []skillFile
	err := fs.WalkDir(skills.Files, name, func(path string, entry fs.DirEntry, err error) error {
		if err != nil {
			return err
		}
		if entry.IsDir() {
			return nil
		}
		data, err := skills.Files.ReadFile(path)
		if err != nil {
			return err
		}
		relative, err := filepath.Rel(name, filepath.FromSlash(path))
		if err != nil {
			return err
		}
		files = append(files, skillFile{relative: relative, data: data})
		return nil
	})
	if err != nil {
		return nil, fmt.Errorf("read the bundled %s skill: %w", name, err)
	}
	return files, nil
}

func isDirectory(path string) bool {
	info, err := os.Stat(path)
	return err == nil && info.IsDir()
}

// gitTracked reports whether Git tracks a target or any file under a skill directory.
func gitTracked(root, path string) bool {
	rel, err := filepath.Rel(root, path)
	if err != nil {
		return false
	}
	cmd := exec.Command("git", "-C", root, "ls-files", "--cached", "--", rel)
	out, err := cmd.Output()
	return err == nil && len(out) > 0
}

var legacyExcludeEntries = map[string]bool{
	"# slopcop init":                 true,
	"/.agents/skills/slopcop/":       true,
	"/.agents/skills/slopcop-audit/": true,
	"/.claude/skills/slopcop/":       true,
	"/.claude/skills/slopcop-audit/": true,
	"/.claude/settings.local.json":   true,
	"/.codex/hooks.json":             true,
}

// cleanupLegacyRepository removes the clone-local hooks and skills written by
// releases where init ran once per repository. It only touches SlopCop's own
// handlers and recognized, untracked skill directories; everything else in the
// checkout is left as it was.
func cleanupLegacyRepository(repo string, hooks, skills bool, out io.Writer) error {
	var errs []error
	if hooks {
		result, err := agenthooks.Repository(repo, false, func(path string) bool {
			return gitTracked(repo, path)
		})
		for _, path := range dedupe(result.ChangedPaths) {
			if out != nil {
				fmt.Fprintf(out, "slopcop: removed the legacy repository hook from %s\n", path)
			}
		}
		if err != nil {
			errs = append(errs, err)
		}
	}
	if skills {
		if err := removeRepositorySkills(repo, out); err != nil {
			errs = append(errs, err)
		}
	}
	if hooks || skills {
		if err := removeLegacyExcludes(repo); err != nil {
			errs = append(errs, err)
		}
	}
	return errors.Join(errs...)
}

func removeRepositorySkills(repo string, out io.Writer) error {
	var errs []error
	for _, name := range bundledSkillNames {
		for _, target := range []string{".agents", ".claude"} {
			dir := filepath.Join(repo, target, "skills", name)
			data, err := os.ReadFile(filepath.Join(dir, skillFileName))
			if errors.Is(err, fs.ErrNotExist) {
				continue
			}
			if err != nil {
				errs = append(errs, err)
				continue
			}
			if !skillNamed(data, name) || gitTracked(repo, dir) {
				continue
			}
			present, err := readSkillDir(dir)
			if err != nil {
				errs = append(errs, err)
				continue
			}
			stamp, stamped := readSkillStamp(dir)
			if _, edited := skillOrigin(present, stamp, stamped); edited {
				backup, err := backupSkill(dir, present)
				if err != nil {
					errs = append(errs, err)
					continue
				}
				if out != nil {
					fmt.Fprintf(out, "slopcop: backed up the edited legacy skill at %s\n", backup)
				}
			}
			if err := os.RemoveAll(dir); err != nil {
				errs = append(errs, err)
				continue
			}
			if out != nil {
				fmt.Fprintf(out, "slopcop: removed the legacy repository skill from %s\n", dir)
			}
		}
	}
	return errors.Join(errs...)
}

func removeLegacyExcludes(repo string) error {
	output, err := exec.Command("git", "-C", repo, "rev-parse", "--git-path", "info/exclude").Output()
	if err != nil {
		return err
	}
	path := strings.TrimSpace(string(output))
	if !filepath.IsAbs(path) {
		path = filepath.Join(repo, path)
	}
	data, err := os.ReadFile(path)
	if errors.Is(err, fs.ErrNotExist) {
		return nil
	}
	if err != nil {
		return err
	}
	lines := strings.Split(string(data), "\n")
	kept := make([]string, 0, len(lines))
	changed := false
	for _, line := range lines {
		if legacyExcludeEntries[line] {
			changed = true
			continue
		}
		kept = append(kept, line)
	}
	if !changed {
		return nil
	}
	info, err := os.Stat(path)
	if err != nil {
		return err
	}
	return os.WriteFile(path, []byte(strings.Join(kept, "\n")), info.Mode().Perm())
}

func skillNamed(data []byte, name string) bool {
	lines := strings.Split(string(data), "\n")
	if len(lines) < 3 || strings.TrimSpace(lines[0]) != "---" {
		return false
	}
	found := false
	for _, line := range lines[1:] {
		if strings.TrimSpace(line) == "---" {
			return found
		}
		if strings.TrimSpace(line) == "name: "+name || strings.TrimSpace(line) == `name: "`+name+`"` || strings.TrimSpace(line) == "name: '"+name+"'" {
			found = true
		}
	}
	return false
}

func newInitCommand(version string) *cobra.Command {
	var noSkill, noHooks, removeHooks, noReviewers, verbose bool
	var root string
	command := &cobra.Command{Use: "init", Short: "Install user-level skills and hooks", Long: `Install SlopCop's agent skills, Stop hooks and push gates once for the
machine. The skills go into the user-level directories each installed harness
reads. Claude Code gets its Stop hook and push gate in settings.json under
CLAUDE_CONFIG_DIR or ~/.claude. Codex gets both in hooks.json under CODEX_HOME
or ~/.codex, and requires /hooks trust. Grok gets both in
hooks/slopcop.json under GROK_HOME or ~/.grok, Copilot CLI in settings.json
under COPILOT_HOME or ~/.copilot, and the Grok Build desktop app (formerly
Cursor) in ~/.cursor/hooks.json, with a hook that records which model made
each edit. OpenCode gets both as a plugin, plugins/slopcop.js under
XDG_CONFIG_HOME/opencode or ~/.config/opencode. The push gate blocks git push,
gh pr create, and GitHub MCP tools that push or open a pull request until
HEAD's tree passed a check. Repositories that have never run SlopCop are left
alone. Init also removes clone-local hooks and skills written by the earlier
per-repository releases when run inside that checkout; other checkouts clean
themselves the next time their old hook runs SlopCop. Init probes available
reviewers unless --no-reviewers is set: it skips a reviewer whose login or
API key is plainly missing, and prints why the others failed with --verbose.`, Args: cobra.NoArgs, RunE: func(cmd *cobra.Command, _ []string) error {
		out := cmd.OutOrStdout()
		if removeHooks {
			result, err := agenthooks.Remove()
			for _, path := range result.ChangedPaths {
				fmt.Fprintf(out, "slopcop: removed the user-level hook from %s\n", path)
			}
			// A user-level file it cannot clean does not keep the checkout's
			// hooks in place.
			if repo := legacyRepoRoot(root); repo != "" {
				err = errors.Join(err, cleanupLegacyRepository(repo, true, false, out))
			}
			return err
		}

		if noSkill {
			fmt.Fprintln(out, "slopcop: left the agent skills alone (--no-skill)")
		} else {
			result, err := installBundledSkill(version)
			if err != nil {
				return err
			}
			for _, dir := range result.installed {
				fmt.Fprintf(out, "slopcop: installed the skill at %s\n", dir)
			}
			for _, dir := range result.present {
				fmt.Fprintf(out, "slopcop: the skill is already at %s\n", dir)
			}
		}

		if noHooks {
			fmt.Fprintln(out, "slopcop: left the automatic hooks alone (--no-hooks)")
		} else {
			result, err := agenthooks.Install()
			for _, path := range result.ChangedPaths {
				fmt.Fprintf(out, "slopcop: installed the user-level hooks in %s\n", path)
			}
			if err != nil {
				return err
			}
			if result.NeedsTrust {
				fmt.Fprintln(out, "slopcop: Codex runs the user-level Stop hook and push gate only after you trust them with /hooks")
			}
			if problem := agenthooks.CommandProblem(result.Installed); problem != "" {
				fmt.Fprintf(cmd.ErrOrStderr(), "slopcop: warning: %s\n", problem)
			}
			if len(result.Gates) > 0 {
				var gated []string
				for _, name := range result.Gates {
					gated = append(gated, harnessTitles[name])
				}
				fmt.Fprintf(out, "slopcop: %s now install a user-level push gate for git push, gh pr create, and GitHub MCP pushes\n", strings.Join(gated, ", "))
			}
			if repo := legacyRepoRoot(root); repo != "" {
				if err := cleanupLegacyRepository(repo, true, !noSkill, out); err != nil {
					return err
				}
			}
		}
		if !noReviewers {
			return initReviewers(cmd.Context(), out, root, verbose)
		}
		return nil
	}}
	command.Flags().StringVar(&root, "root", "", "deprecated repository path to clean up")
	_ = command.Flags().MarkHidden("root")
	command.Flags().BoolVar(&noReviewers, "no-reviewers", false, "skip reviewer probing")
	command.Flags().BoolVar(&verbose, "verbose", false, "say why each reviewer that does not work here failed")
	command.Flags().BoolVar(&noSkill, "no-skill", false, "do not install the agent skills")
	command.Flags().BoolVar(&noHooks, "no-hooks", false, "do not install the user-level hooks")
	command.Flags().BoolVar(&removeHooks, "remove-hooks", false, "remove user-level and legacy repository SlopCop hooks")
	command.MarkFlagsMutuallyExclusive("no-hooks", "remove-hooks")
	return command
}

func legacyRepoRoot(path string) string {
	if strings.TrimSpace(path) == "" {
		path = "."
	}
	repo, err := gitx.Toplevel(path)
	if err != nil {
		return ""
	}
	return repo
}

// cleanupInstalledLegacyRepository removes clone-local installs only after the
// user-level hooks that replace them are present. An upgraded binary by itself
// must not strip a checkout's working setup.
//
// Copilot CLI runs a checkout's .claude settings but not ~/.claude, so under
// Copilot, where its hooks or its agent's commands run, the clone-local hooks
// are its only ones until Copilot's own Stop hook and gate are installed.
func cleanupInstalledLegacyRepository(repo string) error {
	if repo == "" || !agenthooks.GateInstalled(repo) {
		return nil
	}
	if underCopilot() && !(copilotHookInstalled(true) && copilotHookInstalled(false)) {
		return nil
	}
	return cleanupLegacyRepository(repo, true, true, nil)
}

// initReviewers picks the local reviewers that work here. On a machine with
// no reviewer logged in, which is the usual first install, it prints one line
// rather than one failure per reviewer; --verbose prints each reason.
func initReviewers(ctx context.Context, out io.Writer, workDir string, verbose bool) error {
	cfg, err := config.Load()
	if err != nil {
		return err
	}
	if cfg.Mode == modeStatic {
		fmt.Fprintln(out, "slopcop: mode is static, so init did not look for local reviewers")
		return nil
	}
	path, err := config.Path()
	if err != nil {
		return err
	}
	if cfg.Review != nil && len(cfg.Review.Reviewers) > 0 {
		fmt.Fprintf(out, "slopcop: reviewers are %s (from %s); to pick again, run `slopcop config unset review.reviewers` and then `slopcop init`\n", strings.Join(cfg.Review.Reviewers, ", "), path)
		return nil
	}
	settings, err := reviewSettings(cfg, 0)
	if err != nil {
		return err
	}
	if strings.TrimSpace(workDir) == "" {
		workDir = "."
	}
	probeRoot, err := filepath.Abs(workDir)
	if err != nil {
		return err
	}
	if info, statErr := os.Stat(probeRoot); statErr != nil || !info.IsDir() {
		probeRoot, err = os.Getwd()
		if err != nil {
			return err
		}
	}
	probeParent := filepath.Join(filepath.Dir(path), "probes")
	if err := os.MkdirAll(probeParent, 0700); err != nil {
		return err
	}
	logDir, err := os.MkdirTemp(probeParent, "probe-"+time.Now().UTC().Format("20060102T150405")+"-")
	if err != nil {
		return err
	}
	review.TrimLogs(probeParent)
	families := review.Families
	var probed []review.Family
	for _, f := range families {
		if review.MissingPrerequisite(f, probeRoot, settings) == "" {
			probed = append(probed, f)
		}
	}
	if len(probed) > 0 {
		fmt.Fprintf(out, "slopcop: checking which local reviewers work here (%s); this sends each a short prompt and can take a few minutes the first time, while npx downloads each adapter\n", joinFamilies(probed))
	}
	printResult := func(r review.ProbeResult) {
		switch {
		case r.Available:
			fmt.Fprintf(out, "slopcop: %s available (%s)\n", r.Family, r.Model)
			if r.Warning != "" {
				fmt.Fprintf(out, "slopcop: warning: %s\n", r.Warning)
			}
		case verbose:
			fmt.Fprintf(out, "slopcop: %s unavailable: %s\n", r.Family, r.Reason)
		}
	}
	results := review.Probe(ctx, probeRoot, logDir, families, settings, printResult)
	// With no reviewer of its own working, a machine signed in to GitHub
	// Copilot, such as one that runs Pi on Copilot, reviews through
	// Copilot CLI.
	provider, switched := settings.Provider, false
	if !anyAvailable(results) && provider == "" && review.CopilotMayBeLoggedIn() {
		settings.Provider = review.ProviderCopilot
		var served []review.Family
		for _, f := range families {
			if review.CopilotServes(f) {
				served = append(served, f)
			}
		}
		fmt.Fprintf(out, "slopcop: trying the same reviewers through GitHub Copilot CLI (%s); each probe uses one Copilot request\n", joinFamilies(served))
		copilotResults := review.Probe(ctx, probeRoot, filepath.Join(logDir, "copilot"), served, settings, printResult)
		if anyAvailable(copilotResults) {
			provider, switched = review.ProviderCopilot, true
			results = copilotResults
		} else {
			results = append(results, copilotResults...)
		}
	}
	// The first two that work review; the rest that work stand by as
	// fallbacks for a reviewer that fails.
	var names, fallbacks []string
	for _, r := range results {
		if !r.Available {
			continue
		}
		if len(names) < review.DefaultReviewerCount {
			names = append(names, string(r.Family))
		} else {
			fallbacks = append(fallbacks, string(r.Family))
		}
	}
	if len(names) == 0 {
		why := ""
		if !verbose && len(probed) > 0 {
			why = "; `slopcop init --verbose` says why each failed"
		}
		// With no mode set, a check without reviewers runs the hosted half
		// alone; a mode set to ai or both needs a reviewer.
		after := "Hosted checks work now."
		if cfg.Mode != "" {
			after = fmt.Sprintf("Until then, mode %s needs a reviewer, so run checks with --static.", cfg.Mode)
		}
		fmt.Fprintf(out, "slopcop: local review: none available yet (log in to Claude Code, Codex or GitHub Copilot CLI, or set DEEPSEEK_API_KEY or review.dsh.apiKeyFile, then run `slopcop init`%s). %s\n", why, after)
		return nil
	}
	if cfg.Review == nil {
		cfg.Review = &config.Review{}
	}
	cfg.Review.Reviewers = names
	cfg.Review.Fallbacks = fallbacks
	cfg.Review.Provider = provider
	if cfg.Review.MinCompleted > len(names) {
		fmt.Fprintf(out, "slopcop: review.minCompleted was %d, more than the %d reviewers found; unset it, so the default applies\n", cfg.Review.MinCompleted, len(names))
		cfg.Review.MinCompleted = 0
	}
	path, err = config.Save(cfg)
	if err != nil {
		return err
	}
	fmt.Fprintf(out, "slopcop: reviewers set to %s in %s\n", strings.Join(names, ", "), path)
	if !verbose {
		var missing []review.Family
		for _, r := range results {
			if !r.Available {
				missing = append(missing, r.Family)
			}
		}
		if len(missing) > 0 {
			// A rerun keeps the reviewers just saved, so the reasons go
			// to a file rather than behind --verbose.
			why := filepath.Join(logDir, probeResultsFile)
			if err := writeProbeResults(why, results); err != nil {
				why = "`slopcop config unset review.reviewers`, then `slopcop init --verbose`"
			}
			fmt.Fprintf(out, "slopcop: %s not available here; why: %s\n", joinFamilies(missing), why)
		}
	}
	if len(fallbacks) > 0 {
		fmt.Fprintf(out, "slopcop: fallbacks set to %s\n", strings.Join(fallbacks, ", "))
	}
	if switched {
		fmt.Fprintf(out, "slopcop: review.provider set to %s, so %s review through GitHub Copilot CLI\n", provider, strings.Join(names, ", "))
	}
	return nil
}

func anyAvailable(results []review.ProbeResult) bool {
	for _, r := range results {
		if r.Available {
			return true
		}
	}
	return false
}

func joinFamilies(families []review.Family) string {
	names := make([]string, len(families))
	for i, f := range families {
		names[i] = string(f)
	}
	return strings.Join(names, ", ")
}

// probeResultsFile, in a probe's log directory, says how each reviewer fared.
const probeResultsFile = "results.txt"

func writeProbeResults(path string, results []review.ProbeResult) error {
	var b strings.Builder
	for _, r := range results {
		if r.Available {
			fmt.Fprintf(&b, "%s available (%s)\n", r.Family, r.Model)
		} else {
			fmt.Fprintf(&b, "%s unavailable: %s\n", r.Family, r.Reason)
		}
	}
	return os.WriteFile(path, []byte(b.String()), 0600)
}
