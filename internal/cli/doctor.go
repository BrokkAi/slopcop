package cli

import (
	"fmt"
	"io"
	"os"
	"path/filepath"

	"github.com/spf13/cobra"

	"github.com/BrokkAi/slopcop/internal/config"
	"github.com/BrokkAi/slopcop/internal/gitx"
	agenthooks "github.com/BrokkAi/slopcop/internal/hooks"
)

// The setup states doctor reports for this machine.
const (
	setupReady        = "ready"
	setupNotInstalled = "not_installed"
	setupIncomplete   = "incomplete"
)

// doctorHarnesses are the harnesses init installs into, in report order.
var doctorHarnesses = []string{"claude", "codex", "grok", "copilot", "cursor", "opencode"}

var harnessTitles = map[string]string{"claude": "Claude Code", "codex": "Codex", "grok": "Grok", "copilot": "Copilot CLI", "cursor": "Grok Build desktop (formerly Cursor)", "opencode": "OpenCode"}

// setupReport is what doctor found. It is built from local files only: no
// service call, reviewer probe or write.
type setupReport struct {
	State     string         `json:"state"`
	Harnesses []setupHarness `json:"harnesses"`
	Missing   []string       `json:"missing"`
	Next      string         `json:"next,omitempty"`
	// Legacy lists per-repository hooks and skills that releases before
	// the user-level install wrote into this checkout.
	Legacy []string `json:"legacy"`
	Notes  []string `json:"notes,omitempty"`
	// Login says a credential for the service, the one --service names
	// when given, is stored here or in $SLOPCOP_TOKEN. Whether the service still accepts it is not checked.
	Login bool `json:"login"`
	// Reviewers is how many AI reviewers the user config names. With none,
	// a check runs the rules alone.
	Reviewers int `json:"reviewers"`
}

// setupHarness is one installed harness's view of SlopCop.
type setupHarness struct {
	Name     string `json:"name"`
	Skill    bool   `json:"skill"`
	StopHook bool   `json:"stopHook"`
	PushGate bool   `json:"pushGate"`
}

func newDoctorCommand(serviceFlag *string, version string) *cobra.Command {
	var root, format string
	command := &cobra.Command{
		Use:   "doctor",
		Short: "Show whether SlopCop's skill and hooks are installed for your agents",
		Long: `Report, for each agent harness installed here (Claude Code, Codex, Grok,
Copilot CLI, the Grok Build desktop app, formerly Cursor, and OpenCode), whether it would load SlopCop's skill and run its Stop hook and
push gate, and the init command that adds what is missing. It also names a
bundled skill other than the slopcop skill that is not installed next to the
ones that are, and whether a check installs it or only 'slopcop init' does.
Run inside a checkout, doctor also lists per-repository hooks and skills left
by releases that installed per repository, which 'slopcop init' there removes.

It also says whether a login is stored and how many AI reviewers are set up.

Doctor reads local files only: it sends nothing, probes no reviewer and
changes nothing, so an agent can run it at the start of a session. Codex runs
user-level hooks only after you trust them with /hooks, which doctor cannot
see.`,
		Args: cobra.NoArgs,
		RunE: func(cmd *cobra.Command, _ []string) error {
			if err := checkFormat(format); err != nil {
				return err
			}
			report := diagnoseSetup(root)
			report.Notes = append(report.Notes, missingSkillNotes(skillRepoRoot(root), version)...)
			// An unreadable config reads as no login and no reviewers,
			// which is what a check would find too.
			cfg, _ := config.Load()
			report.Login = resolveToken(cfg, resolveServiceURL(cfg, *serviceFlag)) != ""
			report.Reviewers = configuredReviewers(cfg)
			if format == "json" {
				return writeJSON(cmd.OutOrStdout(), report)
			}
			writeSetupReport(cmd.OutOrStdout(), report)
			return nil
		},
	}
	command.Flags().StringVar(&root, "root", ".", "checkout to look in for per-repository leftovers")
	addFormatFlag(command, &format)
	return command
}

// diagnoseSetup inspects the user-level install for every harness configured
// here, and the checkout at dir, when it is one, for legacy files.
func diagnoseSetup(dir string) setupReport {
	report := setupReport{Harnesses: []setupHarness{}, Missing: []string{}, Legacy: []string{}}
	found := agenthooks.Find()
	anyPresent, needsTrust := false, false
	for _, name := range doctorHarnesses {
		p := found[name]
		if !p.Configured {
			continue
		}
		h := setupHarness{Name: name, Skill: userSkillAvailable(name), StopHook: p.Stop, PushGate: p.Gate}
		report.Harnesses = append(report.Harnesses, h)
		anyPresent = anyPresent || h.Skill || h.StopHook || h.PushGate
		needsTrust = needsTrust || p.NeedsTrust && (h.StopHook || h.PushGate)
		title := harnessTitles[name]
		if !h.Skill {
			report.Missing = append(report.Missing, title+"'s slopcop skill")
		}
		if !h.StopHook {
			report.Missing = append(report.Missing, title+"'s Stop hook")
		}
		if !h.PushGate {
			report.Missing = append(report.Missing, title+"'s push gate")
		}
	}
	if len(report.Harnesses) == 0 {
		// No harness is configured here; only the vendor-neutral skill that
		// other agents read can be installed.
		if userSkillAvailable("") {
			anyPresent = true
		} else {
			report.Missing = append(report.Missing, "the slopcop skill")
		}
	}
	switch {
	case len(report.Missing) == 0:
		report.State = setupReady
	case !anyPresent:
		report.State = setupNotInstalled
	default:
		report.State = setupIncomplete
	}
	if report.State != setupReady {
		report.Next = "slopcop init"
		if note := reviewerProbeNote(); note != "" {
			report.Notes = append(report.Notes, note)
		}
		report.Notes = append(report.Notes, "--no-skill or --no-hooks installs only the other half")
	}
	if needsTrust {
		report.Notes = append(report.Notes, "Codex runs SlopCop's hooks only after you trust them with /hooks")
	}
	for _, path := range agenthooks.Unreadable() {
		report.Notes = append(report.Notes, path+" cannot be read, so doctor cannot tell whether it holds SlopCop's hooks; `slopcop init` says what is wrong with it")
	}
	if repo, err := gitx.Toplevel(dir); err == nil {
		tracked := func(path string) bool { return gitTracked(repo, path) }
		holding, unreadable := agenthooks.LegacyRepositoryHooks(repo, tracked)
		report.Legacy = append(report.Legacy, holding...)
		report.Legacy = append(report.Legacy, legacyRepositorySkills(repo)...)
		if len(report.Legacy) > 0 {
			report.Notes = append(report.Notes, "`slopcop init` in "+repo+" removes the per-repository leftovers")
		}
		// Not leftovers: each may hold no hook, and init cannot clean it.
		for _, path := range unreadable {
			report.Notes = append(report.Notes, path+" cannot be read, so it may still hold a per-repository hook; `slopcop init` in "+repo+" says what is wrong with it")
		}
	}
	return report
}

// reviewerProbeNote warns that init will probe reviewers, which sends each a
// short prompt, when none are configured yet. It is empty when init would not.
func reviewerProbeNote() string {
	cfg, err := config.Load()
	if err != nil || cfg.Mode == modeStatic || cfg.Review != nil && len(cfg.Review.Reviewers) > 0 {
		return ""
	}
	return "init also probes which reviewers work, which sends each a short prompt; add --no-reviewers to skip that"
}

// userSkillAvailable reports whether the named harness would find a
// user-level slopcop skill. Claude Code reads its own directory; Codex, Grok
// and the agents an empty name stands for read ~/.agents/skills, and Codex
// also its own home.
func userSkillAvailable(name string) bool {
	roots, err := skillRoots()
	if err != nil {
		return false
	}
	for _, root := range roots {
		claudeRoot := !root.neutral && !root.codex
		reads := root.neutral && name != "claude" || claudeRoot && name == "claude" || root.codex && name == "codex"
		if !reads {
			continue
		}
		// A file without the skill's frontmatter is not loaded as the skill.
		if data, err := os.ReadFile(filepath.Join(root.dir, skillName, skillFileName)); err == nil && skillNamed(data, skillName) {
			return true
		}
	}
	return false
}

// missingSkillNotes names each bundled skill, other than the slopcop skill the
// harness lines report, that is absent from a skills directory init writes
// and that holds the others, with how to get it. A skill the directory was
// never offered is one a release's check installs; one it was offered has
// been removed, and comes back only through init. Neither makes the setup
// incomplete: the first is on its way and the second is the user's choice.
//
// A check installs nothing next to a copy the checkout at repoRoot tracks, or
// into a folder of the skill's name that it tracks (see syncSkillsIn), so
// there too only init installs.
func missingSkillNotes(repoRoot, version string) []string {
	roots, err := skillRoots()
	if err != nil {
		return nil
	}
	var notes []string
	for _, root := range roots {
		if root.codex {
			continue
		}
		state, err := readInstalledSkills(root.dir)
		if err != nil || len(state.present) == 0 {
			continue
		}
		checkInstalls := releaseTag.MatchString(version)
		for name := range state.present {
			checkInstalls = checkInstalls && !trackedByCheckout(repoRoot, filepath.Join(root.dir, name))
		}
		for _, name := range bundledSkillNames {
			switch {
			case name == skillName || state.present[name]:
			case state.offered[name] || !checkInstalls || trackedByCheckout(repoRoot, filepath.Join(root.dir, name)):
				notes = append(notes, fmt.Sprintf("the %s skill is not in %s, and an update leaves it out; `slopcop init` installs it", name, root.dir))
			default:
				notes = append(notes, fmt.Sprintf("the %s skill is not in %s yet; the next `slopcop check` installs it, and so does `slopcop init`", name, root.dir))
			}
		}
	}
	return notes
}

// legacyRepositorySkills lists untracked SlopCop skills in the checkout that
// the per-repository releases wrote, as cleanupLegacyRepository finds them.
func legacyRepositorySkills(repo string) []string {
	var dirs []string
	for _, name := range bundledSkillNames {
		for _, target := range []string{".agents", ".claude"} {
			dir := filepath.Join(repo, target, "skills", name)
			data, err := os.ReadFile(filepath.Join(dir, skillFileName))
			if err != nil || !skillNamed(data, name) || gitTracked(repo, dir) {
				continue
			}
			dirs = append(dirs, dir)
		}
	}
	return dirs
}

func writeSetupReport(out io.Writer, report setupReport) {
	fmt.Fprintf(out, "Setup:       %s\n", setupStateText(report.State))
	for _, h := range report.Harnesses {
		fmt.Fprintf(out, "%-13sskill %s, Stop hook %s, push gate %s\n", harnessTitles[h.Name]+":",
			presentText(h.Skill), presentText(h.StopHook), presentText(h.PushGate))
	}
	if report.Login {
		fmt.Fprintln(out, "Login:       signed in")
	} else {
		fmt.Fprintln(out, "Login:       not signed in; run `slopcop login`")
	}
	if report.Reviewers > 0 {
		fmt.Fprintf(out, "Reviewers:   %d set up\n", report.Reviewers)
	} else {
		fmt.Fprintln(out, "Reviewers:   none set up, so checks run the rules without the AI review; sign in to Claude Code, Codex or GitHub Copilot, then run `slopcop init`")
	}
	for _, item := range report.Missing {
		fmt.Fprintf(out, "Missing:     %s\n", item)
	}
	if report.Next != "" {
		fmt.Fprintf(out, "Next:        run `%s`\n", report.Next)
	}
	for _, path := range report.Legacy {
		fmt.Fprintf(out, "Leftover:    %s\n", path)
	}
	for _, note := range report.Notes {
		fmt.Fprintf(out, "Note:        %s\n", note)
	}
}

func setupStateText(state string) string {
	switch state {
	case setupReady:
		return "ready"
	case setupNotInstalled:
		return "not installed"
	default:
		return "incomplete"
	}
}

func presentText(present bool) string {
	if present {
		return "present"
	}
	return "missing"
}
