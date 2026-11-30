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
// bundled skills as a release from before the record of offered skills left
// them: current files under that release's stamp, and no record.
func installedByAnEarlierRelease(t *testing.T, skillsDir string, names ...string) {
	t.Helper()
	for _, name := range names {
		files, err := bundledSkillFiles(name)
		if err != nil {
			t.Fatal(err)
		}
		if err := writeSkill(filepath.Join(skillsDir, name), files, "v0.0.29"); err != nil {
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

func runInit(t *testing.T, version string, flags ...string) {
	t.Helper()
	var stdout, stderr bytes.Buffer
	args := append([]string{"init", "--no-reviewers", "--no-hooks"}, flags...)
	if code := execute(context.Background(), args, version, &stdout, &stderr); code != 0 {
		t.Fatalf("%v exited %d: %s", args, code, stderr.String())
	}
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
		if stamp, stamped := readSkillStamp(dir); !stamped || stamp.Version != "v0.0.99" {
			t.Errorf("%s: stamp %+v, %v", dir, stamp, stamped)
		}
		// The directory now records the whole bundle.
		if offered, recorded, _ := readSkillRecord(skillsDir); !recorded || !reflect.DeepEqual(offered, wholeBundleOffered()) {
			t.Errorf("%s: record %v, %v", skillsDir, offered, recorded)
		}
	}
	for _, name := range []string{auditSkillName, buildOrAdoptSkillName} {
		if skillInstalled(t, codex, name) {
			t.Errorf("the sync wrote a Codex-specific %s", name)
		}
	}
	if stamp, _ := readSkillStamp(filepath.Join(codex, skillName)); stamp.Version != "v0.0.99" {
		t.Errorf("Codex-specific stamp: %+v", stamp)
	}
	if _, recorded, _ := readSkillRecord(codex); recorded {
		t.Error("a record was written where nothing is installed")
	}

	if again, said := syncAs(t, repo, "v0.0.99"); len(again) != 0 || said != "" {
		t.Errorf("a second run wrote %v and said %q", again, said)
	}
}

// TestARemovedSkillStaysRemoved covers the other reading of an absent skill:
// one the directory was offered is one the user took out, and no later run or
// release puts it back. An older slopcop run in between, which rewrites the
// skills' stamps, does not make it new again.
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
	// What an older release's sync does to the two skills it knows.
	installedByAnEarlierRelease(t, skillsDir, skillName, auditSkillName)
	if updates, said := syncAs(t, repo, "v0.0.100"); len(updates) != 0 || said != "" {
		t.Errorf("after an older release ran: wrote %v and said %q", updates, said)
	}
	// The main skill stays removed like any other.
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
}

// TestARecordThatCannotBeReadIsNotTakenForNone damages the record of a
// directory a skill was removed from. Read as no record, it would make that
// skill new again; the sync instead says the record cannot be read, installs
// nothing and leaves the file for the user.
func TestARecordThatCannotBeReadIsNotTakenForNone(t *testing.T) {
	home := isolateAgentHome(t)
	repo := testInitRepo(t)
	skillsDir := filepath.Join(home, ".agents/skills")
	installedByAnEarlierRelease(t, skillsDir, skillName, auditSkillName)
	record := filepath.Join(skillsDir, skillRecordName)
	if err := os.WriteFile(record, []byte("{not json"), 0o644); err != nil {
		t.Fatal(err)
	}
	var out, errOut bytes.Buffer
	if updates := syncSkillAndReport(&out, &errOut, repo, "v0.0.99"); len(updates) != 0 || !strings.Contains(errOut.String(), "could not install the slopcop skills: read "+record) {
		t.Fatalf("updates %+v, err %q", updates, errOut.String())
	}
	if data, _ := os.ReadFile(record); string(data) != "{not json" || skillInstalled(t, skillsDir, buildOrAdoptSkillName) {
		t.Errorf("the sync wrote past a record it could not read: %q", data)
	}
}

// TestRecordOfferedKeepsWhatAnotherRunRecorded has another run of slopcop
// write the record between this one's read of the directory and its own
// write: the names that run recorded are kept.
func TestRecordOfferedKeepsWhatAnotherRunRecorded(t *testing.T) {
	skillsDir := t.TempDir()
	state, err := readInstalledSkills(skillsDir)
	if err != nil {
		t.Fatal(err)
	}
	if err := writeSkillRecord(skillsDir, []string{"slopcop", "slopcop-later"}); err != nil {
		t.Fatal(err)
	}
	if err := recordOffered(skillsDir, state, []string{buildOrAdoptSkillName}); err != nil {
		t.Fatal(err)
	}
	want := []string{"slopcop", "slopcop-audit", "slopcop-build-or-adopt", "slopcop-later"}
	if offered, _, _ := readSkillRecord(skillsDir); !reflect.DeepEqual(offered, want) {
		t.Errorf("record %v, want %v", offered, want)
	}
}

// TestASkillRemovedBeforeTheRecordStaysRemoved reads a directory without a
// record as offered the two skills of the releases that kept none: the audit
// skill missing there was removed, and only the skill those releases did not
// have is new.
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
	runInit(t, "v0.0.99")
	repo := testInitRepo(t)
	skillsDirs := []string{filepath.Join(home, ".agents/skills"), filepath.Join(home, ".claude/skills")}
	for _, skillsDir := range skillsDirs {
		if offered, _, _ := readSkillRecord(skillsDir); !reflect.DeepEqual(offered, wholeBundleOffered()) {
			t.Errorf("%s: record %v", skillsDir, offered)
		}
		if err := os.RemoveAll(filepath.Join(skillsDir, buildOrAdoptSkillName)); err != nil {
			t.Fatal(err)
		}
	}
	if updates, said := syncAs(t, repo, "v0.0.99"); len(updates) != 0 || said != "" {
		t.Fatalf("the sync wrote %v and said %q", updates, said)
	}
	runInit(t, "v0.0.99")
	for _, skillsDir := range skillsDirs {
		if !skillInstalled(t, skillsDir, buildOrAdoptSkillName) {
			t.Errorf("init did not put the skill back in %s", skillsDir)
		}
	}
}

// TestInitAfterAnUpgradeRecordsWhatItOffered reruns init over an earlier
// release's skills, which installs the new one, and then removes that skill
// before any check runs. Init leaves the skills already there exactly as
// they were, one written by hand included, and the removed skill stays out.
func TestInitAfterAnUpgradeRecordsWhatItOffered(t *testing.T) {
	home := isolateAgentHome(t)
	agents, claude := filepath.Join(home, ".agents/skills"), filepath.Join(home, ".claude/skills")
	installedByAnEarlierRelease(t, agents, skillName, auditSkillName)
	byHand := filepath.Join(claude, skillName)
	makeHarness(t, byHand)
	if err := os.WriteFile(filepath.Join(byHand, skillFileName), []byte("mine\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	before, err := os.ReadFile(filepath.Join(agents, skillName, skillStampName))
	if err != nil {
		t.Fatal(err)
	}
	runInit(t, "v0.0.99")
	if after, _ := os.ReadFile(filepath.Join(agents, skillName, skillStampName)); !bytes.Equal(after, before) {
		t.Errorf("init changed the stamp of a skill it left alone: %s", after)
	}
	if entries, _ := os.ReadDir(byHand); len(entries) != 1 {
		t.Errorf("init wrote into a skill written by hand: %v", entries)
	}
	for _, skillsDir := range []string{agents, claude} {
		if offered, _, _ := readSkillRecord(skillsDir); !reflect.DeepEqual(offered, wholeBundleOffered()) {
			t.Errorf("%s: record %v", skillsDir, offered)
		}
		for _, name := range []string{auditSkillName, buildOrAdoptSkillName} {
			if skillsDir == agents && name == auditSkillName {
				continue
			}
			if err := os.RemoveAll(filepath.Join(skillsDir, name)); err != nil {
				t.Fatal(err)
			}
		}
	}
	syncAs(t, testInitRepo(t), "v0.0.99")
	if skillInstalled(t, agents, buildOrAdoptSkillName) {
		t.Error("the removed skill came back")
	}
	for _, name := range []string{auditSkillName, buildOrAdoptSkillName} {
		if skillInstalled(t, claude, name) {
			t.Errorf("%s came back next to the skill written by hand", name)
		}
	}
}

// TestAFailedInitRecordsNothing stops init before it has written the new
// skill. The directory must not say the skill was offered, or the sync would
// take it for removed and never install it.
func TestAFailedInitRecordsNothing(t *testing.T) {
	if runtime.GOOS == "windows" || os.Geteuid() == 0 {
		t.Skip("needs a directory that refuses new entries")
	}
	home := isolateAgentHome(t)
	skillsDir := filepath.Join(home, ".agents/skills")
	installedByAnEarlierRelease(t, skillsDir, skillName, auditSkillName)
	if err := os.Chmod(skillsDir, 0o555); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = os.Chmod(skillsDir, 0o755) })
	var stdout, stderr bytes.Buffer
	if code := execute(context.Background(), []string{"init", "--no-reviewers", "--no-hooks"}, "v0.0.99", &stdout, &stderr); code == 0 {
		t.Fatalf("init wrote into a read-only directory: %s", stdout.String())
	}
	if err := os.Chmod(skillsDir, 0o755); err != nil {
		t.Fatal(err)
	}
	if offered, recorded, _ := readSkillRecord(skillsDir); recorded {
		t.Errorf("a failed init recorded %v", offered)
	}
	if updates, _ := syncAs(t, testInitRepo(t), "v0.0.99"); !reflect.DeepEqual(updates, []string{filepath.Join(skillsDir, buildOrAdoptSkillName)}) {
		t.Fatalf("the sync wrote %v", updates)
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
			if _, recorded, _ := readSkillRecord(skillsDir); recorded {
				t.Fatalf("%s: a record was written in %s", when, skillsDir)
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

	runInit(t, "v0.0.99", "--no-skill")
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
		if stamp, _ := readSkillStamp(filepath.Join(skillsDir, skillName)); stamp.Version != "v0.0.29" {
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
		files := []skillFile{{relative: skillFileName, data: []byte("an older skill\n")}}
		if err := writeSkill(filepath.Join(skillsDir, skillName), files, "v0.0.17"); err != nil {
			t.Fatal(err)
		}
		installedByAnEarlierRelease(t, skillsDir, auditSkillName)
	}
	updates, _ := syncAs(t, repo, "v0.0.99")
	want := []string{filepath.Join(repo, ".claude/skills", skillName), filepath.Join(repo, ".agents/skills", skillName)}
	if !reflect.DeepEqual(updates, want) {
		t.Fatalf("updates %v, want the two older copies %v", updates, want)
	}
	for _, harness := range []string{".agents", ".claude"} {
		skillsDir := filepath.Join(repo, harness, "skills")
		if _, recorded, _ := readSkillRecord(skillsDir); recorded || skillInstalled(t, skillsDir, buildOrAdoptSkillName) {
			t.Errorf("the sync added to the checkout's %s", harness)
		}
	}
}

// homeInGit makes the home directory a checkout, as a home kept in Git is,
// and returns it under the path Git gives it.
func homeInGit(t *testing.T) string {
	t.Helper()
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
	return repo
}

// TestSyncAddsNoSkillNextToATrackedCopy covers a home directory kept in Git,
// checked as the repository: a user-level skill Git tracks is the user's to
// change, so nothing is installed next to it either.
func TestSyncAddsNoSkillNextToATrackedCopy(t *testing.T) {
	repo := homeInGit(t)
	skillsDir := filepath.Join(repo, ".agents/skills")
	installedByAnEarlierRelease(t, skillsDir, skillName, auditSkillName)
	gitAt(t, repo, "add", "-f", ".agents/skills/slopcop/SKILL.md")
	if updates, said := syncAs(t, repo, "v0.0.99"); len(updates) != 0 || said != "" {
		t.Fatalf("the sync wrote %v and said %q", updates, said)
	}
	if _, recorded, _ := readSkillRecord(skillsDir); recorded || skillInstalled(t, skillsDir, buildOrAdoptSkillName) {
		t.Error("the sync added to a directory with a tracked copy")
	}
	if stamp, _ := readSkillStamp(filepath.Join(skillsDir, skillName)); stamp.Version != "v0.0.29" {
		t.Errorf("the tracked copy's stamp changed: %+v", stamp)
	}
}

// TestSyncLeavesATrackedFolderOfTheNewSkillsName covers the same home
// directory with a tracked folder where the new skill would go, holding no
// skill: it is the user's, and the skill is not written into it.
func TestSyncLeavesATrackedFolderOfTheNewSkillsName(t *testing.T) {
	repo := homeInGit(t)
	skillsDir := filepath.Join(repo, ".agents/skills")
	installedByAnEarlierRelease(t, skillsDir, skillName, auditSkillName)
	notes := filepath.Join(skillsDir, buildOrAdoptSkillName, "notes.md")
	makeHarness(t, filepath.Dir(notes))
	if err := os.WriteFile(notes, []byte("mine\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	gitAt(t, repo, "add", "-f", ".agents/skills/slopcop-build-or-adopt/notes.md")
	for range 2 {
		if updates, said := syncAs(t, repo, "v0.0.99"); len(updates) != 0 || said != "" {
			t.Fatalf("the sync wrote %v and said %q", updates, said)
		}
	}
	if data, _ := os.ReadFile(notes); string(data) != "mine\n" || skillInstalled(t, skillsDir, buildOrAdoptSkillName) {
		t.Errorf("the tracked folder was written: %q", data)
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

// TestAWriteCutShortLeavesNoTrace covers the stamp's and the record's own
// writes: they leave no temporary file, and a stamp's that a killed run left
// is not taken for a local edit.
func TestAWriteCutShortLeavesNoTrace(t *testing.T) {
	home := isolateAgentHome(t)
	repo := testInitRepo(t)
	skillsDir := filepath.Join(home, ".agents/skills")
	installedByAnEarlierRelease(t, skillsDir, bundledSkillNames...)
	leftover := filepath.Join(skillsDir, skillName, skillStampTemp+"123")
	if err := os.WriteFile(leftover, []byte("{"), 0o644); err != nil {
		t.Fatal(err)
	}
	if updates, said := syncAs(t, repo, "v0.0.99"); len(updates) != 0 || said != "" {
		t.Fatalf("the sync wrote %v and said %q", updates, said)
	}
	if stamp, stamped := readSkillStamp(filepath.Join(skillsDir, auditSkillName)); !stamped || stamp.Version != "v0.0.99" {
		t.Errorf("stamp: %+v, %v", stamp, stamped)
	}
	if _, recorded, _ := readSkillRecord(skillsDir); !recorded {
		t.Error("no record was written")
	}
	for _, dir := range []string{skillsDir, filepath.Join(skillsDir, auditSkillName)} {
		entries, err := os.ReadDir(dir)
		if err != nil {
			t.Fatal(err)
		}
		for _, entry := range entries {
			if strings.HasPrefix(entry.Name(), skillStampTemp) || strings.HasPrefix(entry.Name(), skillRecordName+".") {
				t.Errorf("a write left %s in %s", entry.Name(), dir)
			}
		}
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
// folder of the skill's name that holds something else gets the skill, and a
// copy of what it held is kept. Neither leaves its staging folder behind.
func TestInstallNewSkillIsWholeOrNotAtAll(t *testing.T) {
	isolateAgentHome(t)
	skillsDir := t.TempDir()
	files, err := bundledSkillFiles(buildOrAdoptSkillName)
	if err != nil {
		t.Fatal(err)
	}
	dir := filepath.Join(skillsDir, buildOrAdoptSkillName)
	update, installed, err := installNewSkill(dir, files, "v0.0.99")
	if err != nil || !installed || update.Dir != dir || update.From != "" || update.Backup != "" {
		t.Fatalf("installNewSkill = %+v, %v, %v", update, installed, err)
	}
	if info, err := os.Stat(dir); err != nil || runtime.GOOS != "windows" && info.Mode().Perm()&0o055 != 0o055 {
		t.Errorf("skill folder: %v, %v", info, err)
	}
	if stamp, stamped := readSkillStamp(dir); !stamped || stamp.Version != "v0.0.99" {
		t.Errorf("stamp: %+v, %v", stamp, stamped)
	}

	// The other run's skill is already there.
	if _, installed, err := installNewSkill(dir, files, "v0.0.100"); err != nil || installed {
		t.Fatalf("a second install = %v, %v, want nothing written", installed, err)
	}
	if stamp, _ := readSkillStamp(dir); stamp.Version != "v0.0.99" {
		t.Errorf("the second install rewrote the first: %+v", stamp)
	}

	occupied := filepath.Join(skillsDir, auditSkillName)
	if err := os.MkdirAll(filepath.Join(occupied, "agents"), 0o755); err != nil {
		t.Fatal(err)
	}
	// One of the folder's files is where a bundled one goes.
	if err := os.WriteFile(filepath.Join(occupied, "agents", "openai.yaml"), []byte("mine\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	update, installed, err = installNewSkill(occupied, files, "v0.0.99")
	if err != nil || !installed || update.From != "" || update.Backup == "" {
		t.Fatalf("install into an occupied folder = %+v, %v, %v", update, installed, err)
	}
	if data, err := os.ReadFile(filepath.Join(update.Backup, "agents", "openai.yaml")); err != nil || string(data) != "mine\n" {
		t.Errorf("backup: %q, %v", data, err)
	}
	if notice := skillNotice(update); !strings.Contains(notice, "a folder of that name held other files; a copy is at "+update.Backup) {
		t.Errorf("notice %q does not say where the copy is", notice)
	}
	if !skillInstalled(t, skillsDir, auditSkillName) {
		t.Error("the occupied folder did not get the skill")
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
