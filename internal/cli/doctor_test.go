package cli

import (
	"bytes"
	"context"
	"encoding/json"
	"github.com/BrokkAi/slopcop/internal/config"
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"testing"
)

func doctorJSON(t *testing.T, dir string) setupReport {
	t.Helper()
	code, out, stderr := runCLI(t, "doctor", "--root", dir, "--format", "json")
	if code != 0 {
		t.Fatalf("doctor exited %d: %s", code, stderr)
	}
	var report setupReport
	if err := json.Unmarshal([]byte(out), &report); err != nil {
		t.Fatalf("%v: %s", err, out)
	}
	return report
}

func initNoReviewers(t *testing.T, flags ...string) {
	t.Helper()
	code, _, stderr := runCLI(t, append([]string{"init", "--no-reviewers"}, flags...)...)
	if code != 0 {
		t.Fatal(stderr)
	}
}

func TestDoctorStates(t *testing.T) {
	home := isolateAgentHome(t)
	makeHarness(t, filepath.Join(home, ".claude"))
	makeHarness(t, filepath.Join(home, ".codex"))
	dir := t.TempDir()

	fresh := doctorJSON(t, dir)
	if fresh.State != setupNotInstalled || fresh.Next != "slopcop init" || len(fresh.Harnesses) != 2 || len(fresh.Missing) != 6 {
		t.Fatalf("fresh: %+v", fresh)
	}

	initNoReviewers(t)
	ready := doctorJSON(t, dir)
	if ready.State != setupReady || len(ready.Missing) != 0 || ready.Next != "" {
		t.Fatalf("ready: %+v", ready)
	}
	for _, h := range ready.Harnesses {
		if !h.Skill || !h.StopHook || !h.PushGate {
			t.Fatalf("ready harness: %+v", h)
		}
	}
	// Codex hooks are installed and their trust cannot be read, so doctor
	// says what Codex needs.
	if !strings.Contains(strings.Join(ready.Notes, "\n"), "/hooks") {
		t.Fatalf("no Codex trust note: %+v", ready.Notes)
	}

	// A skill file without its frontmatter would not load.
	claudeSkill := filepath.Join(home, ".claude/skills/slopcop", skillFileName)
	original, _ := os.ReadFile(claudeSkill)
	if err := os.WriteFile(claudeSkill, nil, 0o644); err != nil {
		t.Fatal(err)
	}
	if report := doctorJSON(t, dir); strings.Join(report.Missing, "|") != "Claude Code's slopcop skill" {
		t.Fatalf("empty skill counted: %+v", report)
	}
	if err := os.WriteFile(claudeSkill, original, 0o644); err != nil {
		t.Fatal(err)
	}

	// A hook taken out by hand is missing, and doctor only reports it.
	settings := filepath.Join(home, ".codex/hooks.json")
	if err := os.WriteFile(settings, []byte("{}\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	partial := doctorJSON(t, dir)
	if partial.State != setupIncomplete || strings.Join(partial.Missing, "|") != "Codex's Stop hook|Codex's push gate" {
		t.Fatalf("partial: %+v", partial)
	}
	if data, _ := os.ReadFile(settings); string(data) != "{}\n" {
		t.Fatalf("doctor changed the settings: %s", data)
	}

	// A Stop hook of another type or under another event, and a gate whose
	// matcher misses the shell, would not run, so they do not count.
	misplaced := `{"hooks":{"Stop":[{"hooks":[{"type":"prompt","command":"slopcop hook codex || true"}]}],` +
		`"SessionStart":[{"hooks":[{"type":"command","command":"slopcop hook codex || true"}]}],` +
		`"PreToolUse":[{"matcher":"Read","hooks":[{"type":"command","command":"slopcop gate --hook codex"}]}]}}`
	if err := os.WriteFile(settings, []byte(misplaced), 0o600); err != nil {
		t.Fatal(err)
	}
	if report := doctorJSON(t, dir); strings.Join(report.Missing, "|") != "Codex's Stop hook|Codex's push gate" {
		t.Fatalf("misplaced hooks counted: %+v", report)
	}
}

// A harness installed after init ran has nothing until init runs again.
func TestDoctorHarnessInstalledAfterInit(t *testing.T) {
	home := isolateAgentHome(t)
	makeHarness(t, filepath.Join(home, ".claude"))
	initNoReviewers(t)
	makeHarness(t, filepath.Join(home, ".grok"))
	report := doctorJSON(t, t.TempDir())
	if report.State != setupIncomplete {
		t.Fatalf("%+v", report)
	}
	for _, h := range report.Harnesses {
		// Grok reads the shared ~/.agents skill init wrote.
		if h.Name == "grok" && (!h.Skill || h.StopHook || h.PushGate) {
			t.Fatalf("grok: %+v", h)
		}
	}
}

func TestDoctorWithoutAHarness(t *testing.T) {
	isolateAgentHome(t)
	report := doctorJSON(t, t.TempDir())
	if report.State != setupNotInstalled || len(report.Harnesses) != 0 || strings.Join(report.Missing, "|") != "the slopcop skill" {
		t.Fatalf("%+v", report)
	}
	initNoReviewers(t, "--no-hooks")
	if report := doctorJSON(t, t.TempDir()); report.State != setupReady {
		t.Fatalf("%+v", report)
	}
}

func TestDoctorListsLegacyRepositoryFiles(t *testing.T) {
	home := isolateAgentHome(t)
	makeHarness(t, filepath.Join(home, ".claude"))
	// Git reports the resolved path, /private/var on macOS.
	repo := gitAt(t, testInitRepo(t), "rev-parse", "--show-toplevel")
	hook := filepath.Join(repo, ".claude/settings.local.json")
	skill := filepath.Join(repo, ".agents/skills/slopcop")
	makeHarness(t, filepath.Dir(hook))
	makeHarness(t, skill)
	if err := os.WriteFile(hook, []byte(`{"hooks":{"Stop":[{"hooks":[{"type":"command","command":"slopcop hook claude || true"}]}]}}`), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(skill, skillFileName), []byte("---\nname: slopcop\n---\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	report := doctorJSON(t, repo)
	if strings.Join(report.Legacy, "|") != hook+"|"+skill || !strings.Contains(strings.Join(report.Notes, "\n"), "removes the per-repository leftovers") {
		t.Fatalf("%+v", report)
	}
	// A command under another event is beyond the cleanup, so it is not
	// listed as something init removes.
	if err := os.WriteFile(hook, []byte(`{"hooks":{"SessionStart":[{"hooks":[{"type":"command","command":"slopcop hook claude || true"}]}]}}`), 0o600); err != nil {
		t.Fatal(err)
	}
	if report := doctorJSON(t, repo); strings.Join(report.Legacy, "|") != skill {
		t.Fatalf("misplaced legacy hook listed: %+v", report.Legacy)
	}
	if err := os.WriteFile(hook, []byte(`{"hooks":{"Stop":[{"hooks":[{"type":"command","command":"slopcop hook claude || true"}]}]}}`), 0o600); err != nil {
		t.Fatal(err)
	}
	// A tracked settings file is the repository's own; init leaves it, so
	// doctor does not list it.
	gitAt(t, repo, "add", "-f", hook)
	if report := doctorJSON(t, repo); strings.Join(report.Legacy, "|") != skill {
		t.Fatalf("tracked hook listed: %+v", report.Legacy)
	}
	// Outside the checkout there is nothing to clean.
	if report := doctorJSON(t, t.TempDir()); len(report.Legacy) != 0 {
		t.Fatalf("%+v", report)
	}
}

func TestDoctorHumanOutput(t *testing.T) {
	home := isolateAgentHome(t)
	makeHarness(t, filepath.Join(home, ".claude"))
	code, out, stderr := runCLI(t, "doctor", "--root", t.TempDir())
	if code != 0 {
		t.Fatal(stderr)
	}
	for _, want := range []string{"Setup:       not installed", "Claude Code: skill missing, Stop hook missing, push gate missing", "Next:        run `slopcop init`", "Login:       not signed in; run `slopcop login`", "Reviewers:   none set up"} {
		if !strings.Contains(out, want) {
			t.Fatalf("missing %q in:\n%s", want, out)
		}
	}
}

// TestDoctorNamesABundledSkillThatIsNotInstalled tells a skill a check will
// install from one the user removed, in the directory each is absent from,
// and counts neither against a setup that is otherwise ready.
func TestDoctorNamesABundledSkillThatIsNotInstalled(t *testing.T) {
	home := isolateAgentHome(t)
	makeHarness(t, filepath.Join(home, ".claude"))
	dir := t.TempDir()
	initNoReviewers(t)
	doctor := func(version string) setupReport {
		t.Helper()
		var stdout, stderr bytes.Buffer
		if code := execute(context.Background(), []string{"doctor", "--root", dir, "--format", "json"}, version, &stdout, &stderr); code != 0 {
			t.Fatalf("doctor exited %d: %s", code, stderr.String())
		}
		var report setupReport
		if err := json.Unmarshal(stdout.Bytes(), &report); err != nil {
			t.Fatalf("%v: %s", err, stdout.String())
		}
		return report
	}
	if report := doctor("v0.0.99"); report.State != setupReady || len(report.Notes) != 0 {
		t.Fatalf("after init: %+v", report)
	}

	// The shared directory as an earlier release's init left it, and a
	// skill removed from Claude Code's.
	agents, claude := filepath.Join(home, ".agents/skills"), filepath.Join(home, ".claude/skills")
	if err := os.RemoveAll(agents); err != nil {
		t.Fatal(err)
	}
	installedByAnEarlierRelease(t, agents, skillName, auditSkillName)
	if err := os.RemoveAll(filepath.Join(claude, auditSkillName)); err != nil {
		t.Fatal(err)
	}
	onItsWay := "the slopcop-build-or-adopt skill is not in " + agents + " yet; the next `slopcop check` installs it, and so does `slopcop init`"
	removed := "the slopcop-audit skill is not in " + claude + ", and an update leaves it out; `slopcop init` installs it"
	report := doctor("v0.0.99")
	if report.State != setupReady || len(report.Missing) != 0 || report.Next != "" || !reflect.DeepEqual(report.Notes, []string{onItsWay, removed}) {
		t.Fatalf("report: %+v", report)
	}
	// A build that is not a release syncs nothing, so only init installs.
	wantDev := []string{strings.Replace(removed, auditSkillName, buildOrAdoptSkillName, 1), removed}
	wantDev[0] = strings.Replace(wantDev[0], claude, agents, 1)
	if report := doctor("dev"); !reflect.DeepEqual(report.Notes, wantDev) {
		t.Fatalf("dev notes: %q, want %q", report.Notes, wantDev)
	}
	code, out, _ := runCLI(t, "doctor", "--root", dir)
	if code != 0 || !strings.Contains(out, "Note:        "+removed) {
		t.Fatalf("human report: %s", out)
	}
}

// TestDoctorPromisesNoInstallNextToATrackedCopy runs doctor in a home
// directory kept in Git that tracks an installed skill. A check there
// installs nothing next to it, so doctor names init alone.
func TestDoctorPromisesNoInstallNextToATrackedCopy(t *testing.T) {
	repo := homeInGit(t)
	skillsDir := filepath.Join(repo, ".agents/skills")
	installedByAnEarlierRelease(t, skillsDir, skillName, auditSkillName)
	notes := func() string {
		t.Helper()
		var stdout, stderr bytes.Buffer
		if code := execute(context.Background(), []string{"doctor", "--root", repo, "--format", "json"}, "v0.0.99", &stdout, &stderr); code != 0 {
			t.Fatalf("doctor exited %d: %s", code, stderr.String())
		}
		var report setupReport
		if err := json.Unmarshal(stdout.Bytes(), &report); err != nil {
			t.Fatalf("%v: %s", err, stdout.String())
		}
		return strings.Join(report.Notes, "\n")
	}
	if got := notes(); !strings.Contains(got, "the slopcop-build-or-adopt skill is not in "+skillsDir+" yet; the next `slopcop check` installs it") {
		t.Fatalf("untracked: %s", got)
	}
	initOnly := "the slopcop-build-or-adopt skill is not in " + skillsDir + ", and an update leaves it out; `slopcop init` installs it"
	gitAt(t, repo, "add", "-f", ".agents/skills/slopcop/SKILL.md")
	if got := notes(); !strings.Contains(got, initOnly) {
		t.Fatalf("tracked: %s", got)
	}
	// The same for a tracked folder where the skill would go.
	gitAt(t, repo, "rm", "-f", "--cached", "-q", ".agents/skills/slopcop/SKILL.md")
	mine := filepath.Join(skillsDir, buildOrAdoptSkillName, "notes.md")
	makeHarness(t, filepath.Dir(mine))
	if err := os.WriteFile(mine, []byte("mine\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	gitAt(t, repo, "add", "-f", ".agents/skills/slopcop-build-or-adopt/notes.md")
	if got := notes(); !strings.Contains(got, initOnly) {
		t.Fatalf("tracked folder: %s", got)
	}
}

func TestDoctorReportsLoginAndReviewers(t *testing.T) {
	isolateAgentHome(t)
	isolateUserConfig(t)
	t.Setenv("SLOPCOP_TOKEN", "test-token")
	cfg := config.Config{Review: &config.Review{Reviewers: []string{"terra", "luna"}}}
	if _, err := config.Save(cfg); err != nil {
		t.Fatal(err)
	}
	code, out, stderr := runCLI(t, "doctor", "--root", t.TempDir())
	if code != 0 {
		t.Fatal(stderr)
	}
	for _, want := range []string{"Login:       signed in", "Reviewers:   2 set up"} {
		if !strings.Contains(out, want) {
			t.Fatalf("missing %q in:\n%s", want, out)
		}
	}
}

func TestDoctorNamesFilesItCannotRead(t *testing.T) {
	home := isolateAgentHome(t)
	repo := gitAt(t, testInitRepo(t), "rev-parse", "--show-toplevel")
	user := filepath.Join(home, ".claude", "settings.json")
	legacy := filepath.Join(repo, ".claude", "settings.local.json")
	writeTestFile(t, user, "{ not json")
	writeTestFile(t, legacy, "{ not json")
	report := doctorJSON(t, repo)
	notes := strings.Join(report.Notes, "\n")
	for _, path := range []string{user, legacy} {
		if !strings.Contains(notes, path+" cannot be read") {
			t.Errorf("no note names %s:\n%s", path, notes)
		}
	}
	// It may hold no hook, and init cannot clean it, so it is no leftover.
	if len(report.Legacy) != 0 || strings.Contains(notes, "leftovers") {
		t.Errorf("unreadable file listed as a leftover: %+v", report)
	}
}
