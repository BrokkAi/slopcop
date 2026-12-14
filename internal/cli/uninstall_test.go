package cli

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"reflect"
	"runtime"
	"strings"
	"testing"

	"github.com/spf13/cobra"

	"github.com/BrokkAi/slopcop/internal/config"
	agenthooks "github.com/BrokkAi/slopcop/internal/hooks"
)

// installedMachine is a home where `slopcop init` ran for Claude Code, a
// login is stored, and the install script put slopcop in its own folder on
// PATH. It returns the home and the binary.
func installedMachine(t *testing.T) (home, binary string) {
	t.Helper()
	home = isolateAgentHome(t)
	// Uninstall cleans the checkout it runs in, which must not be this one.
	t.Chdir(t.TempDir())
	makeHarness(t, filepath.Join(home, ".claude"))
	var stdout, stderr bytes.Buffer
	if code := execute(context.Background(), []string{"init", "--no-reviewers"}, "v0.0.40", &stdout, &stderr); code != 0 {
		t.Fatalf("init exited %d: %s", code, stderr.String())
	}
	cfg := config.Config{}
	cfg.SetToken("https://slopcop.example", "secret-token")
	if _, err := config.Save(cfg); err != nil {
		t.Fatal(err)
	}
	cache, err := os.UserCacheDir()
	if err != nil {
		t.Fatal(err)
	}
	if err := os.MkdirAll(filepath.Join(cache, "slopcop", "checks"), 0o755); err != nil {
		t.Fatal(err)
	}
	binary = filepath.Join(home, ".slopcop-bin", "slopcop")
	if runtime.GOOS == "windows" {
		binary += ".exe"
	}
	writeTestFile(t, binary, "binary")
	return home, binary
}

func writeTestFile(t *testing.T, path, content string) {
	t.Helper()
	if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(path, []byte(content), 0o644); err != nil {
		t.Fatal(err)
	}
}

func exists(t *testing.T, path string) bool {
	t.Helper()
	_, err := os.Lstat(path)
	if err != nil && !os.IsNotExist(err) {
		t.Fatal(err)
	}
	return err == nil
}

// uninstallWith runs uninstall with opts against source, and returns what it
// printed and its error.
func uninstallWith(t *testing.T, opts uninstallOptions, source uninstallSource) (string, error) {
	t.Helper()
	var out bytes.Buffer
	cmd := &cobra.Command{}
	cmd.SetOut(&out)
	cmd.SetErr(&out)
	cmd.SetContext(context.Background())
	err := runUninstall(cmd, opts, "", "v0.0.40", source)
	return out.String(), err
}

// scriptSource is the install script's binary, deleted directly.
func scriptSource(binary string, profiles ...string) uninstallSource {
	return uninstallSource{
		executable: binary,
		run: func(context.Context, io.Writer, io.Writer, []string, []string) error {
			return fmt.Errorf("no package manager should run")
		},
		removeBinary: func(executable string) (string, error) { return "", os.Remove(executable) },
		profiles:     profiles,
	}
}

func TestUninstallRemovesWhatSlopCopInstalled(t *testing.T) {
	home, binary := installedMachine(t)
	var revoked []string
	revokeLogin = func(_ context.Context, serviceURL, token, _ string) error {
		revoked = append(revoked, serviceURL+" "+token)
		return nil
	}
	// A skill someone edited is theirs now.
	edited := filepath.Join(home, ".claude", "skills", skillName, skillFileName)
	data, err := os.ReadFile(edited)
	if err != nil {
		t.Fatal(err)
	}
	writeTestFile(t, edited, string(data)+"\nOur team's note.\n")
	dir := filepath.Dir(binary)
	profile := filepath.Join(home, ".zshrc")
	writeTestFile(t, profile, "export EDITOR=vi\n"+fmt.Sprintf(installerPathBlock, dir))

	said, err := uninstallWith(t, uninstallOptions{yes: true}, scriptSource(binary, profile))
	if err != nil {
		t.Fatalf("uninstall: %v\n%s", err, said)
	}

	for name, presence := range agenthooks.Find() {
		if presence.Stop || presence.Gate {
			t.Errorf("%s still holds a SlopCop hook", name)
		}
	}
	for _, name := range bundledSkillNames {
		if skillInstalled(t, filepath.Join(home, ".agents", "skills"), name) {
			t.Errorf("the %s skill is still in ~/.agents/skills", name)
		}
	}
	if !exists(t, edited) {
		t.Error("the edited skill was removed")
	}
	// Its directory keeps the record, so a later sync leaves the skills
	// uninstall removed beside it removed.
	if !exists(t, filepath.Join(home, ".claude", "skills", skillRecordName)) {
		t.Error("the record beside the edited skill was removed")
	}
	if exists(t, filepath.Join(home, ".agents", "skills", skillRecordName)) {
		t.Error("the record of a directory uninstall emptied is still there")
	}
	if !strings.Contains(said, "has local edits, so it stays") {
		t.Errorf("uninstall did not say the edited skill stays:\n%s", said)
	}
	if want := []string{"https://slopcop.example secret-token"}; !reflect.DeepEqual(revoked, want) {
		t.Errorf("revoked %q, want %q", revoked, want)
	}
	configPath, _ := config.Path()
	cache, _ := os.UserCacheDir()
	gone := []string{filepath.Dir(configPath), filepath.Join(cache, "slopcop"), binary}
	if runtime.GOOS != "windows" {
		// install.ps1 adds the folder to the user Path, not a profile, so
		// uninstall leaves the folder and that entry on Windows.
		gone = append(gone, dir)
	}
	for _, gone := range gone {
		if exists(t, gone) {
			t.Errorf("%s is still there", gone)
		}
	}
	if runtime.GOOS != "windows" {
		if got, _ := os.ReadFile(profile); string(got) != "export EDITOR=vi\n" {
			t.Errorf("the profile is %q; want the installer's PATH line gone and the rest kept", got)
		}
	}
}

func TestUninstallKeepsTheBackupsOfEditedSkills(t *testing.T) {
	_, binary := installedMachine(t)
	backups, err := config.SkillBackupDir()
	if err != nil {
		t.Fatal(err)
	}
	backup := filepath.Join(backups, "claude-20261201T000000Z", skillFileName)
	writeTestFile(t, backup, "our edits")
	said, err := uninstallWith(t, uninstallOptions{yes: true}, scriptSource(binary))
	if err != nil {
		t.Fatalf("uninstall: %v\n%s", err, said)
	}
	if !exists(t, backup) || !strings.Contains(said, backups) {
		t.Errorf("the skill backup went, or uninstall did not name it:\n%s", said)
	}
	configPath, _ := config.Path()
	if exists(t, configPath) {
		t.Error("the configuration beside the backups is still there")
	}
}

func TestUninstallChangesNothingUnlessAsked(t *testing.T) {
	home, binary := installedMachine(t)
	skill := filepath.Join(home, ".agents", "skills", skillName)

	// Without a terminal it needs --yes.
	original := confirmInput
	t.Cleanup(func() { confirmInput = original })
	confirmInput = func(*cobra.Command) (io.Reader, bool) { return nil, false }
	if said, err := uninstallWith(t, uninstallOptions{}, scriptSource(binary)); err == nil || !strings.Contains(err.Error(), "--yes") {
		t.Fatalf("uninstall without a terminal = %v, want an error naming --yes\n%s", err, said)
	}
	// A dry run lists and removes nothing.
	said, err := uninstallWith(t, uninstallOptions{dryRun: true}, scriptSource(binary))
	if err != nil || !strings.Contains(said, "the skill at "+skill) {
		t.Fatalf("dry run = %v, want the skill listed\n%s", err, said)
	}
	// No is no.
	typed(t, "n\n")
	if said, err := uninstallWith(t, uninstallOptions{}, scriptSource(binary)); err != nil || !strings.Contains(said, "nothing removed") {
		t.Fatalf("uninstall answered no = %v\n%s", err, said)
	}
	if !exists(t, skill) || !exists(t, binary) {
		t.Fatal("uninstall removed something without a yes")
	}
	if found := agenthooks.Find()["claude"]; !found.Stop {
		t.Fatal("uninstall removed the hook without a yes")
	}
}

func TestUninstallKeepsWhatItIsToldTo(t *testing.T) {
	home, binary := installedMachine(t)
	revokeLogin = func(context.Context, string, string, string) error {
		t.Error("--keep-config revoked a login")
		return nil
	}
	if said, err := uninstallWith(t, uninstallOptions{yes: true, keepBinary: true, keepConfig: true}, scriptSource(binary)); err != nil {
		t.Fatalf("uninstall: %v\n%s", err, said)
	}
	configPath, _ := config.Path()
	if !exists(t, configPath) || !exists(t, binary) {
		t.Error("the configuration or binary went despite --keep-config and --keep-binary")
	}
	if skillInstalled(t, filepath.Join(home, ".agents", "skills"), skillName) {
		t.Error("the skill stayed")
	}
}

func TestUninstallRemovesAPackageThroughItsPackageManager(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("the npm global layout here is the Unix one")
	}
	_, _ = installedMachine(t)
	prefix := t.TempDir()
	binary := filepath.Join(prefix, "lib", "node_modules", "@brokkai", "slopcop", "native", "x", "slopcop")
	writeTestFile(t, binary, "binary")
	writeTestFile(t, filepath.Join(prefix, "bin", "slopcop"), "shim")
	var ran [][]string
	source := uninstallSource{
		executable: binary,
		run: func(_ context.Context, _, _ io.Writer, _, argv []string) error {
			ran = append(ran, argv)
			return os.Remove(binary)
		},
		removeBinary: func(string) (string, error) { t.Error("a package's binary was deleted directly"); return "", nil },
	}
	if said, err := uninstallWith(t, uninstallOptions{yes: true}, source); err != nil {
		t.Fatalf("uninstall: %v\n%s", err, said)
	}
	want := [][]string{{"npm", "uninstall", "--global", "--prefix", prefix, "@brokkai/slopcop"}}
	if !reflect.DeepEqual(ran, want) {
		t.Errorf("ran %q, want %q", ran, want)
	}

	// A package manager that leaves the binary in place has not removed it.
	writeTestFile(t, binary, "binary")
	source.run = func(context.Context, io.Writer, io.Writer, []string, []string) error { return nil }
	if _, err := uninstallWith(t, uninstallOptions{yes: true, keepConfig: true}, source); err == nil || !strings.Contains(err.Error(), "still at") {
		t.Errorf("uninstall that left the binary = %v, want an error", err)
	}
}

func TestUninstallLeavesBinariesThatAreNotItsToRemove(t *testing.T) {
	root := t.TempDir()
	npx := filepath.Join(root, "_npx", "abc", "node_modules", "@brokkai", "slopcop", "native", "x", "slopcop")
	devBuild := filepath.Join(root, "slopcop-dev")
	project := filepath.Join(root, "app", "node_modules", "@brokkai", "slopcop", "native", "x", "slopcop")
	writeTestFile(t, filepath.Join(root, "app", "package.json"), "{}")
	for _, test := range []struct {
		executable string
		skip       bool
	}{
		{npx, true},
		{devBuild, true},
		{project, false},
	} {
		writeTestFile(t, test.executable, "binary")
		plan := planBinary(uninstallSource{executable: test.executable}, "v0.0.40")
		if plan.remove || plan.argv != nil {
			t.Errorf("%s would be removed: %+v", test.executable, plan)
		}
		if test.skip && plan.skip == "" || !test.skip && plan.problem == nil {
			t.Errorf("%s: plan %+v does not say why it stays", test.executable, plan)
		}
	}
}

func TestThePathLineStaysWhileItsFolderHoldsOtherPrograms(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("install.ps1 changes the user Path, not a profile")
	}
	dir := t.TempDir()
	binary := filepath.Join(dir, "slopcop")
	writeTestFile(t, binary, "binary")
	writeTestFile(t, filepath.Join(dir, "other-tool"), "binary")
	profile := filepath.Join(t.TempDir(), ".profile")
	writeTestFile(t, profile, fmt.Sprintf(installerPathBlock, dir))
	if plan := planBinary(uninstallSource{executable: binary, profiles: []string{profile}}, "v0.0.40"); !plan.remove || plan.pathDir != "" {
		t.Errorf("plan = %+v; want the binary removed and the PATH line kept", plan)
	}
}

func TestUninstallLeavesABuildThatIsNotARelease(t *testing.T) {
	binary := filepath.Join(t.TempDir(), "slopcop")
	writeTestFile(t, binary, "binary")
	if plan := planBinary(uninstallSource{executable: binary}, "dev"); plan.remove || plan.skip == "" {
		t.Errorf("a dev build named slopcop: plan %+v, want it left in place", plan)
	}
}

func TestUninstallRemovesAHookLeftHalfInstalled(t *testing.T) {
	home, binary := installedMachine(t)
	settings := filepath.Join(home, ".claude", "settings.json")
	// Keep only the Stop hook: Find then counts no complete hook or gate.
	data, err := os.ReadFile(settings)
	if err != nil {
		t.Fatal(err)
	}
	var parsed map[string]any
	if err := json.Unmarshal(data, &parsed); err != nil {
		t.Fatal(err)
	}
	hooks := parsed["hooks"].(map[string]any)
	for event := range hooks {
		if event != "Stop" {
			delete(hooks, event)
		}
	}
	data, _ = json.Marshal(parsed)
	writeTestFile(t, settings, string(data))
	if found := agenthooks.Find()["claude"]; found.Gate {
		t.Fatalf("the test left the gate in place: %+v", found)
	}
	if said, err := uninstallWith(t, uninstallOptions{yes: true}, scriptSource(binary)); err != nil {
		t.Fatalf("uninstall: %v\n%s", err, said)
	}
	if got := agenthooks.Holding(); len(got) != 0 {
		t.Errorf("SlopCop handlers remain in %v", got)
	}
}

func TestUninstallRemovesALegacyRepositorySkill(t *testing.T) {
	_, binary := installedMachine(t)
	repo := testInitRepo(t)
	t.Chdir(repo)
	files, err := bundledSkillFiles(skillName)
	if err != nil {
		t.Fatal(err)
	}
	legacy := filepath.Join(repo, ".claude", "skills", skillName)
	if err := writeSkill(legacy, files, "v0.0.17"); err != nil {
		t.Fatal(err)
	}
	// An edited one stays where it is, like an edited user-level skill.
	edited := filepath.Join(repo, ".agents", "skills", skillName)
	if err := writeSkill(edited, files, "v0.0.17"); err != nil {
		t.Fatal(err)
	}
	writeTestFile(t, filepath.Join(edited, "NOTES.md"), "ours")
	said, err := uninstallWith(t, uninstallOptions{yes: true}, scriptSource(binary))
	if err != nil {
		t.Fatalf("uninstall: %v\n%s", err, said)
	}
	if exists(t, legacy) {
		t.Errorf("the legacy skill in the checkout is still there:\n%s", said)
	}
	if !exists(t, filepath.Join(edited, "NOTES.md")) {
		t.Errorf("the edited legacy skill was removed:\n%s", said)
	}
}

func TestUninstallLeavesASkillGitTracks(t *testing.T) {
	home, binary := installedMachine(t)
	// A home directory kept in Git, with one of the skills init wrote
	// committed to it.
	tracked := filepath.Join(home, ".claude", "skills", skillName)
	if !exists(t, filepath.Join(tracked, skillFileName)) {
		t.Fatalf("init did not write %s", tracked)
	}
	gitAt(t, home, "init")
	gitAt(t, home, "add", "--", filepath.Join(".claude", "skills", skillName))
	said, err := uninstallWith(t, uninstallOptions{yes: true}, scriptSource(binary))
	if err != nil {
		t.Fatalf("uninstall: %v\n%s", err, said)
	}
	if !exists(t, filepath.Join(tracked, skillFileName)) {
		t.Errorf("uninstall removed the skill Git tracks:\n%s", said)
	}
	if !strings.Contains(said, "is tracked by Git, so it stays") {
		t.Errorf("uninstall did not say the tracked skill stays:\n%s", said)
	}
	if !exists(t, filepath.Join(home, ".claude", "skills", skillRecordName)) {
		t.Error("the record beside the tracked skill was removed")
	}
	if exists(t, filepath.Join(home, ".agents", "skills", skillName)) {
		t.Errorf("the untracked skill is still there:\n%s", said)
	}
}

func TestUninstallLeavesASkillGitTracksThroughASymlink(t *testing.T) {
	home, binary := installedMachine(t)
	// ~/.claude is a link into a dotfiles repository that tracks a skill.
	dotfiles := testInitRepo(t)
	claude := filepath.Join(home, ".claude")
	if err := os.Rename(claude, filepath.Join(dotfiles, "claude")); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(filepath.Join(dotfiles, "claude"), claude); err != nil {
		t.Skipf("symlinks: %v", err)
	}
	gitAt(t, dotfiles, "add", "--", filepath.Join("claude", "skills", skillName))
	said, err := uninstallWith(t, uninstallOptions{yes: true}, scriptSource(binary))
	if err != nil {
		t.Fatalf("uninstall: %v\n%s", err, said)
	}
	if !exists(t, filepath.Join(dotfiles, "claude", "skills", skillName, skillFileName)) {
		t.Errorf("uninstall removed the skill Git tracks through the link:\n%s", said)
	}
}

func TestUninstallRunInAHomeKeptInGitLeavesTheTrackedSkill(t *testing.T) {
	home, binary := installedMachine(t)
	// The checkout uninstall runs in is the home directory, so its skills
	// are found as legacy repository skills and as user-level ones.
	tracked := filepath.Join(home, ".claude", "skills", skillName)
	gitAt(t, home, "init")
	gitAt(t, home, "add", "--", filepath.Join(".claude", "skills", skillName))
	t.Chdir(home)
	said, err := uninstallWith(t, uninstallOptions{yes: true}, scriptSource(binary))
	if err != nil {
		t.Fatalf("uninstall: %v\n%s", err, said)
	}
	if !exists(t, filepath.Join(tracked, skillFileName)) {
		t.Errorf("uninstall removed the skill the home repository tracks:\n%s", said)
	}
	untracked := filepath.Join(home, ".agents", "skills", skillName)
	if n := strings.Count(said, "- the skill at "+untracked+"\n"); n != 1 {
		t.Errorf("uninstall listed the untracked skill %d times:\n%s", n, said)
	}
}

func TestUninstallLeavesASkillThatIsALink(t *testing.T) {
	home, binary := installedMachine(t)
	// Someone linked the skill folder to a copy of their own.
	link := filepath.Join(home, ".claude", "skills", skillName)
	theirs := filepath.Join(t.TempDir(), skillName)
	if err := os.Rename(link, theirs); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(theirs, link); err != nil {
		t.Skipf("symlinks: %v", err)
	}
	said, err := uninstallWith(t, uninstallOptions{yes: true}, scriptSource(binary))
	if err != nil {
		t.Fatalf("uninstall: %v\n%s", err, said)
	}
	if !exists(t, filepath.Join(theirs, skillFileName)) || !exists(t, link) {
		t.Errorf("uninstall removed the linked skill:\n%s", said)
	}
	if !strings.Contains(said, "is a link someone made, so it stays") {
		t.Errorf("uninstall did not say the linked skill stays:\n%s", said)
	}
	if exists(t, binary) {
		t.Errorf("uninstall stopped before the binary:\n%s", said)
	}
}

func TestUninstallNamesASettingsFileItCannotRead(t *testing.T) {
	home := isolateAgentHome(t)
	t.Chdir(t.TempDir())
	writeTestFile(t, filepath.Join(home, ".claude", "settings.json"), "{ not json")
	said, err := uninstallWith(t, uninstallOptions{yes: true, keepBinary: true}, scriptSource(""))
	if err == nil || !strings.Contains(err.Error(), "settings.json") {
		t.Errorf("uninstall = %v, want an error naming the unreadable settings file\n%s", err, said)
	}
}

// With nothing else of SlopCop's here, uninstall must still try a legacy
// settings file it cannot read, rather than say nothing is installed.
func TestUninstallNamesALegacySettingsFileItCannotRead(t *testing.T) {
	isolateAgentHome(t)
	repo := gitAt(t, testInitRepo(t), "rev-parse", "--show-toplevel")
	t.Chdir(repo)
	settings := filepath.Join(repo, ".claude", "settings.local.json")
	writeTestFile(t, settings, "{ not json")
	said, err := uninstallWith(t, uninstallOptions{yes: true, keepBinary: true}, scriptSource(""))
	if err == nil || !strings.Contains(err.Error(), "settings.local.json") {
		t.Errorf("uninstall = %v, want an error naming the unreadable settings file\n%s", err, said)
	}
	if !strings.Contains(said, "which cannot be read") || strings.Contains(said, "slopcop: uninstalled") {
		t.Errorf("uninstall said:\n%s", said)
	}
}

func TestRemoveHooksCleansTheCheckoutDespiteABrokenUserFile(t *testing.T) {
	home := isolateAgentHome(t)
	writeTestFile(t, filepath.Join(home, ".claude", "settings.json"), "{ not json")
	repo := gitAt(t, testInitRepo(t), "rev-parse", "--show-toplevel")
	settings := filepath.Join(repo, ".claude", "settings.local.json")
	writeTestFile(t, settings, `{"hooks":{"Stop":[{"hooks":[{"type":"command","command":"slopcop hook claude || true"}]}]}}`)
	code, _, stderr := runCLI(t, "init", "--remove-hooks", "--root", repo)
	if code == 0 || !strings.Contains(stderr, "settings.json") {
		t.Errorf("init --remove-hooks exited %d: %s", code, stderr)
	}
	if data, err := os.ReadFile(settings); err != nil || strings.Contains(string(data), "slopcop hook") {
		t.Errorf("the legacy hook is still there: %s, %v", data, err)
	}
}
