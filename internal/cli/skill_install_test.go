package cli

import (
	"bytes"
	"context"
	"os"
	"path/filepath"
	"reflect"
	"runtime"
	"strings"
	"testing"
)

// installedByAnEarlierRelease lays out, in a skills directory, the named
// bundled skills as a release from before the offered record left them:
// current files under a stamp that names no skills.
func installedByAnEarlierRelease(t *testing.T, skillsDir string, names ...string) {
	t.Helper()
	for _, name := range names {
		files, err := bundledSkillFiles(name)
		if err != nil {
			t.Fatal(err)
		}
		if err := writeSkill(filepath.Join(skillsDir, name), files, "v0.0.29", nil); err != nil {
			t.Fatal(err)
		}
	}
}

// wholeBundleOffered is the record of a directory offered every bundled skill.
func wholeBundleOffered() []string {
	offered := map[string]bool{}
	for _, name := range bundledSkillNames {
		offered[name] = true
	}
	return sortedNames(offered)
}

func skillInstalled(t *testing.T, skillsDir, name string) bool {
	t.Helper()
	_, err := os.Stat(filepath.Join(skillsDir, name, skillFileName))
	if err != nil && !os.IsNotExist(err) {
		t.Fatal(err)
	}
	return err == nil
}

// syncAs runs the check's sync as a build with version, and fails on anything
// it says on the error stream.
func syncAs(t *testing.T, repo, version string) (updates []string, said string) {
	t.Helper()
	var out, errOut bytes.Buffer
	for _, update := range syncSkillAndReport(&out, &errOut, repo, version) {
		updates = append(updates, update.Dir)
	}
	if errOut.Len() != 0 {
		t.Fatalf("sync as %s failed: %s", version, errOut.String())
	}
	return updates, out.String()
}

// TestReleaseInstallsASkillAddedSinceInit is the upgrade this is for: init
// ran on a release with two skills, and the first check of a release with a
// third installs it next to them, in each directory init wrote, and says so.
func TestReleaseInstallsASkillAddedSinceInit(t *testing.T) {
	home := isolateAgentHome(t)
	repo := testInitRepo(t)
	agents, claude, codex := filepath.Join(home, ".agents/skills"), filepath.Join(home, ".claude/skills"), filepath.Join(home, ".codex/skills")
	installedByAnEarlierRelease(t, agents, skillName, auditSkillName)
	installedByAnEarlierRelease(t, claude, skillName, auditSkillName)
	// A Codex-specific copy from the releases that wrote one is only kept
	// current: Codex reads the shared directory too, and would list a second
	// copy of the new skill.
	installedByAnEarlierRelease(t, codex, skillName)

	var out, errOut bytes.Buffer
	updates := syncSkillAndReport(&out, &errOut, repo, "v0.0.99")
	if errOut.Len() != 0 {
		t.Fatal(errOut.String())
	}
	files, err := bundledSkillFiles(buildOrAdoptSkillName)
	if err != nil {
		t.Fatal(err)
	}
	wantChanged := changedSkillFiles(nil, files)
	if len(updates) != 2 {
		t.Fatalf("updates: %+v", updates)
	}
	for i, skillsDir := range []string{agents, claude} {
		dir := filepath.Join(skillsDir, buildOrAdoptSkillName)
		if update := updates[i]; update.Dir != dir || update.From != "" || update.To != "v0.0.99" || update.Backup != "" || !reflect.DeepEqual(update.Changed, wantChanged) {
			t.Errorf("update %d: %+v, want an install of %s", i, update, dir)
		}
		want := "slopcop: installed the slopcop-build-or-adopt skill at " + dir + ": slopcop has added it since the skills here were installed. Read its SKILL.md to see when to use it. Release notes: " + releaseNotesURL + "v0.0.99\n"
		if !strings.Contains(out.String(), want) {
			t.Errorf("notice %q lacks %q", out.String(), want)
		}
		for _, file := range files {
			data, err := os.ReadFile(filepath.Join(dir, file.relative))
			if err != nil || !bytes.Equal(data, file.data) {
				t.Errorf("%s/%s was not installed: %v", dir, file.relative, err)
			}
		}
		// Every skill in the directory now records the whole bundle.
		for _, name := range bundledSkillNames {
			if stamp, stamped := readSkillStamp(filepath.Join(skillsDir, name)); !stamped || stamp.Version != "v0.0.99" || !reflect.DeepEqual(stamp.Offered, wholeBundleOffered()) {
				t.Errorf("%s/%s: stamp %+v, %v", skillsDir, name, stamp, stamped)
			}
		}
	}
	for _, name := range []string{auditSkillName, buildOrAdoptSkillName} {
		if skillInstalled(t, codex, name) {
			t.Errorf("the sync wrote a Codex-specific %s", name)
		}
	}
	if stamp, _ := readSkillStamp(filepath.Join(codex, skillName)); stamp.Version != "v0.0.99" || len(stamp.Offered) != 0 {
		t.Errorf("Codex-specific stamp: %+v", stamp)
	}

	if again, said := syncAs(t, repo, "v0.0.99"); len(again) != 0 || said != "" {
		t.Errorf("a second run wrote %v and said %q", again, said)
	}
}

// TestARemovedSkillStaysRemoved covers the other reading of an absent skill:
// one the directory was offered is one the user took out, and no later run or
// release puts it back.
func TestARemovedSkillStaysRemoved(t *testing.T) {
	home := isolateAgentHome(t)
	repo := testInitRepo(t)
	skillsDir := filepath.Join(home, ".agents/skills")
	installedByAnEarlierRelease(t, skillsDir, skillName, auditSkillName)
	if updates, _ := syncAs(t, repo, "v0.0.99"); len(updates) != 1 {
		t.Fatalf("the new skill was not installed: %v", updates)
	}

	if err := os.RemoveAll(filepath.Join(skillsDir, buildOrAdoptSkillName)); err != nil {
		t.Fatal(err)
	}
	for _, version := range []string{"v0.0.99", "v0.0.100", "v0.0.100"} {
		if updates, said := syncAs(t, repo, version); len(updates) != 0 || said != "" {
			t.Errorf("%s wrote %v and said %q", version, updates, said)
		}
		if skillInstalled(t, skillsDir, buildOrAdoptSkillName) {
			t.Fatalf("the removed skill came back with %s", version)
		}
	}
	// The record is in every skill's stamp, so it outlives the main skill,
	// which stays removed like any other.
	if err := os.RemoveAll(filepath.Join(skillsDir, skillName)); err != nil {
		t.Fatal(err)
	}
	if updates, said := syncAs(t, repo, "v0.0.101"); len(updates) != 0 || said != "" {
		t.Errorf("wrote %v and said %q", updates, said)
	}
	for _, name := range []string{skillName, buildOrAdoptSkillName} {
		if skillInstalled(t, skillsDir, name) {
			t.Errorf("%s came back", name)
		}
	}
	if stamp, _ := readSkillStamp(filepath.Join(skillsDir, auditSkillName)); stamp.Version != "v0.0.101" || !reflect.DeepEqual(stamp.Offered, wholeBundleOffered()) {
		t.Errorf("the remaining skill's stamp: %+v", stamp)
	}
}

// TestASkillRemovedBeforeTheRecordStaysRemoved reads a stamp without a record
// as its releases' two skills: the audit skill missing next to such a stamp
// was removed, and only the skill those releases did not have is new.
func TestASkillRemovedBeforeTheRecordStaysRemoved(t *testing.T) {
	home := isolateAgentHome(t)
	skillsDir := filepath.Join(home, ".agents/skills")
	installedByAnEarlierRelease(t, skillsDir, skillName)
	updates, _ := syncAs(t, testInitRepo(t), "v0.0.99")
	if !reflect.DeepEqual(updates, []string{filepath.Join(skillsDir, buildOrAdoptSkillName)}) {
		t.Fatalf("updates: %v", updates)
	}
	if skillInstalled(t, skillsDir, auditSkillName) {
		t.Error("the removed audit skill came back")
	}
}

// TestInitRecordsWhatItOffered removes a skill straight after init, before
// any check has run: init's own record keeps the sync from reinstalling it.
// Init run again is the way to get it back.
func TestInitRecordsWhatItOffered(t *testing.T) {
	home := isolateAgentHome(t)
	makeHarness(t, filepath.Join(home, ".claude"))
	runInit := func() {
		t.Helper()
		var stdout, stderr bytes.Buffer
		if code := execute(context.Background(), []string{"init", "--no-reviewers", "--no-hooks"}, "v0.0.99", &stdout, &stderr); code != 0 {
			t.Fatalf("init exited %d: %s", code, stderr.String())
		}
	}
	runInit()
	repo := testInitRepo(t)
	for _, skillsDir := range []string{filepath.Join(home, ".agents/skills"), filepath.Join(home, ".claude/skills")} {
		for _, name := range bundledSkillNames {
			if stamp, _ := readSkillStamp(filepath.Join(skillsDir, name)); !reflect.DeepEqual(stamp.Offered, wholeBundleOffered()) {
				t.Errorf("%s/%s: offered %v", skillsDir, name, stamp.Offered)
			}
		}
		if err := os.RemoveAll(filepath.Join(skillsDir, buildOrAdoptSkillName)); err != nil {
			t.Fatal(err)
		}
	}
	if updates, said := syncAs(t, repo, "v0.0.99"); len(updates) != 0 || said != "" {
		t.Fatalf("the sync wrote %v and said %q", updates, said)
	}
	runInit()
	for _, skillsDir := range []string{filepath.Join(home, ".agents/skills"), filepath.Join(home, ".claude/skills")} {
		if !skillInstalled(t, skillsDir, buildOrAdoptSkillName) {
			t.Errorf("init did not put the skill back in %s", skillsDir)
		}
	}
}

// TestSyncCreatesNoSkillWhereNoneIsInstalled keeps the opt-outs: a machine
// where init never ran or ran with --no-skill, and a login, get no skill, and
// a build that is not a release adds none to the ones installed.
func TestSyncCreatesNoSkillWhereNoneIsInstalled(t *testing.T) {
	home := isolateAgentHome(t)
	makeHarness(t, filepath.Join(home, ".claude"))
	makeHarness(t, filepath.Join(home, ".codex"))
	repo := testInitRepo(t)
	skillsDirs := []string{filepath.Join(home, ".agents/skills"), filepath.Join(home, ".claude/skills"), filepath.Join(home, ".codex/skills")}
	none := func(when string, names ...string) {
		t.Helper()
		for _, skillsDir := range skillsDirs {
			for _, name := range names {
				if skillInstalled(t, skillsDir, name) {
					t.Fatalf("%s: %s is in %s", when, name, skillsDir)
				}
			}
		}
	}
	run := func(args ...string) {
		t.Helper()
		var stdout, stderr bytes.Buffer
		if code := execute(context.Background(), args, "v0.0.99", &stdout, &stderr); code != 0 {
			t.Fatalf("%v exited %d: %s", args, code, stderr.String())
		}
	}

	if updates, said := syncAs(t, repo, "v0.0.99"); len(updates) != 0 || said != "" {
		t.Fatalf("with no init, the sync wrote %v and said %q", updates, said)
	}
	none("init never ran", bundledSkillNames...)

	run("init", "--no-reviewers", "--no-skill", "--no-hooks")
	run(syncSkillsCommandName)
	if updates, _ := syncAs(t, repo, "v0.0.99"); len(updates) != 0 {
		t.Fatalf("after init --no-skill, the sync wrote %v", updates)
	}
	none("init --no-skill", bundledSkillNames...)

	// With the earlier release's skills in place, neither a login nor a
	// build that is not a release adds the new one.
	installedByAnEarlierRelease(t, skillsDirs[0], skillName, auditSkillName)
	installedByAnEarlierRelease(t, skillsDirs[1], skillName, auditSkillName)
	run("login", "--token", "test-token")
	none("login", buildOrAdoptSkillName)
	for _, version := range []string{"dev", "", "v0.0.99-4-gabc1234", "v1.2.3-rc.1"} {
		if updates, said := syncAs(t, repo, version); len(updates) != 0 || said != "" {
			t.Errorf("version %q wrote %v and said %q", version, updates, said)
		}
		none("version "+version, buildOrAdoptSkillName)
	}
	for _, skillsDir := range skillsDirs[:2] {
		if stamp, _ := readSkillStamp(filepath.Join(skillsDir, skillName)); stamp.Version != "v0.0.29" || len(stamp.Offered) != 0 {
			t.Errorf("%s: stamp changed to %+v", skillsDir, stamp)
		}
	}
}

// TestSyncAddsNoSkillToARepository leaves the copies a per-repository release
// wrote into a checkout as they are counted: kept current, never joined by a
// new skill.
func TestSyncAddsNoSkillToARepository(t *testing.T) {
	isolateAgentHome(t)
	repo := testInitRepo(t)
	for _, harness := range []string{".agents", ".claude"} {
		skillsDir := filepath.Join(repo, harness, "skills")
		writeStampedSkill(t, filepath.Join(skillsDir, skillName), "v0.0.17", map[string]string{"SKILL.md": "an older skill\n"})
		installedByAnEarlierRelease(t, skillsDir, auditSkillName)
	}
	updates, _ := syncAs(t, repo, "v0.0.99")
	want := []string{filepath.Join(repo, ".claude/skills", skillName), filepath.Join(repo, ".agents/skills", skillName)}
	if !reflect.DeepEqual(updates, want) {
		t.Fatalf("updates %v, want the two older copies %v", updates, want)
	}
	for _, harness := range []string{".agents", ".claude"} {
		if skillInstalled(t, filepath.Join(repo, harness, "skills"), buildOrAdoptSkillName) {
			t.Errorf("the sync added a skill to the checkout's %s", harness)
		}
	}
}

// TestSyncAddsNoSkillNextToATrackedCopy covers a home directory kept in Git,
// checked as the repository: a user-level skill Git tracks is the user's to
// change, so nothing is installed next to it either.
func TestSyncAddsNoSkillNextToATrackedCopy(t *testing.T) {
	home := isolateAgentHome(t)
	gitAt(t, home, "init")
	// git resolves the checkout's path, which the temporary directory's own
	// name may not be.
	repo := skillRepoRoot(home)
	if repo == "" {
		t.Fatal("the home directory is not a checkout")
	}
	t.Setenv("HOME", repo)
	t.Setenv("USERPROFILE", repo)
	skillsDir := filepath.Join(repo, ".agents/skills")
	installedByAnEarlierRelease(t, skillsDir, skillName, auditSkillName)
	gitAt(t, repo, "add", "-f", ".agents/skills/slopcop/SKILL.md")
	if updates, said := syncAs(t, repo, "v0.0.99"); len(updates) != 0 || said != "" {
		t.Fatalf("the sync wrote %v and said %q", updates, said)
	}
	if skillInstalled(t, skillsDir, buildOrAdoptSkillName) {
		t.Error("a skill was installed next to a tracked copy")
	}
	if stamp, _ := readSkillStamp(filepath.Join(skillsDir, skillName)); stamp.Version != "v0.0.29" {
		t.Errorf("the tracked copy's stamp changed: %+v", stamp)
	}
}

// TestSyncAddsNoSkillNextToACopyTrackedElsewhere is the same home directory
// kept in Git, with the check run in some other repository: the tracked copy
// still keeps a new skill out, on every run.
func TestSyncAddsNoSkillNextToACopyTrackedElsewhere(t *testing.T) {
	home := isolateAgentHome(t)
	gitAt(t, home, "init")
	skillsDir := filepath.Join(home, ".agents/skills")
	installedByAnEarlierRelease(t, skillsDir, skillName, auditSkillName)
	gitAt(t, home, "add", "-f", ".agents/skills/slopcop-audit")
	repo := testInitRepo(t)
	for range 2 {
		if updates, said := syncAs(t, repo, "v0.0.99"); len(updates) != 0 || said != "" {
			t.Fatalf("the sync wrote %v and said %q", updates, said)
		}
		if skillInstalled(t, skillsDir, buildOrAdoptSkillName) {
			t.Fatal("a skill was installed next to a tracked copy")
		}
	}
	// Once Git no longer tracks the copy, the directory is like any other.
	gitAt(t, home, "rm", "-r", "-f", "--cached", "-q", ".agents/skills/slopcop-audit")
	if updates, _ := syncAs(t, repo, "v0.0.99"); !reflect.DeepEqual(updates, []string{filepath.Join(skillsDir, buildOrAdoptSkillName)}) {
		t.Fatalf("updates: %v", updates)
	}
}

// TestInitRecordsWhatItOfferedInTheSkillsAlreadyThere reruns init after an
// upgrade, which installs the new skill, and then removes that skill before
// any check runs. Its stamp went with it, so the record has to be in the
// stamps of the skills init left alone, which keep their version and files.
func TestInitRecordsWhatItOfferedInTheSkillsAlreadyThere(t *testing.T) {
	home := isolateAgentHome(t)
	skillsDir := filepath.Join(home, ".agents/skills")
	installedByAnEarlierRelease(t, skillsDir, skillName, auditSkillName)
	// A skill written by hand has no stamp, and init gives it none.
	byHand := filepath.Join(home, ".claude/skills", skillName)
	makeHarness(t, byHand)
	if err := os.WriteFile(filepath.Join(byHand, skillFileName), []byte("mine\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	before, _ := readSkillStamp(filepath.Join(skillsDir, skillName))
	var stdout, stderr bytes.Buffer
	if code := execute(context.Background(), []string{"init", "--no-reviewers", "--no-hooks"}, "v0.0.99", &stdout, &stderr); code != 0 {
		t.Fatalf("init exited %d: %s", code, stderr.String())
	}
	for _, name := range []string{skillName, auditSkillName} {
		stamp, _ := readSkillStamp(filepath.Join(skillsDir, name))
		if stamp.Version != "v0.0.29" || !reflect.DeepEqual(stamp.Offered, wholeBundleOffered()) {
			t.Errorf("%s: stamp %+v", name, stamp)
		}
		if name == skillName && !reflect.DeepEqual(stamp.Files, before.Files) {
			t.Errorf("init changed the file record: %v", stamp.Files)
		}
	}
	if _, stamped := readSkillStamp(byHand); stamped {
		t.Error("init stamped a skill it did not write")
	}
	if err := os.RemoveAll(filepath.Join(skillsDir, buildOrAdoptSkillName)); err != nil {
		t.Fatal(err)
	}
	updates, _ := syncAs(t, testInitRepo(t), "v0.0.99")
	for _, dir := range updates {
		if dir == filepath.Join(skillsDir, buildOrAdoptSkillName) {
			t.Fatalf("the removed skill came back: %v", updates)
		}
	}
	if skillInstalled(t, skillsDir, buildOrAdoptSkillName) {
		t.Fatal("the removed skill came back")
	}
}

// TestAFailedInstallIsTriedAgain holds the order the record is written in: a
// new skill that could not be written is not recorded as offered, so the next
// run installs it rather than taking it for removed.
func TestAFailedInstallIsTriedAgain(t *testing.T) {
	if runtime.GOOS == "windows" || os.Geteuid() == 0 {
		t.Skip("needs a directory that refuses new entries")
	}
	home := isolateAgentHome(t)
	repo := testInitRepo(t)
	skillsDir := filepath.Join(home, ".agents/skills")
	installedByAnEarlierRelease(t, skillsDir, skillName, auditSkillName)
	if err := os.Chmod(skillsDir, 0o555); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = os.Chmod(skillsDir, 0o755) })
	var out, errOut bytes.Buffer
	if updates := syncSkillAndReport(&out, &errOut, repo, "v0.0.99"); len(updates) != 0 || !strings.Contains(errOut.String(), "could not install the slopcop skills") {
		t.Fatalf("updates %+v, err %q", updates, errOut.String())
	}
	if err := os.Chmod(skillsDir, 0o755); err != nil {
		t.Fatal(err)
	}
	if updates, _ := syncAs(t, repo, "v0.0.99"); !reflect.DeepEqual(updates, []string{filepath.Join(skillsDir, buildOrAdoptSkillName)}) {
		t.Fatalf("the retry wrote %v", updates)
	}
}

// TestSyncSkillsCommandInstallsANewSkill runs the hidden command
// `slopcop update` hands the new binary: a release installs the skill and
// names it on stdout, and a build that is not a release does nothing.
func TestSyncSkillsCommandInstallsANewSkill(t *testing.T) {
	home := isolateAgentHome(t)
	skillsDir := filepath.Join(home, ".agents/skills")
	installedByAnEarlierRelease(t, skillsDir, skillName, auditSkillName)
	var stdout, stderr bytes.Buffer
	if code := execute(context.Background(), []string{syncSkillsCommandName}, "dev", &stdout, &stderr); code != 0 || stdout.Len() != 0 || skillInstalled(t, skillsDir, buildOrAdoptSkillName) {
		t.Fatalf("a dev build: exit %d, stdout %q, stderr %q", code, stdout.String(), stderr.String())
	}
	if code := execute(context.Background(), []string{syncSkillsCommandName}, "v0.0.99", &stdout, &stderr); code != 0 || stderr.Len() != 0 {
		t.Fatalf("exit %d, stderr %q", code, stderr.String())
	}
	if !strings.Contains(stdout.String(), "installed the slopcop-build-or-adopt skill at "+filepath.Join(skillsDir, buildOrAdoptSkillName)) || !skillInstalled(t, skillsDir, buildOrAdoptSkillName) {
		t.Fatalf("stdout %q", stdout.String())
	}
}

// TestInstallNewSkillIsWholeOrNotAtAll covers two checks installing the same
// new skill at once, as an audit's parallel checks do: the second finds the
// first one's skill in place, installs nothing and leaves it as it is. A
// folder of the skill's name that holds something else gets the skill written
// into it. Neither leaves its staging folder behind.
func TestInstallNewSkillIsWholeOrNotAtAll(t *testing.T) {
	skillsDir := t.TempDir()
	files, err := bundledSkillFiles(buildOrAdoptSkillName)
	if err != nil {
		t.Fatal(err)
	}
	dir := filepath.Join(skillsDir, buildOrAdoptSkillName)
	if installed, err := installNewSkill(dir, files, "v0.0.99", wholeBundleOffered()); err != nil || !installed {
		t.Fatalf("installNewSkill = %v, %v", installed, err)
	}
	if info, err := os.Stat(dir); err != nil || runtime.GOOS != "windows" && info.Mode().Perm() != 0o755 {
		t.Errorf("skill folder: %v, %v", info, err)
	}
	if stamp, stamped := readSkillStamp(dir); !stamped || stamp.Version != "v0.0.99" || !reflect.DeepEqual(stamp.Offered, wholeBundleOffered()) {
		t.Errorf("stamp: %+v, %v", stamp, stamped)
	}

	// The other run's skill is already there.
	if installed, err := installNewSkill(dir, files, "v0.0.100", nil); err != nil || installed {
		t.Fatalf("a second install = %v, %v, want nothing written", installed, err)
	}
	if stamp, _ := readSkillStamp(dir); stamp.Version != "v0.0.99" {
		t.Errorf("the second install rewrote the first: %+v", stamp)
	}

	occupied := filepath.Join(skillsDir, auditSkillName)
	if err := os.MkdirAll(occupied, 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(occupied, "notes.md"), []byte("mine\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	if installed, err := installNewSkill(occupied, files, "v0.0.99", nil); err != nil || !installed {
		t.Fatalf("install into an occupied folder = %v, %v", installed, err)
	}
	for _, name := range []string{skillFileName, "notes.md"} {
		if _, err := os.Stat(filepath.Join(occupied, name)); err != nil {
			t.Errorf("occupied folder: %v", err)
		}
	}

	entries, err := os.ReadDir(skillsDir)
	if err != nil {
		t.Fatal(err)
	}
	for _, entry := range entries {
		if entry.Name() != buildOrAdoptSkillName && entry.Name() != auditSkillName {
			t.Errorf("left %s in the skills directory", entry.Name())
		}
	}
}
