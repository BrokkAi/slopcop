// Package report renders a check response in the requested format. The
// service answers structure only; these renderers follow the ones it used to
// run before it stopped rendering.
package report

import (
	"encoding/json"
	"fmt"
	"io"
	"path"
	"slices"
	"sort"
	"strconv"
	"strings"
	"unicode"

	"github.com/BrokkAi/slopcop/internal/gitx"
	"github.com/BrokkAi/slopcop/internal/largefiles"
	"github.com/BrokkAi/slopcop/internal/reposize"
	"github.com/BrokkAi/slopcop/internal/review"
	"github.com/BrokkAi/slopcop/internal/service"
)

// Formats the CLI accepts.
const (
	FormatHuman = "human"
	FormatJSON  = "json"
	FormatSARIF = "sarif"
)

// Reasons the local review did not run, as the reports name them.
const (
	// ReviewSkippedNoReviewers is a check with no mode set on a machine
	// whose config names no reviewers.
	ReviewSkippedNoReviewers = "noReviewers"
	// ReviewSkippedCI is a check with no mode set that ran as a CI job.
	ReviewSkippedCI = "ci"
	// ReviewSkippedStaticMode is static mode chosen by flag or config file.
	ReviewSkippedStaticMode = "staticMode"
	// ReviewSkippedRepositoryInactive is a check of a repository the
	// workspace has not added or has disabled, stopped before the review.
	ReviewSkippedRepositoryInactive = "repositoryInactive"
	// ReviewSkippedOnlyExcluded is a change whose every changed file
	// .bifrostignore or [check] exclude keeps out of checks, so the
	// reviewers had nothing to read.
	ReviewSkippedOnlyExcluded = "onlyExcluded"
)

const sarifSchema = "https://docs.oasis-open.org/sarif/sarif/v2.1.0/errata01/os/schemas/sarif-schema-2.1.0.json"

// Options shape what a report lists. Rendering never changes the check, so
// none of them is sent to the service.
// AddedWorkspace is the workspace a check added a repository to, how it was
// chosen, and how the person changes it, so an agent can tell the user which
// workspace now checks and bills the repository.
type AddedWorkspace struct {
	ID   string `json:"id,omitempty"`
	Name string `json:"name,omitempty"`
	// Source is flag, env, mapping or login.
	Source string `json:"source"`
	// Change is the step that moves the repository's checks to another
	// workspace. Only a person at a terminal can take it.
	Change string `json:"change"`
}

// PullRequestChecksTurnedOn is a check that turned on the workspace's Check
// pull requests setting for the repository, as the workspace's default does
// at an owner's or manager's first check of it, so an agent can tell the user
// that the repository's pull requests are now checked, and how to stop that.
type PullRequestChecksTurnedOn struct {
	WorkspaceID   string `json:"workspaceId,omitempty"`
	WorkspaceName string `json:"workspaceName,omitempty"`
	Repository    string `json:"repository"`
	// TurnOff says how to turn them off again, and how to stop the default.
	TurnOff string `json:"turnOff"`
}

type Options struct {
	// AddedTo is the workspace a check added the repository to, when it
	// added one.
	AddedTo *AddedWorkspace
	// PullRequestChecksTurnedOn is set when the check turned the
	// repository's pull request checks on.
	PullRequestChecksTurnedOn *PullRequestChecksTurnedOn
	// OmittedFiles lists files left out of both hosted upload and local review
	// because of their size or the repository's exclusions, and the excluded
	// files [review] non_code, [review] include or --include had the local
	// review read. The report only describes
	// this scope; it does not affect the check's status or approval.
	OmittedFiles []OmittedFile
	// BinaryFiles lists the changed binary files that stayed in scope. Like
	// OmittedFiles, it describes the check and does not affect its status or
	// approval.
	BinaryFiles []BinaryFile
	// Approved says this run recorded push approval for the checked tree.
	Approved bool
	// Review is the local reviewers' verdict, when one ran.
	Review *review.Verdict
	// ReviewOverride is what became of the override of that review, for
	// `slopcop review show`. It never implies Approved.
	ReviewOverride *review.OverrideState
	// ReviewSkipped is why the local review did not run, one of the
	// ReviewSkipped constants, or "" when it ran. A static-only report must
	// not read like a clean review.
	ReviewSkipped string
	// Status overrides the service status with the combined check status.
	Status string
	// StaticStatus preserves the service status when it differs.
	StaticStatus string
	// ExitReason is what made the check exit 1, one of the ExitReason
	// constants, or "" when it did not exit 1.
	ExitReason string
	// AdvisoryFindings counts the new static findings below the push level.
	// They do not block push approval, but a pull request check fails on
	// them.
	AdvisoryFindings int
	// ShowExisting lists the findings that were already in the code, after
	// the new ones. They are counted either way.
	ShowExisting bool
	// Certainty is the --certainty the check ran with: "all", or "" for
	// definite. The JSON report carries it so `slopcop comment` can ask for
	// the findings the check listed.
	Certainty string
	// Workspace is the id of the workspace the check ran in when the
	// command chose one, or "" for the login's own. Like Certainty, it is
	// for `slopcop comment`.
	Workspace string
	// Service is the URL of the service the check ran against, without
	// credentials, or "" when it reached none. `slopcop comment` comments
	// through it when this machine holds a login for it.
	Service string
	// EmptyChange marks a check whose patch had no in-scope changes. With
	// OmittedFiles, the size filter or the exclusions removed them all; otherwise the snapshot
	// matched the base. The human format leaves it to the CLI's stderr note.
	EmptyChange bool
	// Verbose lists the inconclusive checks in the human format, which
	// otherwise only counts them, and the files and rules each
	// .slopcop/config.toml exclusion resolved to. The machine formats always
	// list them.
	Verbose bool
	// SkillUpdated lists the skills directories whose slopcop skill this run
	// installed or replaced, so an agent knows to reread its instructions.
	// The human format leaves it to the CLI's note on stderr.
	SkillUpdated []SkillUpdate
	// SizeBreakdown is what takes up the space in the base tree, measured
	// locally when the service said the repository is near or over its
	// checkout size limit.
	SizeBreakdown *reposize.Breakdown
	// LargeFiles is the checked tree's source files near or over the 1 MiB
	// per-file limit, measured locally; nil when there are none.
	LargeFiles *largefiles.Report
	// Health is the repository's code health note, when the check found one
	// worth saying: see Health. Only the JSON report carries it; the human
	// format leaves it to the CLI's line on stderr.
	Health *Health
	// Source reads the checked tree's files, so the human format can quote
	// each finding's span. Nil quotes none.
	Source Source
}

// ExitReason values say which findings made a check exit 1. Review findings
// are not in summary.findings or summary.newFindings, so without this a check
// failed only by the local review reads as zero findings and a clean static
// check.
const (
	// ExitReasonStaticFindings is new static findings at or above --fail-on.
	ExitReasonStaticFindings = "static_findings"
	// ExitReasonReviewFindings is review findings alone: no static finding
	// crossed --fail-on.
	ExitReasonReviewFindings = "review_findings"
	// ExitReasonStaticAndReviewFindings is both.
	ExitReasonStaticAndReviewFindings = "static_and_review_findings"
)

// The scope of a changed file .bifrostignore or [check] exclude keeps out of
// the static check, which says what the local review does with it. A file
// in neither list is in the code review scope and is never an OmittedFile.
const (
	// ScopeNonCode is the non-code review scope: [review] non_code names
	// the file, so the reviewers read it as documentation.
	ScopeNonCode = "non-code"
	// ScopeIgnored is the ignore-always scope: no reviewer reads the file.
	ScopeIgnored = "ignored"
	// ScopeReviewOnly is a file [review] include, or --include for one
	// check, has the reviewers read as code.
	ScopeReviewOnly = "review-only"
)

// OmittedFile is a file left out of both hosted upload and local review,
// except that an excluded file [review] non_code, [review] include or
// --include named is Reviewed: it is left out of the upload, but the local
// reviewers read it.
type OmittedFile struct {
	Path   string `json:"path"`
	Bytes  int64  `json:"bytes"`
	Reason string `json:"reason"`
	// Scope is one of the Scope constants for a file whose Reason is
	// excluded, and "" for a file the size filter left out or when the
	// [review] table could not be read.
	Scope string `json:"scope,omitempty"`
	// Reviewed says the local review of this check read the file. A
	// non-code file a static-only check leaves unread has its Scope and no
	// Reviewed.
	Reviewed bool `json:"reviewed,omitempty"`
}

// BinaryFile is a changed file git calls binary. Verified says every version
// the change touches decodes as Format with nothing after the image, which
// means a real image, not a harmless one. An
// unverified file's content has not been reviewed, apart from readable text
// shown to the local reviewers.
type BinaryFile struct {
	Path     string `json:"path"`
	Bytes    int64  `json:"bytes"`
	Format   string `json:"format,omitempty"`
	Verified bool   `json:"verified"`
	// Deleted says the change removes the file; the other fields describe
	// the version it removes.
	Deleted bool `json:"deleted,omitempty"`
}

// UnverifiedBinaryFiles keeps the files that did not decode as a known image.
func UnverifiedBinaryFiles(files []BinaryFile) []BinaryFile {
	var unverified []BinaryFile
	for _, file := range files {
		if !file.Verified {
			unverified = append(unverified, file)
		}
	}
	return unverified
}

// SkillUpdate is one skill folder a run wrote: a bundled skill it brought up
// to date, or one new in its release that it installed.
type SkillUpdate struct {
	Dir string `json:"dir"`
	// From is the version that was there: a release, "unknown" for a skill
	// that matches none, or empty for a skill installed for the first time.
	From string `json:"from,omitempty"`
	To   string `json:"to"`
	// Changed names the files, relative to Dir, that were added, rewritten or
	// removed.
	Changed []string `json:"changed"`
	// Backup is where a copy of a skill with local edits was kept.
	Backup string `json:"backup,omitempty"`
}

// writeBase renders the static response to w.
func writeBase(w io.Writer, response service.Response, format string, options Options) error {
	switch format {
	case "", FormatHuman:
		_, err := io.WriteString(w, human(response, options))
		return err
	case FormatJSON:
		return writeJSON(w, response, options)
	case FormatSARIF:
		return writeSARIF(w, response, options)
	default:
		return fmt.Errorf("unknown format %q (expected human, json, or sarif)", format)
	}
}

// split returns the new findings, then the existing ones, each in the
// service's order.
func split(findings []service.Finding) (fresh, existing []service.Finding) {
	fresh, existing = []service.Finding{}, []service.Finding{}
	for _, finding := range findings {
		if finding.New {
			fresh = append(fresh, finding)
		} else {
			existing = append(existing, finding)
		}
	}
	return fresh, existing
}

// splitRemapped returns the existing findings that match an earlier ignore,
// then the rest. A finding that matches one is always listed, so a reader
// learns the ignore no longer covers it whether or not the service counts it
// as new.
func splitRemapped(existing []service.Finding) (remapped, rest []service.Finding) {
	remapped, rest = []service.Finding{}, []service.Finding{}
	for _, finding := range existing {
		if finding.PreviouslyIgnored != "" {
			remapped = append(remapped, finding)
		} else {
			rest = append(rest, finding)
		}
	}
	return remapped, rest
}

// listed is what a report lists: the new findings first, then the existing
// ones that match an earlier ignore, and the other existing ones after them
// only when asked for.
func listed(response service.Response, options Options) []service.Finding {
	fresh, existing := split(response.Findings)
	remapped, rest := splitRemapped(existing)
	findings := append(fresh, remapped...)
	if options.ShowExisting {
		findings = append(findings, rest...)
	}
	return findings
}

// remappedCount is how many findings match an earlier ignore. A service from
// before summary.remappedIgnores sends none, so the listed ones count too.
func remappedCount(response service.Response) int {
	flagged := 0
	for _, finding := range response.Findings {
		if finding.PreviouslyIgnored != "" {
			flagged++
		}
	}
	return max(response.Summary.RemappedIgnores, flagged)
}

// human is close to Bifrost's own human report: one block per new finding,
// then the existing ones when asked for, then the summary line, then what was
// left out or did not complete.
func human(response service.Response, options Options) string {
	var out strings.Builder
	fresh, existing := split(response.Findings)
	var blocking, notes []service.Finding
	for _, finding := range fresh {
		if finding.Severity == "info" {
			notes = append(notes, finding)
		} else {
			blocking = append(blocking, finding)
		}
	}
	remapped, rest := splitRemapped(existing)
	quote := spanQuoter(options.Source)
	writeBlock(&out, "New findings", blocking, quote)
	writeBlock(&out, "Notes", notes, quote)
	writeBlock(&out, "Previously ignored, code changed (never fail the check)", remapped, quote)
	if options.ShowExisting {
		writeBlock(&out, "Already in the code (never fail the check)", rest, quote)
	}
	// A comment is the easiest way to silence a finding, so every finding one
	// accepted is shown, not only counted.
	writeInlineSuppressed(&out, response)
	writeDirectiveWarnings(&out, response)
	out.WriteString(summaryLine(response))
	out.WriteString("\n")
	if notice := omittedNotice(response); notice != "" {
		fmt.Fprintf(&out, "Omitted: %s.\n", notice)
	}
	for _, failure := range response.RunFailures {
		out.WriteString(runFailureLine(failure))
		out.WriteString("\n")
	}
	if line := incompleteLine(response); line != "" {
		out.WriteString(line)
		out.WriteString("\n")
	}
	for _, policy := range response.Incomplete {
		if line := ruleFileLine(policy); line != "" {
			out.WriteString(line)
			out.WriteString("\n")
		}
	}
	for _, check := range response.Checks {
		fmt.Fprintf(&out, "Note: %s (%s): %s\n", printable(check.PolicyID), printable(check.Status), printable(check.Message))
	}
	// One that could not prove there is nothing more to find is the norm for
	// static analysis, so by default they get one line, for a reader judging
	// what a clean result is worth.
	if options.Verbose {
		writeInconclusive(&out, response, options)
	} else if line := inconclusiveLine(response, options); line != "" {
		out.WriteString(line)
		out.WriteString("\n")
	}
	writeExclusions(&out, response.Exclusions, options.Verbose)
	out.WriteString(repositoryFailOnLine(response.RepositoryFailOn))
	if size := response.RepositorySize; size != nil && size.NearLimit {
		out.WriteString(SizeAdvice(size, options.SizeBreakdown))
	}
	out.WriteString(LargeFilesAdvice(options.LargeFiles))
	out.WriteString(omittedFilesHuman(options))
	return out.String()
}

// omittedFilesHuman always names files left out of analysis, with their sizes
// and reasons. Scope changes must be visible without an extra verbosity flag.
// Files the repository's exclusions cover are counted and named only up to
// listedExcluded, since removing an excluded folder can touch thousands.
func omittedFilesHuman(options Options) string {
	var large, excluded, reviewed, nonCode, unreadNonCode []OmittedFile
	var largeBytes, excludedBytes, reviewedBytes, nonCodeBytes, unreadNonCodeBytes int64
	for _, file := range options.OmittedFiles {
		switch {
		case file.Reason == gitx.OmittedExcluded && file.Scope == ScopeNonCode && file.Reviewed:
			nonCode = append(nonCode, file)
			nonCodeBytes += file.Bytes
		case file.Reason == gitx.OmittedExcluded && file.Scope == ScopeNonCode:
			unreadNonCode = append(unreadNonCode, file)
			unreadNonCodeBytes += file.Bytes
		case file.Reason == gitx.OmittedExcluded && file.Reviewed:
			reviewed = append(reviewed, file)
			reviewedBytes += file.Bytes
		case file.Reason == gitx.OmittedExcluded:
			excluded = append(excluded, file)
			excludedBytes += file.Bytes
		default:
			large = append(large, file)
			largeBytes += file.Bytes
		}
	}

	var out strings.Builder
	if len(large) > 0 {
		fmt.Fprintf(&out,
			"Files omitted from both hosted upload and local review due to size: %d file(s), %d bytes total. Their contents were not analyzed.\n",
			len(large), largeBytes,
		)
		for _, file := range large {
			fmt.Fprintf(&out, "  %s (%d bytes): %s\n", printable(file.Path), file.Bytes, printable(file.Reason))
		}
	}
	if len(excluded) > 0 {
		fmt.Fprintf(&out,
			"Files left out of both hosted upload and local review because .bifrostignore or [check] exclude keeps them out of checks: %d file(s), %d bytes total.\n",
			len(excluded), excludedBytes,
		)
		listExcludedFiles(&out, excluded)
	}
	if len(reviewed) > 0 {
		fmt.Fprintf(&out,
			"Files .bifrostignore or [check] exclude keeps out of the hosted check that --include or [review] include had the local review read: %d file(s), %d bytes total. No hosted policy checked them.\n",
			len(reviewed), reviewedBytes,
		)
		listExcludedFiles(&out, reviewed)
	}
	if len(nonCode) > 0 {
		fmt.Fprintf(&out,
			"Non-code files the local review read as documentation because [review] non_code names them: %d file(s), %d bytes total. No hosted policy checked them.\n",
			len(nonCode), nonCodeBytes,
		)
		listExcludedFiles(&out, nonCode)
	}
	if len(unreadNonCode) > 0 {
		fmt.Fprintf(&out,
			"Non-code files nothing read in this check: %d file(s), %d bytes total. [review] non_code names them for the local review, which this check did not run or which left them out as too large to read, and no hosted policy checks them.\n",
			len(unreadNonCode), unreadNonCodeBytes,
		)
		listExcludedFiles(&out, unreadNonCode)
	}
	if unverified := UnverifiedBinaryFiles(options.BinaryFiles); len(unverified) > 0 {
		fmt.Fprintf(&out,
			"Changed binary files SlopCop could not verify: %d of %d. No recognized format covers every version the change touches, so review their content yourself.\n",
			len(unverified), len(options.BinaryFiles),
		)
		for i, file := range unverified {
			if i == listedExcluded {
				fmt.Fprintf(&out, "  ... and %d more; --format json lists them all.\n", len(unverified)-i)
				break
			}
			state := ""
			if file.Deleted {
				state = ", deleted"
			}
			fmt.Fprintf(&out, "  %s (%d bytes%s)\n", printable(file.Path), file.Bytes, state)
		}
	}
	return out.String()
}

// listedExcluded is how many excluded or unverified files the human report
// names.
const listedExcluded = 10

// listExcludedFiles names the first listedExcluded files with their sizes and
// counts the rest.
func listExcludedFiles(out *strings.Builder, files []OmittedFile) {
	for i, file := range files {
		if i == listedExcluded {
			fmt.Fprintf(out, "  ... and %d more; --format json lists them all.\n", len(files)-i)
			return
		}
		fmt.Fprintf(out, "  %s (%d bytes)\n", printable(file.Path), file.Bytes)
	}
}

// writeHumanOmittedAndReview preserves the usual review output while making
// omitted analysis scope visible for result shapes with no static summary.
func writeHumanOmittedAndReview(w io.Writer, options Options) error {
	if _, err := io.WriteString(w, LargeFilesAdvice(options.LargeFiles)+omittedFilesHuman(options)); err != nil {
		return err
	}
	return writeReview(w, options)
}

// onlyExcluded says .slopcop/config.toml [check] left the change nothing to
// check, so its clean status means nothing ran.
func onlyExcluded(response service.Response) bool {
	return response.Summary.OnlyExcluded ||
		(response.Exclusions != nil && response.Exclusions.OnlyExcluded && response.Status == service.StatusClean)
}

// repositoryFailOnLine names the repository's [check] fail_on when it is set
// or the change moves it, since a change can lower the threshold it is
// checked against. It is "" when neither the tree nor the base sets one.
func repositoryFailOnLine(threshold *service.RepositoryFailOn) string {
	if threshold == nil {
		return ""
	}
	config := printable(threshold.Config)
	switch {
	case !threshold.Changed:
		return fmt.Sprintf("Threshold: %s, from [check] fail_on in %s\n", printable(threshold.Level), config)
	case threshold.Level == "":
		return fmt.Sprintf("Threshold: this change removes [check] fail_on (was %s) from %s\n", printable(threshold.BaseLevel), config)
	case threshold.BaseLevel == "":
		return fmt.Sprintf("Threshold: this change sets [check] fail_on to %s in %s\n", printable(threshold.Level), config)
	default:
		return fmt.Sprintf("Threshold: this change moves [check] fail_on from %s to %s in %s\n", printable(threshold.BaseLevel), printable(threshold.Level), config)
	}
}

// writeExclusions lists what .slopcop/config.toml [check] excluded, each
// scope with its reason, and warns about every rule that matched nothing.
// Verbose adds the changed files and rules each scope resolved to. An
// exclusion is never silent, so the scopes are listed either way.
func writeExclusions(out *strings.Builder, exclusions *service.Exclusions, verbose bool) {
	if exclusions == nil {
		return
	}
	// A request with include is answered exclusions even when the tree has
	// no [check]; then only what it brought back is worth a line.
	if exclusions.Included == nil || len(exclusions.Scopes) > 0 || exclusions.ExcludedFiles > 0 || exclusions.ExcludedPairs > 0 {
		fmt.Fprintf(
			out,
			"Excluded by %s: %d changed file(s) for every rule, %d (file, rule) pair(s) for named rules\n",
			printable(exclusions.Config), exclusions.ExcludedFiles, exclusions.ExcludedPairs,
		)
	}
	writeIncluded(out, exclusions.Included, verbose)
	for _, scope := range exclusions.Scopes {
		rules := "every rule"
		if !scope.AllRules {
			rules = printableList(scope.RulePatterns)
		}
		fmt.Fprintf(out, "  %s for %s: %d changed file(s)", printableList(scope.Paths), rules, scope.FileCount)
		if scope.Reason != "" {
			fmt.Fprintf(out, " (%s)", printable(scope.Reason))
		}
		out.WriteString("\n")
		if !verbose {
			continue
		}
		if !scope.AllRules {
			fmt.Fprintf(out, "    Rules: %s%s\n", valueOrNone(printableList(scope.Rules)), more(scope.RuleCount, len(scope.Rules)))
			if len(scope.NotRun) > 0 {
				fmt.Fprintf(out, "    Not run (excluded on every changed file): %s\n", printableList(scope.NotRun))
			}
		}
		fmt.Fprintf(out, "    Files: %s%s\n", valueOrNone(printableList(scope.Files)), more(scope.FileCount, len(scope.Files)))
	}
	for _, warning := range exclusions.Warnings {
		fmt.Fprintf(
			out,
			"Warning: [check] rule %s matches no selected policy, so it excludes nothing\n",
			printable(warning.Rule),
		)
	}
	if exclusions.ExcludedFindings > 0 {
		fmt.Fprintf(out, "  %d finding(s) on excluded files were dropped\n", exclusions.ExcludedFindings)
	}
	if !verbose && len(exclusions.Scopes) > 0 {
		out.WriteString("  --verbose lists the files and rules each one resolved to.\n")
	}
}

// writeIncluded names the excluded files --include brought back into the
// hosted check. The rule scopes of [[check.exclude_rules]] still apply to
// them, so the line says so.
func writeIncluded(out *strings.Builder, included *service.IncludedFiles, verbose bool) {
	if included == nil || included.FileCount == 0 {
		return
	}
	fmt.Fprintf(
		out,
		"Checked because --include brought them back: %d changed file(s) that .bifrostignore or [check] exclude keeps out of checks; [[check.exclude_rules]] still apply to them\n",
		included.FileCount,
	)
	for i, file := range included.Files {
		if i == listedExcluded && !verbose {
			fmt.Fprintf(out, "  ... and %d more; --verbose or --format json lists them.\n", included.FileCount-i)
			return
		}
		fmt.Fprintf(out, "  %s\n", printable(file))
	}
	if extra := more(included.FileCount, len(included.Files)); extra != "" {
		fmt.Fprintf(out, "  ...%s\n", extra)
	}
}

func printableList(values []string) string {
	shown := make([]string, len(values))
	for i, value := range values {
		shown[i] = printable(value)
	}
	return strings.Join(shown, ", ")
}

func valueOrNone(value string) string {
	if value == "" {
		return "none"
	}
	return value
}

// more says how many a list left out, such as ` and 3 more`.
func more(total, listed int) string {
	if total > listed {
		return fmt.Sprintf(" and %d more", total-listed)
	}
	return ""
}

// Findings lists findings the way a human report lists its new ones, for a
// caller that shows only some of a check's findings.
func Findings(findings []service.Finding) string {
	var out strings.Builder
	writeBlock(&out, "New findings", findings, spanQuoter(nil))
	return out.String()
}

// writeBlock lists findings under heading. quote gives the text of a
// finding's span in the checked file, or "".
func writeBlock(out *strings.Builder, heading string, findings []service.Finding, quote func(service.Finding) string) {
	if len(findings) == 0 {
		return
	}
	out.WriteString(heading + "\n")
	for _, finding := range findings {
		fmt.Fprintf(
			out,
			"  [%s] %s: %s\n",
			printable(finding.Severity),
			printable(finding.PolicyID),
			printable(finding.Title),
		)
		// What the analyzer observed beyond the rule's sentence, and the
		// text it points at, are what tell one finding of a rule from the
		// next.
		if finding.Message != "" {
			fmt.Fprintf(out, "    Message: %s\n", printable(finding.Message))
		}
		fmt.Fprintf(out, "    Location: %s\n", findingLocation(finding))
		if text := quote(finding); text != "" {
			fmt.Fprintf(out, "    Code: `%s`\n", printable(text))
		}
		fmt.Fprintf(out, "    Certainty: %s\n", printable(finding.Certainty))
		// The id is what `slopcop ignore` takes; older services send none.
		if finding.ID != "" {
			fmt.Fprintf(out, "    ID: %s\n", printable(finding.ID))
		}
		if line := previouslyIgnoredLine(finding); line != "" {
			fmt.Fprintf(out, "    %s\n", line)
		}
		if line := suggestedWordLine(finding); line != "" {
			fmt.Fprintf(out, "    %s\n", line)
		}
		for _, candidate := range finding.RelatedLocations {
			candidatePath := printable(candidate.Path)
			if candidate.StartLine >= 1 {
				candidatePath = fmt.Sprintf("%s:%d", candidatePath, candidate.StartLine)
			}
			fmt.Fprintf(out, "    Candidate: %s", candidatePath)
			if candidate.Message != "" {
				fmt.Fprintf(out, " — %s", printable(candidate.Message))
			}
			out.WriteString("\n")
		}
		if finding.Dependency != nil {
			writeDependency(out, *finding.Dependency)
		}
		out.WriteString("\n")
	}
}

// writeDependency says which package a dependency advisory finding is about,
// how it got into the tree and how to fix it, such as:
//
//	Package: npm lodash@4.17.20, direct, from package.json
//	Advisory: GHSA-29mw-wpgm-hmr9 (CVE-2020-28500) https://osv.dev/vulnerability/GHSA-29mw-wpgm-hmr9
//	Fixed in: 4.17.21
//	Fix: npm install lodash@4.17.21 --save-exact
func writeDependency(out *strings.Builder, dependency service.Dependency) {
	// Direct is false also when the service could not tell, so only a chain
	// through another package says transitive.
	how := ""
	switch {
	case dependency.Direct:
		how = ", direct"
	case len(dependency.DependencyChain) > 1:
		how = ", transitive"
	}
	fmt.Fprintf(
		out,
		"    Package: %s %s@%s%s, from %s\n",
		printable(dependency.Ecosystem),
		printable(dependency.Package),
		printable(dependency.Version),
		how,
		printable(dependency.ManifestPath),
	)
	advisory := printable(dependency.AdvisoryID)
	if len(dependency.Aliases) > 0 {
		advisory += " (" + printableList(dependency.Aliases) + ")"
	}
	fmt.Fprintf(out, "    Advisory: %s %s\n", advisory, printable(dependency.SourceURL))
	if !dependency.Direct && len(dependency.DependencyChain) > 1 {
		shown := make([]string, len(dependency.DependencyChain))
		for i, step := range dependency.DependencyChain {
			shown[i] = printable(step)
		}
		fmt.Fprintf(out, "    Via: %s\n", strings.Join(shown, " → "))
	}
	if len(dependency.FixedVersions) > 0 {
		fmt.Fprintf(out, "    Fixed in: %s\n", printableList(dependency.FixedVersions))
	} else {
		// OSV lists fixes on the installed version's line only, so a later
		// major version may still fix it.
		out.WriteString("    Fixed in: no fix listed for this version line\n")
	}
	if dependency.UpgradeCommand != "" {
		// npm changes the manifest of the directory it runs in, and the
		// manifest path is relative to the repository root, not the
		// current directory.
		where := "at the repository root"
		if dir := path.Dir(dependency.ManifestPath); dir != "." {
			where = "in " + printable(dir) + "/ under the repository root"
		}
		fmt.Fprintf(out, "    Fix: %s (run %s)\n", printable(dependency.UpgradeCommand), where)
	}
}

// writeInlineSuppressed lists the findings inline `slopcop: ignore` comments
// accepted, with each comment, and counts the ones past the service's bound.
func writeInlineSuppressed(out *strings.Builder, response service.Response) {
	accepted := response.InlineSuppressed
	total := max(response.Summary.InlineSuppressed, len(accepted))
	if total == 0 {
		return
	}
	out.WriteString("Ignored inline by slopcop: ignore (never fail the check)\n")
	for _, finding := range accepted {
		location := printable(finding.Path)
		if finding.StartLine != nil {
			location = fmt.Sprintf("%s:%d", location, *finding.StartLine)
		}
		fmt.Fprintf(
			out,
			"  [%s] %s: %s\n    Location: %s\n    Ignored by: %s\n",
			printable(finding.Severity),
			printable(finding.PolicyID),
			printable(finding.Title),
			location,
			directiveLine(finding),
		)
		if finding.New {
			out.WriteString("    In this change\n")
		}
		out.WriteString("\n")
	}
	if unlisted := total - len(accepted); unlisted > 0 {
		fmt.Fprintf(out, "  and %d more\n\n", unlisted)
	}
}

// directiveLine describes the comment that accepted a finding, such as
// `blanket comment on line 11 -- generated code`.
func directiveLine(finding service.InlineSuppressedFinding) string {
	directive := finding.Directive
	what := "comment"
	if directive.Blanket {
		what = "blanket comment"
	} else if len(directive.Policies) > 0 {
		what = "comment for " + printable(strings.Join(directive.Policies, ", "))
	}
	if directive.Line != nil {
		what = fmt.Sprintf("%s on line %d", what, *directive.Line)
	}
	if directive.Reason != nil && *directive.Reason != "" {
		what += " -- " + printable(*directive.Reason)
	}
	return what
}

// writeDirectiveWarnings lists the inline comments that accepted nothing,
// each with what to do about it.
func writeDirectiveWarnings(out *strings.Builder, response service.Response) {
	warnings := response.DirectiveWarnings
	total := max(response.Summary.DirectiveWarnings, len(warnings))
	if total == 0 {
		return
	}
	out.WriteString("slopcop: ignore comments that ignore nothing (never fail the check)\n")
	for _, warning := range warnings {
		location := printable(warning.Path)
		if warning.Line != nil {
			location = fmt.Sprintf("%s:%d", location, *warning.Line)
		}
		fmt.Fprintf(out, "  %s: %s\n", location, directiveWarningText(warning))
	}
	if unlisted := total - len(warnings); unlisted > 0 {
		fmt.Fprintf(out, "  and %d more\n", unlisted)
	}
	out.WriteString("\n")
}

func directiveWarningText(warning service.DirectiveWarning) string {
	switch warning.Kind {
	case service.DirectiveMissingReason:
		return "a blanket ignore needs a reason after `--`; it ignores nothing until it has one"
	case service.DirectiveUnused:
		text := "matches no finding; name the right policy, move it onto or above the finding's line, or remove it"
		if len(warning.Policies) > 0 {
			text = "names " + printable(strings.Join(warning.Policies, ", ")) + ", which " + text
		}
		return text
	case service.DirectiveMalformed:
		if warning.Detail != "" {
			return "does not parse: " + printable(warning.Detail)
		}
		return "does not parse"
	default:
		return "ignores nothing (" + printable(warning.Kind) + ")"
	}
}

// previouslyIgnoredLine says a finding matches an ignored one whose code
// changed, and how to keep ignoring it, such as `Matches ignored finding
// f5a9bad1-… (code changed); ` + "`slopcop ignore 98a2d745-…`" + ` to keep
// ignoring it`.
func previouslyIgnoredLine(finding service.Finding) string {
	if finding.PreviouslyIgnored == "" {
		return ""
	}
	line := fmt.Sprintf("Matches ignored finding %s (code changed)", printable(finding.PreviouslyIgnored))
	if finding.ID == "" {
		return line
	}
	return fmt.Sprintf("%s; `slopcop ignore %s` to keep ignoring it", line, printable(finding.ID))
}

// suggestedWordLine names a misspelled-identifier finding's word and how to
// accept it, such as "Word: parsr; add it to the workspace dictionary with
// `slopcop dictionary add 98a2d745-…`".
func suggestedWordLine(finding service.Finding) string {
	if finding.SuggestedWord == "" {
		return ""
	}
	line := "Word: " + printable(finding.SuggestedWord)
	if finding.ID == "" {
		return line
	}
	return fmt.Sprintf("%s; add it to the workspace dictionary with `slopcop dictionary add %s`", line, printable(finding.ID))
}

// summaryLine is one line, like the first line of Bifrost's human report:
// the new findings, then how many were already in the code.
func summaryLine(response service.Response) string {
	fresh, existing := split(response.Findings)
	var notes []service.Finding
	var blocking []service.Finding
	for _, finding := range fresh {
		if finding.Severity == "info" {
			notes = append(notes, finding)
		} else {
			blocking = append(blocking, finding)
		}
	}
	scope := "No new findings"
	if onlyExcluded(response) {
		scope = "Nothing checked: every changed file is excluded by .slopcop/config.toml"
	}
	switch len(blocking) {
	case 0:
	case 1:
		scope = "1 new finding"
	default:
		scope = fmt.Sprintf("%d new findings", len(blocking))
	}
	if len(blocking) > 0 {
		scope = fmt.Sprintf("%s across %d file(s)", scope, filesWithFindings(blocking))
	}
	if len(notes) > 0 {
		noun := "notes"
		if len(notes) == 1 {
			noun = "note"
		}
		scope = fmt.Sprintf("%s; %d %s: %s", scope, len(notes), noun, printable(notes[0].Title))
	}
	// The service lists only the findings the change introduced or touched
	// and counts the rest; a service from before that also listed them.
	if count := max(response.Summary.ExistingFindings, len(existing)); count > 0 {
		scope = fmt.Sprintf("%s; %d already in the code", scope, count)
	}
	if count := remappedCount(response); count > 0 {
		scope = fmt.Sprintf("%s; %d match(es) an earlier ignore", scope, count)
	}
	if response.Summary.OmittedFindings > 0 {
		scope = fmt.Sprintf("%s; +%d not reported", scope, response.Summary.OmittedFindings)
	}
	// The service leaves out findings Bifrost did not prove unless asked for
	// all; say how many, so a clean line is not read as none at all.
	if count := response.Summary.LessCertainFindings; count != nil && *count > 0 {
		scope = fmt.Sprintf("%s; %d less certain not shown (--certainty all)", scope, *count)
	}
	state := "Analysis complete"
	switch {
	case response.Failure != "":
		state = "Analysis did not complete: " + printable(response.Failure)
	case response.Summary.IncompletePolicies > 0:
		state = fmt.Sprintf(
			"Analysis incomplete: %d check(s) did not complete",
			response.Summary.IncompletePolicies,
		)
	}
	return scope + " | " + state
}

// filesWithFindings counts files with at least one of findings, not files
// the change touches.
func filesWithFindings(findings []service.Finding) int {
	paths := make(map[string]bool, len(findings))
	for _, finding := range findings {
		paths[finding.Path] = true
	}
	return len(paths)
}

// omittedNotice says what the omitted findings mean, for each format to say.
// The service counts only new findings here: a check keeps the findings the
// change introduced or touched first, and counts the ones that were already
// in the code in `existingFindings` instead.
func omittedNotice(response service.Response) string {
	omitted := response.Summary.OmittedFindings
	if omitted == 0 {
		return ""
	}
	return fmt.Sprintf(
		"%d more new finding(s) were not reported because the change has more "+
			"than a check may report; the most severe are listed",
		omitted,
	)
}

// incompleteLine names the incomplete checks, such as
// `Incomplete: acme.slow (timed_out), and 3 more`.
// A check with a detail says it after the reason:
// `acme.rule (unsupported: type=taint_evaluation)`.
// When most named checks share one reason, it is said once, up front, and
// only the others carry their own:
// `Incomplete (48 of 50 named: unreliable): acme.a, acme.b, acme.c (timed_out), and 157 more`.
// When the service names run failures, their lines have said those reasons
// already, so a check one of them covers carries only its id.
func incompleteLine(response service.Response) string {
	if len(response.Incomplete) == 0 {
		return ""
	}
	prefix := "Incomplete: "
	said := make(map[[2]string]bool, len(response.RunFailures))
	for _, failure := range response.RunFailures {
		said[[2]string{failure.Reason, failure.Detail}] = true
	}
	shared, ok := sharedReason(response.Incomplete)
	if len(said) > 0 {
		ok = false
	}
	if ok {
		sharedWhy := printable(why(shared.Reason, shared.Detail))
		if shared.Policies == len(response.Incomplete) {
			prefix = fmt.Sprintf("Incomplete (all %d named: %s): ", shared.Policies, sharedWhy)
		} else {
			prefix = fmt.Sprintf("Incomplete (%d of %d named: %s): ", shared.Policies, len(response.Incomplete), sharedWhy)
		}
	}
	named := make([]string, 0, len(response.Incomplete)+1)
	for _, policy := range response.Incomplete {
		if said[[2]string{policy.Reason, policy.Detail}] ||
			(ok && policy.Reason == shared.Reason && policy.Detail == shared.Detail) {
			named = append(named, printable(policy.PolicyID))
			continue
		}
		named = append(named, fmt.Sprintf("%s (%s)", printable(policy.PolicyID), printable(incompleteWhy(policy))))
	}
	if unnamed := incompleteUnlisted(response); unnamed > 0 {
		named = append(named, fmt.Sprintf("and %d more", unnamed))
	}
	return prefix + strings.Join(named, ", ")
}

// runFailureLine says one cause that left a whole analyzer run incomplete,
// such as `Analyzer run failed (unreliable: type=incomplete
// reasons=analyzer_process_failed exit_code=137): 207 check(s) did not
// complete`.
func runFailureLine(failure service.RunFailure) string {
	return fmt.Sprintf(
		"Analyzer run failed (%s): %d check(s) did not complete",
		printable(why(failure.Reason, failure.Detail)), failure.Policies,
	)
}

// ruleFileLine says why one of the repository's own rule files did not load,
// compile or run, in the analyzer's words and at its place in the file, such
// as `Rule acme.ledger (line 3, column 14): resolved-call :proof declared
// requires an active semantic-model callable`. Empty when the service sent no
// diagnostic, as for a catalog rule.
func ruleFileLine(policy service.IncompletePolicy) string {
	if policy.Diagnostic == nil || policy.Diagnostic.Message == "" {
		return ""
	}
	return fmt.Sprintf("Rule %s%s: %s", printable(policy.PolicyID), rulePlace(*policy.Diagnostic), printable(policy.Diagnostic.Message))
}

// rulePlace is ` (line 3, column 14)`, ` (line 3)` or nothing.
func rulePlace(diagnostic service.PolicyFileDiagnostic) string {
	switch {
	case diagnostic.Line == nil:
		return ""
	case diagnostic.Column == nil:
		return fmt.Sprintf(" (line %d)", *diagnostic.Line)
	default:
		return fmt.Sprintf(" (line %d, column %d)", *diagnostic.Line, *diagnostic.Column)
	}
}

// incompleteWhy is a check's reason, followed by its detail when it has one.
func incompleteWhy(policy service.IncompletePolicy) string {
	return why(policy.Reason, policy.Detail)
}

func why(reason, detail string) string {
	if detail == "" {
		return reason
	}
	return reason + ": " + detail
}

// incompleteUnlisted counts the incomplete checks the service counted but did
// not name: it names at most 50.
func incompleteUnlisted(response service.Response) int {
	return max(response.Summary.IncompletePolicies-len(response.Incomplete), 0)
}

// incompleteReason is one reason, with its detail, and how many of the named
// incomplete checks gave it.
type incompleteReason struct {
	Reason   string `json:"reason"`
	Detail   string `json:"detail,omitempty"`
	Policies int    `json:"policies"`
}

// incompleteReasons groups the named incomplete checks by reason and detail,
// most common first, so a run where most checks failed for one cause says it
// once.
func incompleteReasons(policies []service.IncompletePolicy) []incompleteReason {
	type key struct{ reason, detail string }
	counts := make(map[key]int, len(policies))
	for _, policy := range policies {
		counts[key{policy.Reason, policy.Detail}]++
	}
	reasons := make([]incompleteReason, 0, len(counts))
	for k, count := range counts {
		reasons = append(reasons, incompleteReason{Reason: k.reason, Detail: k.detail, Policies: count})
	}
	sort.Slice(reasons, func(i, j int) bool {
		a, b := reasons[i], reasons[j]
		if a.Policies != b.Policies {
			return a.Policies > b.Policies
		}
		if a.Reason != b.Reason {
			return a.Reason < b.Reason
		}
		return a.Detail < b.Detail
	})
	return reasons
}

// sharedReason is the reason more than half of two or more named incomplete
// checks share, if there is one.
func sharedReason(policies []service.IncompletePolicy) (incompleteReason, bool) {
	if len(policies) < 2 {
		return incompleteReason{}, false
	}
	top := incompleteReasons(policies)[0]
	return top, top.Policies*2 > len(policies)
}

// inconclusiveCheck is one inconclusive check as the reports name it.
type inconclusiveCheck struct {
	PolicyID string `json:"policyId"`
	Reason   string `json:"reason"`
	// Detail is the service's detail for the check, when it sent one.
	Detail string `json:"detail,omitempty"`
	// Reasons are the analyzer's reason codes, read from Detail, when it
	// names any.
	Reasons []string `json:"reasons,omitempty"`
	// DeclaredReasons is what the rule's author wrote about why the rule
	// ends inconclusive here, when it does so on purpose.
	DeclaredReasons []string `json:"declaredReasons,omitempty"`
	// Files are the repository paths the verdict concerns, when the service
	// named them all.
	Files []string `json:"files,omitempty"`
	// Elsewhere says the check concerns only files the change does not
	// write. Without it, it may concern the change itself.
	Elsewhere bool `json:"elsewhere"`
}

// inconclusiveChecks merges the service's two lists, sorted by policy id.
// The elsewhere checks are a subset of the others and both lists are cut at
// the same bound in id order, so the flag is exact for every check listed. A
// service from before `inconclusive` sent only the elsewhere list.
func inconclusiveChecks(response service.Response) []inconclusiveCheck {
	elsewhere := make(map[string]bool, len(response.InconclusiveElsewhere))
	for _, policy := range response.InconclusiveElsewhere {
		elsewhere[policy.PolicyID] = true
	}
	checks := []inconclusiveCheck{}
	seen := make(map[string]bool)
	for _, list := range [][]service.IncompletePolicy{response.Inconclusive, response.InconclusiveElsewhere} {
		for _, policy := range list {
			if seen[policy.PolicyID] {
				continue
			}
			seen[policy.PolicyID] = true
			checks = append(checks, inconclusiveCheck{
				PolicyID:        policy.PolicyID,
				Reason:          policy.Reason,
				Detail:          policy.Detail,
				Reasons:         reasonCodes(policy.Detail),
				DeclaredReasons: policy.DeclaredReasons,
				Files:           policy.Files,
				Elsewhere:       elsewhere[policy.PolicyID],
			})
		}
	}
	sort.Slice(checks, func(i, j int) bool { return checks[i].PolicyID < checks[j].PolicyID })
	return checks
}

// inconclusiveCounts is how many checks were inconclusive, and how many of
// them concern only files the change does not write. The summary counts
// past the listed bound.
func inconclusiveCounts(response service.Response, checks []inconclusiveCheck) (total, elsewhere int) {
	for _, check := range checks {
		if check.Elsewhere {
			elsewhere++
		}
	}
	return max(response.Summary.Inconclusive, len(checks)),
		max(response.Summary.InconclusiveElsewhere, elsewhere)
}

// inconclusiveLine counts the inconclusive checks, such as `Inconclusive: 23
// check(s), 3 only about files the change does not write; they never fail
// the check. --verbose names them.`
func inconclusiveLine(response service.Response, options Options) string {
	checks := inconclusiveChecks(response)
	total, elsewhere := inconclusiveCounts(response, checks)
	if total == 0 {
		return ""
	}
	line := fmt.Sprintf("Inconclusive: %d check(s)", total)
	switch {
	case changeCovered(response, options):
		line += ", all only about files the change does not write, so every check finished on the files the change writes"
	case elsewhere > 0:
		line = fmt.Sprintf("%s, %d only about files the change does not write", line, elsewhere)
	}
	line += "; they never fail the check."
	if len(checks) > 0 {
		line += " --verbose names them and says why."
	}
	return line
}

// writeInconclusive names each inconclusive check, one per line, followed by
// any reasons its rule's author gave, counts the ones past the listed bound,
// explains their reason codes, and says what a clean result is worth.
func writeInconclusive(out *strings.Builder, response service.Response, options Options) {
	checks := inconclusiveChecks(response)
	total, elsewhere := inconclusiveCounts(response, checks)
	if total == 0 {
		return
	}
	out.WriteString("Inconclusive (never fail the check)\n")
	for _, check := range checks {
		where := ""
		switch {
		case check.Elsewhere:
			where = " (only files the change does not write)"
		case len(check.Files) == 0:
			where = " (files not named, so it may concern the change)"
		}
		detail := ""
		if check.Detail != "" {
			detail = " (" + printable(check.Detail) + ")"
		}
		fmt.Fprintf(out, "  %s%s%s%s\n", printable(check.PolicyID), detail, inconclusiveFiles(check.Files), where)
		for _, reason := range check.DeclaredReasons {
			fmt.Fprintf(out, "    The rule says: %s\n", printable(reason))
		}
	}
	if unnamed := inconclusiveUnlisted(response, checks); unnamed > 0 {
		fmt.Fprintf(out, "  and %d more\n", unnamed)
	}
	writeInconclusiveReasons(out, checks)
	switch {
	case changeCovered(response, options):
		out.WriteString("Every check finished on the files the change writes.\n")
	case total > elsewhere:
		out.WriteString(inconclusiveAdvice + "\n")
	}
}

// changeCovered says the inconclusive checks are no reason to doubt the
// change itself: the analysis completed, some checks were inconclusive, and
// the service placed every one of them only in files the change does not
// write. It is false whenever any check did not complete or ran on part of
// its scope, any inconclusive check could not be placed, none was
// inconclusive, or part of the change was left out of the check: a file
// omitted for size, or files or rules .slopcop/config.toml [check] excluded.
func changeCovered(response service.Response, options Options) bool {
	if response.Failure != "" || response.Summary.IncompletePolicies > 0 || len(response.Incomplete) > 0 ||
		len(response.Checks) > 0 || len(options.OmittedFiles) > 0 ||
		response.Summary.ExcludedFiles > 0 || response.Summary.ExcludedPairs > 0 ||
		(response.Exclusions != nil && (response.Exclusions.ExcludedFiles > 0 || response.Exclusions.ExcludedPairs > 0)) {
		return false
	}
	switch response.Status {
	case service.StatusClean, service.StatusFindings:
	default:
		return false
	}
	total, elsewhere := inconclusiveCounts(response, inconclusiveChecks(response))
	return total > 0 && elsewhere == total
}

// maxInconclusiveFiles is how many of an inconclusive check's files the
// human report names before it counts the rest.
const maxInconclusiveFiles = 5

// inconclusiveFiles says which files an inconclusive check concerns, such
// as ` in src/a.rs, src/b.rs`, or nothing when the service did not name them.
func inconclusiveFiles(files []string) string {
	if len(files) == 0 {
		return ""
	}
	named := files[:min(len(files), maxInconclusiveFiles)]
	printed := make([]string, len(named))
	for i, file := range named {
		printed[i] = printable(file)
	}
	text := " in " + strings.Join(printed, ", ")
	if rest := len(files) - len(named); rest > 0 {
		text += fmt.Sprintf(", and %d more file(s)", rest)
	}
	return text
}

// sharedOverrideNote names who made the shared override a finding was left
// out by, and why, or "" for an override only this clone has.
func sharedOverrideNote(f review.OverriddenFinding) string {
	if f.Reason == "" {
		return ""
	}
	by := "an unrecorded account"
	if f.SharedBy != "" {
		by = printable(f.SharedBy)
	}
	return fmt.Sprintf("\n      Overridden for the workspace by %s, %s: %s", by, printable(f.Actor), printable(f.Reason))
}

// Printable keeps control and bidirectional-override characters from hostile
// repository content off the terminal, as a report does.
func Printable(value string) string { return printable(value) }

// printable keeps control and bidirectional-override characters from hostile
// repository content off the terminal.
func printable(value string) string {
	return strings.Map(func(r rune) rune {
		if unicode.IsControl(r) || (r >= '‪' && r <= '‮') || (r >= '⁦' && r <= '⁩') {
			return unicode.ReplacementChar
		}
		return r
	}, value)
}

// jsonReport is the document `--format json` prints: what an agent needs from
// stdout. Findings lists the new findings, then, with --show-existing, any
// existing ones a service from before BrokkAi/bifrost-service#760 still
// sent; summary counts both either way.
type jsonReport struct {
	OmittedFiles []OmittedFile         `json:"omittedFiles,omitempty"`
	BinaryFiles  []BinaryFile          `json:"binaryFiles,omitempty"`
	Checks       []service.CheckNotice `json:"checks,omitempty"`
	// Setup is what the service says the caller's setup is missing, for an
	// agent to pass on to its user once. See service.SetupNote.
	Setup []service.SetupNote `json:"setup,omitempty"`
	// PullRequestOverlap is the service's note that the SlopCop GitHub App
	// also started a static check of the workflow's pull request head.
	// `slopcop comment` puts it in the job summary.
	PullRequestOverlap *service.PullRequestOverlap `json:"pullRequestOverlap,omitempty"`
	// CheckID is the check that answered. A service from before it omits
	// it.
	CheckID  string `json:"checkId,omitempty"`
	Status   string `json:"status"`
	Approved bool   `json:"approved"`
	// StaticStatus preserves the hosted status when the combined status differs.
	StaticStatus string `json:"staticStatus,omitempty"`
	// ExitReason says which findings made the check exit 1. It is set only
	// when the check exited 1.
	ExitReason string `json:"exitReason,omitempty"`
	// AdvisoryFindings counts the new static findings below the push level:
	// they did not keep Approved from being true, but a pull request check
	// fails on them. It is omitted when there are none.
	AdvisoryFindings int `json:"advisoryFindings,omitempty"`
	// Review is the local verdict, when one ran.
	Review *reviewJSON `json:"review,omitempty"`
	// ReviewSkipped is why the local review did not run. It is set only
	// when it did not.
	ReviewSkipped string `json:"reviewSkipped,omitempty"`
	BaseCommit    string `json:"baseCommit"`
	// Certainty is "all" when the check ran with --certainty all; it is
	// omitted for definite.
	Certainty string `json:"certainty,omitempty"`
	// Workspace is the id of the workspace the check ran in, when the
	// command chose one; it is omitted for the login's own.
	Workspace string `json:"workspace,omitempty"`
	// Service is the URL of the service the check ran against. It is
	// omitted when the check reached none.
	Service    string                     `json:"service,omitempty"`
	Summary    summaryJSON                `json:"summary"`
	Findings   []service.Finding          `json:"findings"`
	Incomplete []service.IncompletePolicy `json:"incomplete"`
	// IncompleteUnlisted counts the incomplete checks summary.incompletePolicies
	// counts but incomplete does not name, because the service names at most
	// 50. It is set only when the list was cut.
	IncompleteUnlisted int `json:"incompleteUnlisted,omitempty"`
	// IncompleteReasons groups the named incomplete checks by reason and
	// detail, most common first. It is set only when a check did not complete.
	IncompleteReasons []incompleteReason `json:"incompleteReasons,omitempty"`
	// Inconclusive names the checks summary.inconclusive counts, up to the
	// service's bound. They never change the status.
	// RunFailures is the service's list of causes that left a whole analyzer
	// run incomplete, as it sent it. It is set only when there is one.
	RunFailures  []service.RunFailure `json:"runFailures,omitempty"`
	Inconclusive []inconclusiveCheck  `json:"inconclusive"`
	// InconclusiveUnlisted counts the inconclusive checks summary.inconclusive
	// counts but inconclusive does not name. It is set only when the list was
	// cut.
	InconclusiveUnlisted int `json:"inconclusiveUnlisted,omitempty"`
	// InconclusiveReasons groups the named inconclusive checks by the
	// analyzer's reason code, most common first, each with what it means in
	// plain words when the CLI knows the code. It is set only when a named
	// check gave a code.
	InconclusiveReasons []inconclusiveReason `json:"inconclusiveReasons,omitempty"`
	// ChangeCovered is set only when some checks were inconclusive, every
	// one concerns only files the change does not write, every other check
	// completed in full, and no part of the change was omitted or excluded:
	// the inconclusive verdicts say nothing about the change itself.
	ChangeCovered bool   `json:"changeCovered,omitempty"`
	Failure       string `json:"failure,omitempty"`
	// RepositoryAdded is set only when the check added the repository to
	// the workspace.
	RepositoryAdded bool `json:"repositoryAdded,omitempty"`
	// AddedToWorkspace names the workspace the repository was added to. It
	// is set only with RepositoryAdded.
	AddedToWorkspace *AddedWorkspace `json:"addedToWorkspace,omitempty"`
	// PullRequestChecksTurnedOn is set only when the check turned the
	// workspace's Check pull requests setting on for the repository.
	PullRequestChecksTurnedOn *PullRequestChecksTurnedOn `json:"pullRequestChecksTurnedOn,omitempty"`
	// ReusedFrom is the service's: the workspace member whose identical
	// check answered this one, set only when another login started it.
	ReusedFrom *service.ReusedFrom `json:"reusedFrom,omitempty"`
	// InlineSuppressed is the service's list of findings inline
	// `slopcop: ignore` comments accepted, as it sent it; summary counts
	// them all. It is set only when there is one.
	InlineSuppressed []service.InlineSuppressedFinding `json:"inlineSuppressed,omitempty"`
	// DirectiveWarnings is the service's list of inline comments that
	// accepted nothing. It is set only when there is one.
	DirectiveWarnings []service.DirectiveWarning `json:"directiveWarnings,omitempty"`
	// EmptyChange is set only when the patch was empty.
	EmptyChange bool `json:"emptyChange,omitempty"`
	// Exclusions is what .slopcop/config.toml [check] excluded, as the
	// service sent it. It is set only when the checked tree has [check].
	Exclusions *service.Exclusions `json:"exclusions,omitempty"`
	// RepositoryFailOn is the repository's [check] fail_on, as the service
	// sent it. It is set only when the checked tree or its base sets one.
	RepositoryFailOn *service.RepositoryFailOn `json:"repositoryFailOn,omitempty"`
	// SkillUpdated is set only when this run wrote the skill.
	SkillUpdated []SkillUpdate `json:"skillUpdated,omitempty"`
	// RepositorySize is the service's measure of the check's checkout, as
	// it sent it. A service from before it omits it.
	RepositorySize *service.RepositorySize `json:"repositorySize,omitempty"`
	// SizeBreakdown is set only when repositorySize.nearLimit is: the
	// largest paths of the base tree, measured locally.
	SizeBreakdown *reposize.Breakdown `json:"sizeBreakdown,omitempty"`
	// LargeFiles is set only when a source file of the checked tree is near
	// or over the 1 MiB per-file limit, measured locally.
	LargeFiles *largefiles.Report `json:"largeFiles,omitempty"`
	// OrgRules names the owner's shared rules the check ran, as the service
	// sent it. It is set only when the check ran some.
	OrgRules *service.OrgRules `json:"orgRules,omitempty"`
	// Credits is what funds the workspace's next checks, as the service sent
	// it. It is set only for a workspace that is charged for checks.
	Credits *service.Credits `json:"credits,omitempty"`
	// Changes is the workspace's plan when it is priced by reviewed change,
	// as the service sent it, in place of Credits. It is set only by a
	// service that prices by change.
	Changes *service.Changes `json:"changes,omitempty"`
	// Health is set only when the repository's code health is in its watch
	// or refactor band, or the change edits one of its top refactor
	// hotspots. It never changes the status.
	Health *Health `json:"health,omitempty"`
}

// LowCreditsLine is the one line to print when the service says the
// workspace's free checks and credits are running low, and empty otherwise.
func LowCreditsLine(credits *service.Credits) string {
	if credits == nil || !credits.Low {
		return ""
	}
	where := "on the Credits page in SlopCop"
	if credits.TopUpURL != "" {
		where = "at " + credits.TopUpURL
	}
	noun := "checks"
	if credits.ChecksLeft == 1 {
		noun = "check"
	}
	return fmt.Sprintf("slopcop: %d %s left on this workspace's free checks and credits; add credits %s", credits.ChecksLeft, noun, where)
}

// LowChangesLine is the one line to print when the service says the
// workspace's plan is running low on changes, has run out, or is paused, and
// empty otherwise.
func LowChangesLine(changes *service.Changes) string {
	if changes == nil {
		return ""
	}
	where := "on the Credits page in SlopCop"
	if changes.PlanURL != "" {
		where = "at " + changes.PlanURL
	}
	end := changes.PeriodEnd()
	act := "a workspace owner can change the plan, or add change credits, raise the spend cap, or both, as the Credits page shows, "
	if changes.Plan == "free" {
		// Free has no change credits.
		act = "a workspace owner can move to a paid plan "
	}
	switch {
	case changes.Paused():
		return "slopcop: this workspace's plan is paused, so the static check of a change is skipped (neutral, not failed); a workspace owner picks a plan " + where
	case changes.RunOut:
		until := "until the next period"
		if end != "" {
			until = "until " + end
		}
		return fmt.Sprintf("slopcop: this workspace has no changes left on its plan this period: the static check of a new change is skipped (neutral, not failed) %s; %s%s", until, act, where)
	case changes.Low && changes.ChangesLeft != nil:
		text := fmt.Sprintf("slopcop: %s left on this workspace's plan this period", service.CountNoun(*changes.ChangesLeft, "change"))
		if end != "" {
			text += " (until " + end + ")"
		}
		if changes.CreditsSpendable > 0 {
			text += fmt.Sprintf(", and %s", service.CountNoun(changes.CreditsSpendable, "change credit"))
		}
		return text + "; " + act + where
	}
	return ""
}

// LowBalanceLine is the one line about what funds the workspace's next
// checks, from whichever of credits and changes the service sent: changes
// under per-change pricing, credits otherwise. Empty when neither is low.
func LowBalanceLine(credits *service.Credits, changes *service.Changes) string {
	if changes != nil {
		return LowChangesLine(changes)
	}
	return LowCreditsLine(credits)
}

func writeJSON(w io.Writer, response service.Response, options Options) error {
	inconclusive := inconclusiveChecks(response)
	return encode(w, jsonReport{
		OmittedFiles:              options.OmittedFiles,
		BinaryFiles:               options.BinaryFiles,
		CheckID:                   response.CheckID,
		Status:                    status(response.Status, options),
		Checks:                    response.Checks,
		Setup:                     response.Setup,
		PullRequestOverlap:        response.PullRequestOverlap,
		Approved:                  options.Approved,
		StaticStatus:              options.StaticStatus,
		ExitReason:                options.ExitReason,
		AdvisoryFindings:          options.AdvisoryFindings,
		Review:                    reviewValue(options.Review),
		ReviewSkipped:             options.ReviewSkipped,
		BaseCommit:                response.BaseCommit,
		Certainty:                 options.Certainty,
		Workspace:                 options.Workspace,
		Service:                   options.Service,
		Summary:                   summaryValue(response.Summary, options.Review),
		Findings:                  listed(response, options),
		Incomplete:                response.Incomplete,
		IncompleteUnlisted:        incompleteUnlisted(response),
		IncompleteReasons:         incompleteReasons(response.Incomplete),
		RunFailures:               response.RunFailures,
		Inconclusive:              inconclusive,
		InconclusiveUnlisted:      inconclusiveUnlisted(response, inconclusive),
		InconclusiveReasons:       inconclusiveReasons(inconclusive),
		ChangeCovered:             changeCovered(response, options),
		Failure:                   response.Failure,
		RepositoryAdded:           response.RepositoryAdded,
		AddedToWorkspace:          options.AddedTo,
		PullRequestChecksTurnedOn: options.PullRequestChecksTurnedOn,
		ReusedFrom:                response.ReusedFrom,
		InlineSuppressed:          response.InlineSuppressed,
		DirectiveWarnings:         response.DirectiveWarnings,
		EmptyChange:               options.EmptyChange,
		SkillUpdated:              options.SkillUpdated,
		Exclusions:                response.Exclusions,
		RepositoryFailOn:          response.RepositoryFailOn,
		RepositorySize:            response.RepositorySize,
		SizeBreakdown:             options.SizeBreakdown,
		LargeFiles:                options.LargeFiles,
		OrgRules:                  response.OrgRules,
		Credits:                   response.Credits,
		Changes:                   response.Changes,
		Health:                    options.Health,
	}, "json report")
}

// inconclusiveUnlisted counts the inconclusive checks the service counted but
// did not name.
func inconclusiveUnlisted(response service.Response, checks []inconclusiveCheck) int {
	total, _ := inconclusiveCounts(response, checks)
	return total - len(checks)
}

// pendingReport is the document `--format json` prints for a check that was
// still running when --timeout ran out.
type pendingReport struct {
	OmittedFiles  []OmittedFile `json:"omittedFiles,omitempty"`
	BinaryFiles   []BinaryFile  `json:"binaryFiles,omitempty"`
	Status        string        `json:"status"`
	Approved      bool          `json:"approved"`
	StaticStatus  string        `json:"staticStatus,omitempty"`
	ExitReason    string        `json:"exitReason,omitempty"`
	Review        *reviewJSON   `json:"review,omitempty"`
	ReviewSkipped string        `json:"reviewSkipped,omitempty"`
	RetryAfter    int           `json:"retryAfter"`
	Message       string        `json:"message"`
	Remedy        string        `json:"remedy"`
	SkillUpdated  []SkillUpdate `json:"skillUpdated,omitempty"`
	// LargeFiles is the checked tree's source files near or over the 1 MiB
	// per-file limit, measured locally.
	LargeFiles *largefiles.Report `json:"largeFiles,omitempty"`
}

// writePendingBase renders a check that is still running. The human format
// prints nothing on stdout: the message is on stderr and the exit code is 3.
func writePendingBase(w io.Writer, pending service.Pending, format string, options Options) error {
	switch format {
	case "", FormatHuman:
		return nil
	case FormatJSON:
		return encode(w, pendingReport{
			OmittedFiles:  options.OmittedFiles,
			BinaryFiles:   options.BinaryFiles,
			Status:        status(service.StatusPending, options),
			StaticStatus:  options.StaticStatus,
			ExitReason:    options.ExitReason,
			Approved:      options.Approved,
			Review:        reviewValue(options.Review),
			ReviewSkipped: options.ReviewSkipped,
			RetryAfter:    pending.RetryAfter,
			Message:       pending.Message,
			Remedy:        pending.Remedy,
			SkillUpdated:  options.SkillUpdated,
			LargeFiles:    options.LargeFiles,
		}, "json report")
	case FormatSARIF:
		return encode(w, sarifLogWithReview(options, sarifRun{
			Tool:    sarifTool{Driver: sarifDriver{Name: "SlopCop", InformationURI: "https://slopcop.com", Rules: []sarifRule{}}},
			Results: []sarifResult{},
			Invocations: []sarifInvocation{{
				ExecutionSuccessful: false,
				ToolExecutionNotifications: []sarifNotification{{
					Level:      "note",
					Message:    sarifMessage{Text: strings.TrimSpace(pending.Message + " " + pending.Remedy)},
					Descriptor: &sarifDescriptor{ID: "slopcop.pending"},
					Properties: map[string]any{"slopcop.retryAfter": pending.RetryAfter},
				}},
			}},
			Properties: runProperties(map[string]any{"slopcop.status": service.StatusPending}, options),
		}), "sarif report")
	default:
		return fmt.Errorf("unknown format %q (expected human, json, or sarif)", format)
	}
}

// NoChecksLeftCode is the skip of a static check the service refused because
// the workspace has no checks or credits left to pay for it.
const NoChecksLeftCode = "no_checks_left"

// Skipped is a static check that did not run: the CLI did not send it because
// the repository is inactive or no changed files remain in scope, or the
// service refused it because the workspace is out of checks. Nothing was
// checked statically; it is not a pass.
type Skipped struct {
	Code       string
	State      string
	Repository string
	Message    string
	// Remedy says what to do about the skip, for one a person can clear.
	Remedy string
	// TopUpURL is where to add checks or upgrade, when the service named it.
	TopUpURL string
	// Changes is the workspace's plan, for a workspace priced by change
	// whose check was skipped because its plan ran out or is paused.
	Changes *service.Changes
	// Exclusions is set on a check whose every changed file .bifrostignore
	// or [check] exclude keeps out of checks: what the CLI found locally,
	// with OnlyExcluded set, in the shape the service reports it.
	Exclusions *service.Exclusions
}

// skippedReport is the document `--format json` prints for a skipped check.
type skippedReport struct {
	OmittedFiles  []OmittedFile `json:"omittedFiles,omitempty"`
	BinaryFiles   []BinaryFile  `json:"binaryFiles,omitempty"`
	Status        string        `json:"status"`
	Approved      bool          `json:"approved"`
	StaticStatus  string        `json:"staticStatus,omitempty"`
	ExitReason    string        `json:"exitReason,omitempty"`
	Review        *reviewJSON   `json:"review,omitempty"`
	ReviewSkipped string        `json:"reviewSkipped,omitempty"`
	Code          string        `json:"code"`
	State         string        `json:"state"`
	Repository    string        `json:"repository"`
	Message       string        `json:"message"`
	// Remedy and TopUpURL are set on a skip a person can clear, such as a
	// workspace out of checks.
	Remedy   string `json:"remedy,omitempty"`
	TopUpURL string `json:"topUpUrl,omitempty"`
	// Changes is set on a skip of a workspace priced by change whose plan
	// ran out or is paused.
	Changes *service.Changes `json:"changes,omitempty"`
	// EmptyChange marks a skip with nothing left to send.
	EmptyChange bool `json:"emptyChange,omitempty"`
	// Exclusions is set when every changed file was excluded from checks.
	Exclusions   *service.Exclusions `json:"exclusions,omitempty"`
	SkillUpdated []SkillUpdate       `json:"skillUpdated,omitempty"`
	// LargeFiles is the checked tree's source files near or over the 1 MiB
	// per-file limit, measured locally.
	LargeFiles *largefiles.Report `json:"largeFiles,omitempty"`
}

// writeSkippedBase renders a check that was not sent because the repository is not
// active. The human format prints nothing on stdout: the CLI says why on
// stderr and exits 0, as an automatic path asked it to. The machine formats
// carry the skip, so it cannot be mistaken for a clean check.
func writeSkippedBase(w io.Writer, skipped Skipped, format string, options Options) error {
	switch format {
	case "", FormatHuman:
		return nil
	case FormatJSON:
		return encode(w, skippedReport{
			OmittedFiles:  options.OmittedFiles,
			BinaryFiles:   options.BinaryFiles,
			Status:        status("skipped", options),
			StaticStatus:  options.StaticStatus,
			ExitReason:    options.ExitReason,
			Approved:      options.Approved,
			Review:        reviewValue(options.Review),
			ReviewSkipped: options.ReviewSkipped,
			Code:          skipped.Code,
			State:         skipped.State,
			Repository:    skipped.Repository,
			Message:       skipped.Message,
			Remedy:        skipped.Remedy,
			TopUpURL:      skipped.TopUpURL,
			Changes:       skipped.Changes,
			EmptyChange:   options.EmptyChange,
			Exclusions:    skipped.Exclusions,
			SkillUpdated:  options.SkillUpdated,
			LargeFiles:    options.LargeFiles,
		}, "json report")
	case FormatSARIF:
		return encode(w, sarifLogWithReview(options, sarifRun{
			Tool:    sarifTool{Driver: sarifDriver{Name: "SlopCop", InformationURI: "https://slopcop.com", Rules: []sarifRule{}}},
			Results: []sarifResult{},
			Invocations: []sarifInvocation{{
				ExecutionSuccessful: false,
				ToolExecutionNotifications: []sarifNotification{{
					Level:      "note",
					Message:    sarifMessage{Text: skippedText(skipped)},
					Descriptor: &sarifDescriptor{ID: skipped.Code},
					Properties: map[string]any{"slopcop.state": skipped.State},
				}},
			}},
			Properties: runProperties(skippedProperties(skipped), options),
		}), "sarif report")
	default:
		return fmt.Errorf("unknown format %q (expected human, json, or sarif)", format)
	}
}

// skippedText is a skip's message and, when it has one, its remedy.
func skippedText(skipped Skipped) string {
	if skipped.Remedy == "" {
		return skipped.Message
	}
	return skipped.Message + " " + skipped.Remedy
}

// skippedProperties are a skipped run's SARIF properties: its status, and
// for a change every file of which is excluded, the same slopcop.onlyExcluded
// and slopcop.exclusions a service report carries.
func skippedProperties(skipped Skipped) map[string]any {
	properties := map[string]any{"slopcop.status": "skipped"}
	if skipped.TopUpURL != "" {
		properties["slopcop.topUpUrl"] = skipped.TopUpURL
	}
	if skipped.Exclusions != nil {
		properties["slopcop.onlyExcluded"] = skipped.Exclusions.OnlyExcluded
		properties["slopcop.exclusions"] = skipped.Exclusions
	}
	return properties
}

// failureReport is the document `--format json` prints for a check the
// service refused: its closed error code, verbatim message and remedy, and
// whether the same request may succeed later.
type failureReport struct {
	OmittedFiles  []OmittedFile `json:"omittedFiles,omitempty"`
	BinaryFiles   []BinaryFile  `json:"binaryFiles,omitempty"`
	Status        string        `json:"status"`
	Approved      bool          `json:"approved"`
	StaticStatus  string        `json:"staticStatus,omitempty"`
	ExitReason    string        `json:"exitReason,omitempty"`
	Review        *reviewJSON   `json:"review,omitempty"`
	ReviewSkipped string        `json:"reviewSkipped,omitempty"`
	Code          string        `json:"code"`
	Message       string        `json:"message"`
	Remedy        string        `json:"remedy"`
	Retryable     bool          `json:"retryable"`
	// RetryAfterSeconds is how long the service asked the caller to wait
	// before retrying, such as for rate_limited; absent when it named no wait.
	RetryAfterSeconds int           `json:"retryAfterSeconds,omitempty"`
	InstallURL        string        `json:"installUrl,omitempty"`
	TopUpURL          string        `json:"topUpUrl,omitempty"`
	SkillUpdated      []SkillUpdate `json:"skillUpdated,omitempty"`
	// LargeFiles is the checked tree's source files near or over the 1 MiB
	// per-file limit, measured locally.
	LargeFiles *largefiles.Report `json:"largeFiles,omitempty"`
	// SizeBreakdown is set only for repository_too_large: the largest
	// paths of the base tree, measured locally.
	SizeBreakdown *reposize.Breakdown `json:"sizeBreakdown,omitempty"`
}

// writeFailureBase renders a check the service refused. The human format prints
// nothing on stdout: the code, message, and remedy are on stderr and the exit
// code is 2.
func writeFailureBase(w io.Writer, failure *service.Error, format string, options Options) error {
	switch format {
	case "", FormatHuman:
		return nil
	case FormatJSON:
		return encode(w, failureReport{
			OmittedFiles:      options.OmittedFiles,
			BinaryFiles:       options.BinaryFiles,
			Status:            status(service.StatusFailed, options),
			StaticStatus:      options.StaticStatus,
			ExitReason:        options.ExitReason,
			Approved:          options.Approved,
			Review:            reviewValue(options.Review),
			ReviewSkipped:     options.ReviewSkipped,
			Code:              failure.Body.Code,
			Message:           failure.Error(),
			Remedy:            failure.Body.Remedy,
			Retryable:         failure.Body.Retryable,
			RetryAfterSeconds: failure.RetryAfterSeconds(),
			InstallURL:        failure.Body.InstallURL,
			TopUpURL:          failure.Body.TopUpURL,
			SkillUpdated:      options.SkillUpdated,
			LargeFiles:        options.LargeFiles,
			SizeBreakdown:     options.SizeBreakdown,
		}, "json report")
	case FormatSARIF:
		id := failure.Body.Code
		if id == "" {
			id = "slopcop.failed"
		}
		properties := map[string]any{"slopcop.retryable": failure.Body.Retryable}
		if wait := failure.RetryAfterSeconds(); wait > 0 {
			properties["slopcop.retryAfterSeconds"] = wait
		}
		return encode(w, sarifLogWithReview(options, sarifRun{
			Tool:    sarifTool{Driver: sarifDriver{Name: "SlopCop", InformationURI: "https://slopcop.com", Rules: []sarifRule{}}},
			Results: []sarifResult{},
			Invocations: []sarifInvocation{{
				ExecutionSuccessful: false,
				ToolExecutionNotifications: []sarifNotification{{
					Level:      "error",
					Message:    sarifMessage{Text: strings.TrimSpace(failure.Error() + " " + failure.Body.Remedy)},
					Descriptor: &sarifDescriptor{ID: id},
					Properties: properties,
				}},
			}},
			Properties: runProperties(map[string]any{"slopcop.status": service.StatusFailed}, options),
		}), "sarif report")
	default:
		return fmt.Errorf("unknown format %q (expected human, json, or sarif)", format)
	}
}

// runProperties adds what the options mark to a SARIF run's properties.
func runProperties(properties map[string]any, options Options) map[string]any {
	properties["slopcop.approved"] = options.Approved
	if options.ReviewOverride != nil {
		properties["slopcop.reviewOverride"] = options.ReviewOverride
	}
	if options.ExitReason != "" {
		properties["slopcop.exitReason"] = options.ExitReason
	}
	if options.AdvisoryFindings > 0 {
		properties["slopcop.advisoryFindings"] = options.AdvisoryFindings
	}
	if options.ReviewSkipped != "" {
		properties["slopcop.reviewSkipped"] = options.ReviewSkipped
	}
	if len(options.OmittedFiles) > 0 {
		properties["slopcop.omittedFiles"] = options.OmittedFiles
	}
	if len(options.BinaryFiles) > 0 {
		properties["slopcop.binaryFiles"] = options.BinaryFiles
	}
	if options.EmptyChange {
		properties["slopcop.emptyChange"] = true
	}
	if len(options.SkillUpdated) > 0 {
		properties["slopcop.skillUpdated"] = options.SkillUpdated
	}
	if options.SizeBreakdown != nil {
		properties["slopcop.sizeBreakdown"] = options.SizeBreakdown
	}
	if options.LargeFiles != nil {
		properties["slopcop.largeFiles"] = options.LargeFiles
	}
	return properties
}

func sarifLog(run sarifRun) sarifDocument {
	return sarifDocument{Schema: sarifSchema, Version: "2.1.0", Runs: []sarifRun{run}}
}

type sarifDocument struct {
	Schema  string     `json:"$schema"`
	Version string     `json:"version"`
	Runs    []sarifRun `json:"runs"`
}

type sarifRun struct {
	Tool        sarifTool         `json:"tool"`
	Results     []sarifResult     `json:"results"`
	Invocations []sarifInvocation `json:"invocations"`
	Properties  map[string]any    `json:"properties"`
}

type sarifTool struct {
	Driver sarifDriver `json:"driver"`
}

type sarifDriver struct {
	Name           string      `json:"name"`
	InformationURI string      `json:"informationUri"`
	Rules          []sarifRule `json:"rules"`
}

type sarifRule struct {
	ID string `json:"id"`
}

type sarifResult struct {
	RuleID    string          `json:"ruleId"`
	RuleIndex int             `json:"ruleIndex"`
	Level     string          `json:"level"`
	Message   sarifMessage    `json:"message"`
	Locations []sarifLocation `json:"locations"`
	// BaselineState is `new` for a finding the change touched and
	// `unchanged` for one already in the code.
	BaselineState    string          `json:"baselineState"`
	RelatedLocations []sarifLocation `json:"relatedLocations,omitempty"`
	// Properties carries the finding id `slopcop ignore` takes, when the
	// service sent one, and the id of the ignored finding it matches.
	Properties map[string]any `json:"properties,omitempty"`
	// Suppressions is set only for a finding an inline comment accepted.
	Suppressions []sarifSuppression `json:"suppressions,omitempty"`
}

// sarifSuppression is an `inSource` suppression: a comment in the code.
type sarifSuppression struct {
	Kind          string `json:"kind"`
	Justification string `json:"justification,omitempty"`
}

type sarifMessage struct {
	Text string `json:"text"`
}

type sarifLocation struct {
	ID               *int                  `json:"id,omitempty"`
	Message          *sarifMessage         `json:"message,omitempty"`
	PhysicalLocation sarifPhysicalLocation `json:"physicalLocation"`
}

type sarifPhysicalLocation struct {
	ArtifactLocation sarifArtifactLocation `json:"artifactLocation"`
	Region           *sarifRegion          `json:"region,omitempty"`
}

type sarifArtifactLocation struct {
	URI       string `json:"uri"`
	URIBaseID string `json:"uriBaseId"`
}

type sarifRegion struct {
	StartLine   int  `json:"startLine"`
	StartColumn *int `json:"startColumn,omitempty"`
	EndLine     *int `json:"endLine,omitempty"`
	EndColumn   *int `json:"endColumn,omitempty"`
}

type sarifInvocation struct {
	ExecutionSuccessful        bool                `json:"executionSuccessful"`
	ToolExecutionNotifications []sarifNotification `json:"toolExecutionNotifications,omitempty"`
}

type sarifNotification struct {
	Level      string           `json:"level"`
	Message    sarifMessage     `json:"message"`
	Locations  []sarifLocation  `json:"locations,omitempty"`
	Descriptor *sarifDescriptor `json:"descriptor,omitempty"`
	Properties map[string]any   `json:"properties,omitempty"`
}

type sarifDescriptor struct {
	ID string `json:"id"`
}

// writeSARIF prints a SARIF 2.1.0 log with one run. Each result's
// baselineState says whether the change touched it; the existing findings a
// service from before BrokkAi/bifrost-service#760 sent are results only
// with --show-existing.
func writeSARIF(w io.Writer, response service.Response, options Options) error {
	findings := listed(response, options)
	var rules []string
	seen := make(map[string]bool)
	for _, finding := range findings {
		if !seen[finding.PolicyID] {
			seen[finding.PolicyID] = true
			rules = append(rules, finding.PolicyID)
		}
	}
	for _, finding := range response.InlineSuppressed {
		if !seen[finding.PolicyID] {
			seen[finding.PolicyID] = true
			rules = append(rules, finding.PolicyID)
		}
	}
	sort.Strings(rules)
	ruleIndex := make(map[string]int, len(rules))
	driverRules := make([]sarifRule, 0, len(rules))
	for index, id := range rules {
		ruleIndex[id] = index
		driverRules = append(driverRules, sarifRule{ID: id})
	}

	results := make([]sarifResult, 0, len(findings))
	for _, finding := range findings {
		physical := sarifPhysicalLocation{
			ArtifactLocation: sarifArtifactLocation{URI: sarifURI(finding.Path), URIBaseID: "SRCROOT"},
		}
		physical.Region = findingRegion(finding)
		text := finding.Title
		if text == "" {
			text = finding.PolicyID
		}
		if finding.Message != "" {
			text += "\n" + finding.Message
		}
		result := sarifResult{
			RuleID:        finding.PolicyID,
			RuleIndex:     ruleIndex[finding.PolicyID],
			Level:         sarifLevel(finding.Severity),
			Message:       sarifMessage{Text: text},
			Locations:     []sarifLocation{{PhysicalLocation: physical}},
			BaselineState: baselineState(finding),
		}
		if finding.Severity == "info" {
			result.Properties = map[string]any{"slopcop.severity": finding.Severity}
		}
		for i, candidate := range finding.RelatedLocations {
			id := i + 1
			candidatePhysical := sarifPhysicalLocation{
				ArtifactLocation: sarifArtifactLocation{URI: sarifURI(candidate.Path), URIBaseID: "SRCROOT"},
			}
			if candidate.StartLine >= 1 {
				candidatePhysical.Region = &sarifRegion{StartLine: candidate.StartLine}
				if candidate.EndLine >= candidate.StartLine {
					end := candidate.EndLine
					candidatePhysical.Region.EndLine = &end
				}
			}
			location := sarifLocation{ID: &id, PhysicalLocation: candidatePhysical}
			if candidate.Message != "" {
				location.Message = &sarifMessage{Text: candidate.Message}
			}
			result.RelatedLocations = append(result.RelatedLocations, location)
		}
		if result.Properties == nil && (finding.ID != "" || finding.PreviouslyIgnored != "" || finding.SuggestedWord != "" || finding.Dependency != nil) {
			result.Properties = map[string]any{}
		}
		if finding.ID != "" {
			result.Properties["slopcop.findingId"] = finding.ID
		}
		if finding.PreviouslyIgnored != "" {
			result.Properties["slopcop.previouslyIgnored"] = finding.PreviouslyIgnored
		}
		if finding.SuggestedWord != "" {
			result.Properties["slopcop.suggestedWord"] = finding.SuggestedWord
		}
		if finding.Dependency != nil {
			result.Properties["slopcop.dependency"] = finding.Dependency
		}
		results = append(results, result)
	}
	// Findings an inline comment accepted are suppressed results, as the
	// analyzer's own SARIF reports them, so a consumer hides them by default
	// and can still audit each one.
	for _, finding := range response.InlineSuppressed {
		physical := sarifPhysicalLocation{
			ArtifactLocation: sarifArtifactLocation{URI: sarifURI(finding.Path), URIBaseID: "SRCROOT"},
		}
		if start := finding.StartLine; start != nil && *start >= 1 {
			physical.Region = &sarifRegion{StartLine: *start}
			if end := finding.EndLine; end != nil && *end >= *start {
				physical.Region.EndLine = end
			}
		}
		text := finding.Title
		if text == "" {
			text = finding.PolicyID
		}
		state := "unchanged"
		if finding.New {
			state = "new"
		}
		suppression := sarifSuppression{Kind: "inSource"}
		if finding.Directive.Reason != nil {
			suppression.Justification = *finding.Directive.Reason
		}
		properties := map[string]any{"slopcop.inlineBlanket": finding.Directive.Blanket}
		if finding.Directive.Line != nil {
			properties["slopcop.inlineLine"] = *finding.Directive.Line
		}
		results = append(results, sarifResult{
			RuleID:        finding.PolicyID,
			RuleIndex:     ruleIndex[finding.PolicyID],
			Level:         sarifLevel(finding.Severity),
			Message:       sarifMessage{Text: text},
			Locations:     []sarifLocation{{PhysicalLocation: physical}},
			BaselineState: state,
			Properties:    properties,
			Suppressions:  []sarifSuppression{suppression},
		})
	}

	// The overall notice, findings left out, then one per named check, so a
	// SARIF consumer can tell which checks to rerun or exclude.
	var notifications []sarifNotification
	for _, check := range response.Checks {
		notifications = append(notifications, sarifNotification{
			Level:      "note",
			Message:    sarifMessage{Text: check.Message},
			Descriptor: &sarifDescriptor{ID: check.PolicyID},
			Properties: map[string]any{"slopcop.checkStatus": check.Status},
		})
	}
	switch {
	case response.Failure != "":
		notifications = append(notifications, sarifNotification{
			Level:   "error",
			Message: sarifMessage{Text: "Analysis did not complete: " + response.Failure},
		})
	case response.Summary.IncompletePolicies > 0:
		notifications = append(notifications, sarifNotification{
			Level: "warning",
			Message: sarifMessage{Text: fmt.Sprintf(
				"Analysis incomplete: %d check(s) did not complete",
				response.Summary.IncompletePolicies,
			)},
		})
	}
	for _, failure := range response.RunFailures {
		properties := map[string]any{
			"slopcop.runFailure": true,
			"slopcop.reason":     failure.Reason,
			"slopcop.policies":   failure.Policies,
		}
		if failure.Detail != "" {
			properties["slopcop.detail"] = failure.Detail
		}
		notifications = append(notifications, sarifNotification{
			Level:      "warning",
			Message:    sarifMessage{Text: runFailureLine(failure)},
			Properties: properties,
		})
	}
	if notice := omittedNotice(response); notice != "" {
		notifications = append(notifications, sarifNotification{
			Level:      "note",
			Message:    sarifMessage{Text: notice},
			Properties: map[string]any{"slopcop.omittedFindings": response.Summary.OmittedFindings},
		})
	}
	for _, policy := range response.Incomplete {
		properties := map[string]any{"slopcop.reason": policy.Reason}
		if policy.Detail != "" {
			properties["slopcop.detail"] = policy.Detail
		}
		if policy.Scope != "" {
			properties["slopcop.scope"] = policy.Scope
		}
		text := fmt.Sprintf("%s did not complete (%s)", policy.PolicyID, incompleteWhy(policy))
		if diagnostic := policy.Diagnostic; diagnostic != nil && diagnostic.Message != "" {
			properties["slopcop.ruleMessage"] = diagnostic.Message
			if diagnostic.Line != nil {
				properties["slopcop.ruleLine"] = *diagnostic.Line
			}
			if diagnostic.Column != nil {
				properties["slopcop.ruleColumn"] = *diagnostic.Column
			}
			text += rulePlace(*diagnostic) + ": " + diagnostic.Message
		}
		notifications = append(notifications, sarifNotification{
			Level:      "warning",
			Message:    sarifMessage{Text: text},
			Descriptor: &sarifDescriptor{ID: policy.PolicyID},
			Properties: properties,
		})
	}
	// The service names at most 50 incomplete checks; say how many it left
	// out, so a consumer does not take the named ones for all of them. A run
	// that failed has already said why none of them completed.
	if unnamed := incompleteUnlisted(response); unnamed > 0 && response.Failure == "" {
		notifications = append(notifications, sarifNotification{
			Level:      "warning",
			Message:    sarifMessage{Text: fmt.Sprintf("%d more check(s) did not complete and are not named", unnamed)},
			Properties: map[string]any{"slopcop.unlisted": unnamed},
		})
	}
	// Inconclusive checks are notes: they never change the status or the
	// execution's success.
	inconclusive := inconclusiveChecks(response)
	for _, check := range inconclusive {
		checkProperties := map[string]any{
			"slopcop.reason":       check.Reason,
			"slopcop.inconclusive": true,
			"slopcop.elsewhere":    check.Elsewhere,
		}
		if check.Detail != "" {
			checkProperties["slopcop.detail"] = check.Detail
		}
		if len(check.Reasons) > 0 {
			checkProperties["slopcop.reasons"] = check.Reasons
		}
		text := fmt.Sprintf("%s could not prove there is nothing more to find (%s)", check.PolicyID, why(check.Reason, check.Detail))
		if len(check.DeclaredReasons) > 0 {
			checkProperties["slopcop.declaredReasons"] = check.DeclaredReasons
			text += ". The rule says: " + strings.Join(check.DeclaredReasons, "; ")
		}
		var locations []sarifLocation
		for _, file := range check.Files {
			locations = append(locations, sarifLocation{PhysicalLocation: sarifPhysicalLocation{
				ArtifactLocation: sarifArtifactLocation{URI: sarifURI(file), URIBaseID: "SRCROOT"},
			}})
		}
		notifications = append(notifications, sarifNotification{
			Level:      "note",
			Message:    sarifMessage{Text: text},
			Locations:  locations,
			Descriptor: &sarifDescriptor{ID: check.PolicyID},
			Properties: checkProperties,
		})
	}

	// Inline comments that ignore nothing are warnings; they never change
	// the status or the execution's success.
	for _, warning := range response.DirectiveWarnings {
		location := warning.Path
		if warning.Line != nil {
			location = fmt.Sprintf("%s:%d", location, *warning.Line)
		}
		notifications = append(notifications, sarifNotification{
			Level:      "warning",
			Message:    sarifMessage{Text: location + ": slopcop: ignore comment " + directiveWarningText(warning)},
			Properties: map[string]any{"slopcop.directiveWarning": warning.Kind, "slopcop.path": warning.Path},
		})
	}

	properties := runProperties(map[string]any{
		"slopcop.status":                response.Status,
		"slopcop.baseCommit":            response.BaseCommit,
		"slopcop.failOn":                response.Summary.FailOn,
		"slopcop.newFindings":           response.Summary.NewFindings,
		"slopcop.existingFindings":      response.Summary.ExistingFindings,
		"slopcop.remappedIgnores":       remappedCount(response),
		"slopcop.inconclusive":          response.Summary.Inconclusive,
		"slopcop.inconclusiveElsewhere": response.Summary.InconclusiveElsewhere,
		"slopcop.inlineSuppressed":      max(response.Summary.InlineSuppressed, len(response.InlineSuppressed)),
		"slopcop.directiveWarnings":     max(response.Summary.DirectiveWarnings, len(response.DirectiveWarnings)),
	}, options)
	// A service from before lessCertainFindings omits it; say nothing
	// rather than claim none were left out.
	if count := response.Summary.LessCertainFindings; count != nil {
		properties["slopcop.lessCertainFindings"] = *count
	}
	if unnamed := incompleteUnlisted(response); unnamed > 0 {
		properties["slopcop.incompleteUnlisted"] = unnamed
	}
	if len(response.RunFailures) > 0 {
		properties["slopcop.runFailures"] = response.RunFailures
	}
	if reasons := incompleteReasons(response.Incomplete); len(reasons) > 0 {
		properties["slopcop.incompleteReasons"] = reasons
	}
	if unnamed := inconclusiveUnlisted(response, inconclusive); unnamed > 0 {
		properties["slopcop.inconclusiveUnlisted"] = unnamed
	}
	if size := response.RepositorySize; size != nil {
		properties["slopcop.repositorySize"] = size
	}
	if threshold := response.RepositoryFailOn; threshold != nil {
		properties["slopcop.repositoryFailOn"] = threshold
	}
	// What .slopcop/config.toml [check] excluded is never silent: the run
	// carries it, and each rule that matched nothing is a warning.
	if exclusions := response.Exclusions; exclusions != nil {
		properties["slopcop.exclusions"] = exclusions
		properties["slopcop.onlyExcluded"] = onlyExcluded(response)
		for _, warning := range exclusions.Warnings {
			notifications = append(notifications, sarifNotification{
				Level: "warning",
				Message: sarifMessage{Text: fmt.Sprintf(
					"[check] rule %s matches no selected policy, so it excludes nothing", warning.Rule,
				)},
				Properties: map[string]any{"slopcop.exclusionWarning": warning.Kind},
			})
		}
		if onlyExcluded(response) {
			notifications = append(notifications, sarifNotification{
				Level:   "note",
				Message: sarifMessage{Text: "Nothing checked: every changed file is excluded by .slopcop/config.toml"},
			})
		}
		if included := exclusions.Included; included != nil && included.FileCount > 0 {
			notifications = append(notifications, sarifNotification{
				Level: "note",
				Message: sarifMessage{Text: fmt.Sprintf(
					"Checked %d changed file(s) that .bifrostignore or [check] exclude keeps out of checks, because --include brought them back; [[check.exclude_rules]] still apply to them",
					included.FileCount,
				)},
				Properties: map[string]any{"slopcop.includedFiles": included.Files},
			})
		}
	}

	return encode(w, sarifLogWithReview(options, sarifRun{
		Tool: sarifTool{Driver: sarifDriver{
			Name:           "SlopCop",
			InformationURI: "https://slopcop.com",
			Rules:          driverRules,
		}},
		Results: results,
		Invocations: []sarifInvocation{{
			// New findings can answer `findings` while a check did not
			// complete, so the execution is judged on its own.
			ExecutionSuccessful:        response.Failure == "" && response.Summary.IncompletePolicies == 0,
			ToolExecutionNotifications: notifications,
		}},
		Properties: properties,
	}), "sarif report")
}

// findingRegion is a finding's SARIF region: its lines, and its columns
// when the service sent a span that fits them. SARIF's endColumn, like the
// service's, is the column just past the region.
func findingRegion(finding service.Finding) *sarifRegion {
	start := finding.StartLine
	if start == nil || *start < 1 {
		return nil
	}
	region := &sarifRegion{StartLine: *start}
	if end := finding.EndLine; end != nil && *end >= *start {
		region.EndLine = end
	}
	first, last := finding.StartColumn, finding.EndColumn
	if first != nil && last != nil && *first >= 1 && region.EndLine != nil &&
		(*region.EndLine > *start || *last > *first) {
		region.StartColumn, region.EndColumn = first, last
	}
	return region
}

// baselineState is SARIF's word for whether the change touched a finding.
func baselineState(finding service.Finding) string {
	if finding.New {
		return "new"
	}
	return "unchanged"
}

// sarifLevel maps Bifrost's severities. SARIF has no unrated level; `none` is
// its level for a result without a severity.
func sarifLevel(severity string) string {
	switch severity {
	case "info":
		return "note"
	case "error", "warning", "note":
		return severity
	default:
		return "none"
	}
}

// sarifURI writes a repository-relative path as a URI reference: everything
// but unreserved characters and `/` is percent-encoded.
func sarifURI(path string) string {
	var uri strings.Builder
	for i := 0; i < len(path); i++ {
		b := path[i]
		switch {
		case b >= 'a' && b <= 'z', b >= 'A' && b <= 'Z', b >= '0' && b <= '9',
			b == '-', b == '.', b == '_', b == '~', b == '/':
			uri.WriteByte(b)
		default:
			fmt.Fprintf(&uri, "%%%02X", b)
		}
	}
	return uri.String()
}

func encode(w io.Writer, value any, what string) error {
	encoder := json.NewEncoder(w)
	encoder.SetEscapeHTML(false)
	encoder.SetIndent("", "  ")
	if err := encoder.Encode(value); err != nil {
		return fmt.Errorf("encode %s: %w", what, err)
	}
	return nil
}

// Write renders the static response and optional review.
func Write(w io.Writer, response service.Response, format string, options Options) error {
	if format == "" || format == FormatHuman {
		if _, err := io.WriteString(w, human(response, options)); err != nil {
			return err
		}
		// Only the fallback a person did not choose gets a line: one who
		// asked for static mode knows, and a CI job keeps its output.
		if options.Review == nil && options.ReviewSkipped == ReviewSkippedNoReviewers {
			_, err := io.WriteString(w, "\nReview: skipped (no reviewers are configured; run `slopcop init` to add them)\n")
			return err
		}
		return writeReview(w, options)
	}
	return writeBase(w, response, format, options)
}

// WritePending renders a still-running static check and optional review.
func WritePending(w io.Writer, pending service.Pending, format string, options Options) error {
	if format == "" || format == FormatHuman {
		return writeHumanOmittedAndReview(w, options)
	}
	return writePendingBase(w, pending, format, options)
}

// WriteSkipped renders a skipped static check and optional review.
func WriteSkipped(w io.Writer, skipped Skipped, format string, options Options) error {
	if format == "" || format == FormatHuman {
		// The other skips say why on stderr alone, as an automatic path
		// asked. This one a person has to act on, so the report says it too.
		if skipped.Code == NoChecksLeftCode {
			if _, err := fmt.Fprintf(w, "Static check: skipped\n%s\n", printable(skippedText(skipped))); err != nil {
				return err
			}
		}
		return writeHumanOmittedAndReview(w, options)
	}
	return writeSkippedBase(w, skipped, format, options)
}

// WriteFailure renders a static failure and optional review.
func WriteFailure(w io.Writer, failure *service.Error, format string, options Options) error {
	if format == "" || format == FormatHuman {
		return writeHumanOmittedAndReview(w, options)
	}
	return writeFailureBase(w, failure, format, options)
}

// WriteAI renders a local-only review.
func WriteAI(w io.Writer, format string, options Options) error {
	switch format {
	case "", FormatHuman:
		return writeHumanOmittedAndReview(w, options)
	case FormatJSON:
		return encode(w, aiReport{OmittedFiles: options.OmittedFiles, BinaryFiles: options.BinaryFiles, Status: status("clean", options), Approved: options.Approved, ReviewOverride: options.ReviewOverride, ExitReason: options.ExitReason, EmptyChange: options.EmptyChange, Review: reviewValue(options.Review), SkillUpdated: options.SkillUpdated, LargeFiles: options.LargeFiles}, "json report")
	case FormatSARIF:
		return encode(w, sarifLogWithReview(options, sarifRun{Tool: sarifTool{Driver: sarifDriver{Name: "SlopCop", Rules: []sarifRule{}}}, Results: []sarifResult{}, Invocations: []sarifInvocation{{ExecutionSuccessful: true}}, Properties: runProperties(map[string]any{"slopcop.status": status("clean", options)}, options)}), "sarif report")
	default:
		return fmt.Errorf("unknown format %q", format)
	}
}

// aiReport is the JSON document for a check without a static half.
type aiReport struct {
	OmittedFiles []OmittedFile `json:"omittedFiles,omitempty"`
	BinaryFiles  []BinaryFile  `json:"binaryFiles,omitempty"`
	// Status is the AI-only report's Status field.
	Status   string `json:"status"`
	Approved bool   `json:"approved"`
	// ReviewOverride is what became of the review's override, in `slopcop
	// review show`.
	ReviewOverride *review.OverrideState `json:"reviewOverride,omitempty"`
	// ExitReason says which findings made the check exit 1. It is set only
	// when the check exited 1.
	ExitReason string `json:"exitReason,omitempty"`
	// EmptyChange is the AI-only report's EmptyChange field.
	EmptyChange bool `json:"emptyChange,omitempty"`
	// Review is the AI-only report's Review field.
	Review *reviewJSON `json:"review,omitempty"`
	// SkillUpdated is the AI-only report's SkillUpdated field.
	SkillUpdated []SkillUpdate `json:"skillUpdated,omitempty"`
	// LargeFiles is the checked tree's source files near or over the 1 MiB
	// per-file limit, measured locally.
	LargeFiles *largefiles.Report `json:"largeFiles,omitempty"`
}

// summaryJSON is the service's summary plus the count of findings the local
// reviewers reported, which the service never sees.
type summaryJSON struct {
	service.Summary
	// ReviewFindings counts review.findings: every point the reviewers
	// raised, once however many reviewers raised it. Absent when no review
	// ran.
	ReviewFindings *int `json:"reviewFindings,omitempty"`
}

// summaryValue adds the review's finding count to the service's summary.
func summaryValue(summary service.Summary, v *review.Verdict) summaryJSON {
	result := summaryJSON{Summary: summary}
	if v != nil {
		count := len(v.Findings())
		result.ReviewFindings = &count
	}
	return result
}

// reviewJSON gives the local verdict its public JSON field names.
type reviewJSON struct {
	// Status is the local review's Status field.
	Status review.Status `json:"status"`
	// BaseTree is the local review's BaseTree field.
	BaseTree string `json:"baseTree"`
	// Tree is the local review's Tree field.
	Tree string `json:"tree"`
	// DiffTree records the filtered review scope when different from Tree.
	DiffTree string `json:"diffTree,omitempty"`
	// IntentSource is the local review's IntentSource field.
	IntentSource string `json:"intentSource"`
	// LogDir is the local review's LogDir field.
	LogDir string `json:"logDir"`
	// Reviewers is the local review's Reviewers field, each with how long
	// it ran.
	Reviewers []reviewerJSON `json:"reviewers"`
	// Findings is what the reviewers reported, parsed from their replies,
	// without the findings Overridden lists.
	Findings []review.Finding `json:"findings"`
	// Overridden lists the reported findings that matched a review finding
	// overridden with `slopcop override <rv-id>`, each with the id of the
	// override it matched, and those that repeat, at lines unchanged since, a
	// finding of an earlier round accepted with `slopcop override --reason`,
	// each with that finding's id and round.
	Overridden []review.OverriddenFinding `json:"overridden,omitempty"`
	// ShownOverrides are the ids of the findings overridden with
	// `slopcop override <rv-id>` that the reviewers were shown and told not to
	// raise again. A reviewer that heeds one reports nothing for Overridden to
	// list, so this says which overrides were in effect when it is empty.
	ShownOverrides []string `json:"shownOverrides,omitempty"`
	// Convergence is the review's round on its branch and how many of its
	// findings are new, still open, or raised again after a fix.
	Convergence *review.Convergence `json:"convergence,omitempty"`
	// Incomplete is set when fewer reviewers finished than review.minCompleted.
	Incomplete bool `json:"incomplete,omitempty"`
	// Error is the local review's Error field.
	Error string `json:"error"`
	// Reused is the local review's Reused field.
	Reused bool `json:"reused"`
	// PatchReuse is set after the base moved under a branch whose last review
	// was clean: the reviewers read only what changed since that review's
	// snapshot (reviewed), and the change's other files are as it read them
	// (reused).
	PatchReuse *review.PatchReuse `json:"patchReuse,omitempty"`
	// Cost adds up the reviewers' cost fields: what this review's model
	// calls cost. It is left out when no reviewer was prompted, as in a
	// reused review.
	Cost *review.CostSummary `json:"cost,omitempty"`
	// DurationMs is how long the review ran, in milliseconds. It is left out
	// when no reviewer ran, as in a reused review.
	DurationMs int64 `json:"durationMs,omitempty"`
}

// reviewerJSON is a reviewer as the report prints it.
type reviewerJSON struct {
	review.Reviewer
	// DurationMs is how long the reviewer ran, in milliseconds: its own
	// adapter's launch and its review, retry included, but not the wait while
	// the other reviewers' adapters started; the review's DurationMs counts
	// that. It is left out when the reviewer did not run in this check.
	DurationMs int64 `json:"durationMs,omitempty"`
}

// status applies the combined status only when one was supplied.
func status(static string, options Options) string {
	if options.Status != "" {
		return options.Status
	}
	return static
}

// reviewValue converts a verdict to its report representation.
func reviewValue(v *review.Verdict) *reviewJSON {
	if v == nil {
		return nil
	}
	result := &reviewJSON{Status: v.Status, BaseTree: v.Capture.BaseTree, Tree: v.Capture.Tree, DiffTree: v.Capture.DiffTree, IntentSource: v.IntentSource, LogDir: v.LogDir, Reviewers: []reviewerJSON{}, Findings: v.Findings(), Overridden: v.Overridden, ShownOverrides: v.PromptOverrides, Convergence: v.Convergence, Incomplete: v.Incomplete, Error: v.Error, Reused: v.Reused, PatchReuse: v.PatchReuse, Cost: v.Cost()}
	// A reused review ran nothing in this check: the times it keeps are the
	// run it reuses.
	if !v.Reused {
		result.DurationMs = v.DurationMs
	}
	for _, r := range v.Reviewers {
		entry := reviewerJSON{Reviewer: r}
		if !v.Reused {
			entry.DurationMs = v.DurationsMs[r.Name]
		}
		result.Reviewers = append(result.Reviewers, entry)
	}
	return result
}

// sarifLogWithReview adds a second typed run for the local review.
func sarifLogWithReview(options Options, static sarifRun) sarifDocument {
	log := sarifLog(static)
	if options.Review == nil {
		return log
	}
	v := options.Review
	properties := map[string]any{"slopcop.status": v.Status}
	if v.Incomplete {
		properties["slopcop.incomplete"] = true
	}
	if v.Capture.DiffTree != "" {
		properties["slopcop.tree"] = v.Capture.Tree
		properties["slopcop.diffTree"] = v.Capture.DiffTree
	}
	if len(options.OmittedFiles) > 0 {
		properties["slopcop.omittedFiles"] = options.OmittedFiles
	}
	if len(options.BinaryFiles) > 0 {
		properties["slopcop.binaryFiles"] = options.BinaryFiles
	}
	run := sarifRun{Tool: sarifTool{Driver: sarifDriver{Name: "slopcop-review", Rules: []sarifRule{}}}, Results: []sarifResult{}, Invocations: []sarifInvocation{{ExecutionSuccessful: v.Status != review.StatusFailed && !v.Incomplete}}, Properties: properties}
	for _, finding := range v.Findings() {
		run.Results = append(run.Results, reviewSARIFResult(finding))
	}
	for _, overridden := range v.Overridden {
		result := reviewSARIFResult(overridden.Finding)
		result.Properties["slopcop.overrideId"] = overridden.OverrideID
		justification := "overridden with slopcop override " + overridden.OverrideID
		if overridden.Round > 0 {
			result.Properties["slopcop.overrideRound"] = overridden.Round
			justification = fmt.Sprintf("repeats %s of review round %d, accepted with slopcop override --reason at lines unchanged since", overridden.OverrideID, overridden.Round)
		}
		result.Suppressions = []sarifSuppression{{Kind: "external", Justification: justification}}
		run.Results = append(run.Results, result)
	}
	for _, r := range v.Reviewers {
		if r.Status == review.StatusFailed {
			run.Invocations[0].ToolExecutionNotifications = append(run.Invocations[0].ToolExecutionNotifications, sarifNotification{Level: "error", Message: sarifMessage{Text: r.Error}})
		}
	}
	if v.Error != "" {
		run.Invocations[0].ToolExecutionNotifications = append(run.Invocations[0].ToolExecutionNotifications, sarifNotification{Level: "error", Message: sarifMessage{Text: v.Error}})
	}
	log.Runs = append(log.Runs, run)
	return log
}

// reviewSARIFResult is one reviewer finding as a SARIF result: the rule is
// the reviewer, and the location is set when the reviewer gave one.
func reviewSARIFResult(finding review.Finding) sarifResult {
	text := finding.Title
	if finding.Message != "" {
		text = strings.TrimSpace(text + "\n\n" + finding.Message)
	}
	for _, also := range finding.AlsoReported {
		text += "\n\nAlso reported by " + also.Reviewer + ": " + strings.TrimSpace(also.Title+"\n"+also.Message)
	}
	// The rubric asks reviewers to flag only what the change introduced.
	result := sarifResult{RuleID: finding.Reviewer, Level: reviewSARIFLevel(finding.Priority), Message: sarifMessage{Text: text}, Locations: []sarifLocation{}, BaselineState: "new"}
	result.Properties = map[string]any{"slopcop.findingId": finding.ID}
	if finding.Priority != "" {
		result.Properties["slopcop.priority"] = finding.Priority
	}
	if finding.Malformed {
		result.Properties["slopcop.malformed"] = true
	}
	// A finding merged from several reviewers is one result under the first
	// reviewer's rule; the property names them all.
	if len(finding.Reviewers) > 0 {
		result.Properties["slopcop.reviewers"] = finding.Reviewers
	}
	if finding.Path != "" {
		location := sarifLocation{PhysicalLocation: sarifPhysicalLocation{
			ArtifactLocation: sarifArtifactLocation{URI: sarifURI(finding.Path), URIBaseID: "SRCROOT"},
		}}
		if start := finding.StartLine; start != nil && *start >= 1 {
			location.PhysicalLocation.Region = &sarifRegion{StartLine: *start, EndLine: finding.EndLine}
		}
		result.Locations = append(result.Locations, location)
	}
	return result
}

// reviewSARIFLevel maps a reviewer's priority tag to a SARIF level.
func reviewSARIFLevel(priority string) string {
	switch priority {
	case "P0", "P1":
		return "error"
	case "P3":
		return "note"
	default:
		return "warning"
	}
}

// writeReview renders the review section when a verdict exists.
func writeReview(w io.Writer, options Options) error {
	if options.Review == nil {
		return nil
	}
	writeReviewWithOverride(w, *options.Review, options.ReviewOverride)
	return nil
}

// writeReviewOverride says what became of the override of the shown review.
func writeReviewOverride(w io.Writer, o *review.OverrideState) {
	if o == nil {
		return
	}
	switch o.Status {
	case review.OverrideAccepted:
		fmt.Fprintf(w, "  Accepted by `slopcop override` for this working tree (%s). The findings stay listed, and a push of exactly this tree is allowed\n", printable(o.Tree))
	case review.OverrideTreeChanged:
		fmt.Fprintf(w, "  Override not in effect: it accepted tree %s and the working tree is now %s. Run `slopcop check`\n", printable(o.Tree), printable(o.CurrentTree))
	case review.OverrideWithdrawn:
		fmt.Fprintf(w, "  Override not in effect: the approval of tree %s was withdrawn. Run `slopcop check`\n", printable(o.Tree))
	default:
		fmt.Fprintf(w, "  Override not confirmed: it could not be compared with the working tree (it accepted tree %s)\n", printable(o.Tree))
	}
	fmt.Fprintf(w, "  Override reason: %s\n", printable(o.Reason))
}

// ReviewFindingLine is one review finding on a line for a person: its id,
// priority, location, title and reviewer, or every reviewer of a merged one.
func ReviewFindingLine(f review.Finding) string {
	parts := []string{printable(f.ID)}
	if f.Priority != "" {
		parts = append(parts, "["+printable(f.Priority)+"]")
	}
	if f.Path != "" {
		location := printable(f.Path)
		if f.StartLine != nil {
			location = fmt.Sprintf("%s:%d", location, *f.StartLine)
			if f.EndLine != nil && *f.EndLine != *f.StartLine {
				location = fmt.Sprintf("%s-%d", location, *f.EndLine)
			}
		}
		parts = append(parts, location)
	}
	reviewers := []string{printable(f.Reviewer)}
	if len(f.Reviewers) > 0 {
		reviewers = nil
		for _, r := range f.Reviewers {
			reviewers = append(reviewers, printable(r))
		}
	}
	parts = append(parts, printable(f.Title), "("+strings.Join(reviewers, ", ")+")")
	return strings.Join(parts, " ")
}

// alsoReportedLine is another reviewer's own finding within a merged one,
// so a reader sees each reviewer's words for it.
func alsoReportedLine(f review.ReviewerFinding) string {
	parts := []string{"also", printable(f.Reviewer) + ":"}
	if f.Priority != "" {
		parts = append(parts, "["+printable(f.Priority)+"]")
	}
	return strings.Join(append(parts, printable(f.Title), "("+printable(f.ID)+")"), " ")
}

// usd writes a dollar amount, with the cents of a small one.
func usd(amount float64) string {
	if amount > 0 && amount < 0.995 {
		return "$" + strconv.FormatFloat(amount, 'f', 4, 64)
	}
	return "$" + strconv.FormatFloat(amount, 'f', 2, 64)
}

// thousands writes a count with a comma between each three digits.
func thousands(n int64) string {
	digits := strconv.FormatInt(n, 10)
	for i := len(digits) - 3; i > 0; i -= 3 {
		digits = digits[:i] + "," + digits[i:]
	}
	return digits
}

// usageLine says what a reviewer's model calls used and what that comes to.
func usageLine(r review.Reviewer) string {
	u := r.Usage
	if u == nil {
		return ""
	}
	var parts []string
	if u.Unreported < u.Prompts {
		tokens := thousands(u.InputTokens) + " input"
		if cached := u.CachedReadTokens + u.CachedWriteTokens; cached > 0 {
			tokens += ", " + thousands(cached) + " cached"
		}
		parts = append(parts, tokens+", "+thousands(u.OutputTokens)+" output tokens")
	}
	if u.Unreported > 0 {
		parts = append(parts, fmt.Sprintf("%d of %d prompts reported no tokens", u.Unreported, u.Prompts))
	}
	if u.Partial {
		parts = append(parts, "the adapter reported only part of what it used")
	}
	if c := r.Cost; c != nil {
		switch c.Source {
		case review.CostReported:
			parts = append(parts, usd(c.USD)+" as the adapter reported it")
		case review.CostConfigured:
			parts = append(parts, usd(c.USD)+" at your price for "+c.Price)
		default:
			parts = append(parts, "about "+usd(c.USD)+" at list prices")
		}
	}
	return strings.Join(parts, "; ")
}

// costLine adds up what the review's model calls cost.
func costLine(v review.Verdict) string {
	sum := v.Cost()
	if sum == nil || sum.Priced == 0 {
		return ""
	}
	line := "about " + usd(sum.USD) + " at API prices"
	if len(sum.Unpriced) > 0 {
		line += ", with no figure for " + strings.Join(sum.Unpriced, ", ")
	}
	if slices.ContainsFunc(v.Reviewers, func(r review.Reviewer) bool { return r.Cost != nil && r.Billing == review.BillingSubscription }) {
		line += "; a subscription bills its share differently"
	}
	return line
}

// billingHint asks for how a reviewer's login pays when slopcop cannot tell a
// plan from an API key, so a list-price figure is read for what it is.
func billingHint(v review.Verdict) string {
	sum := v.Cost()
	if sum == nil || len(sum.BillingUnknown) == 0 {
		return ""
	}
	return "Billing unknown for " + strings.Join(sum.BillingUnknown, ", ") +
		": set how each login pays, slopcop config set review.billing.<adapter> subscription or metered"
}

// secondPassLine says what a reviewer's second look at the change added, or
// "" for a reviewer that was not asked for one.
func secondPassLine(p *review.SecondPass) string {
	switch {
	case p == nil:
		return ""
	case p.Error != "":
		return "Second pass did not finish, so the first reply stands: " + p.Error
	case p.Added() == 1:
		return "Second pass: added 1 finding"
	case p.Added() > 1:
		return fmt.Sprintf("Second pass: added %d findings", p.Added())
	}
	return "Second pass: nothing to add"
}

// maxNotOpened is how many of the files a reviewer did not open the human
// report names; JSON lists them all.
const maxNotOpened = 5

// coverageLines says how much of the change a reviewer opened and which files
// it did not, or nothing when that is not known.
func coverageLines(c *review.Coverage) []string {
	if c == nil || c.Files == 0 {
		return nil
	}
	if len(c.NotOpened) == 0 {
		if c.Files == 1 {
			return []string{"Coverage: opened the 1 changed file"}
		}
		return []string{fmt.Sprintf("Coverage: opened all %d changed files", c.Files)}
	}
	shown := c.NotOpened[:min(len(c.NotOpened), maxNotOpened)]
	names := strings.Join(shown, ", ")
	if rest := len(c.NotOpened) - len(shown); rest > 0 {
		names += fmt.Sprintf(" and %d more", rest)
	}
	return []string{
		fmt.Sprintf("Coverage: opened %d of %d changed files, with %d of the %d changed lines", c.Opened, c.Files, c.OpenedLines, c.ChangedLines),
		"Not opened: " + names,
	}
}

// failedReviewers counts reviewers without a verdict.
func failedReviewers(v review.Verdict) int {
	n := 0
	for _, r := range v.Reviewers {
		if r.Status == review.StatusFailed {
			n++
		}
	}
	return n
}

// writeReviewHuman renders one review verdict for a person.
func writeReviewHuman(w io.Writer, v review.Verdict) {
	writeReviewWithOverride(w, v, nil)
}

// writeConvergence prints the review's round and what its findings repeat,
// so a fix-and-check loop can be told converging from churning.
func writeConvergence(w io.Writer, c *review.Convergence) {
	if c == nil {
		return
	}
	fmt.Fprintf(w, "  Round %d: %d new, %d still open, %d raised again after a fix, %d overridden\n", c.Round, c.New, c.StillOpen, c.Reraised, c.Overridden)
	if c.Reraised > 0 {
		fmt.Fprintln(w, "  A finding raised again after a fix: if the fix holds, override it with the reason instead of changing the code again")
	}
}

// writeReviewWithOverride is writeReviewHuman with what became of the review's
// override, right under its status, so the status does not read as a failed
// override.
func writeReviewWithOverride(w io.Writer, v review.Verdict, override *review.OverrideState) {
	fmt.Fprintf(w, "\nReview: %s\n", v.Status)
	writeReviewOverride(w, override)
	findings := v.Findings()
	malformed := map[string]bool{}
	for _, f := range findings {
		if f.Malformed {
			malformed[f.Reviewer] = true
		}
	}
	switch count := len(findings); count {
	case 0:
	case 1:
		fmt.Fprintln(w, "  1 finding reported")
	default:
		fmt.Fprintf(w, "  %d findings reported\n", count)
	}
	for _, f := range findings {
		line := ReviewFindingLine(f)
		if r, ok := v.Convergence.RepeatOf(f); ok && r.Fixed {
			line += fmt.Sprintf(" (raised again: %s of round %d, at lines changed since)", printable(r.Of), r.Round)
		} else if ok {
			line += fmt.Sprintf(" (still open since round %d)", r.Round)
		}
		fmt.Fprintf(w, "    %s\n", line)
		for _, also := range f.AlsoReported {
			fmt.Fprintf(w, "      %s\n", alsoReportedLine(also))
		}
	}
	// A shared override may be another member's, so then it is not "you".
	whose := "you"
	if slices.ContainsFunc(v.Overridden, func(f review.OverriddenFinding) bool { return f.Reason != "" }) {
		whose = "you or your workspace"
	}
	switch count := len(v.Overridden); count {
	case 0:
	case 1:
		fmt.Fprintf(w, "  1 finding left out: it matches a finding %s overrode (it does not fail the check)\n", whose)
	default:
		fmt.Fprintf(w, "  %d findings left out: they match findings %s overrode (they do not fail the check)\n", count, whose)
	}
	for _, f := range v.Overridden {
		if f.Round > 0 {
			how := ""
			if f.Match == review.MatchWords {
				how = " by similar words; read it, and if it is a different problem fix it"
			}
			fmt.Fprintf(w, "    %s (repeats %s of round %d, which you accepted with `slopcop override --reason`, at lines unchanged since%s)\n", ReviewFindingLine(f.Finding), printable(f.OverrideID), f.Round, how)
			continue
		}
		how := ""
		if f.Match == review.MatchWords {
			how = " by similar words; read it, and if it is a different problem run `slopcop override --undo " + printable(f.ID) + "` and fix it"
		}
		fmt.Fprintf(w, "    %s (matches overridden %s%s)%s\n", ReviewFindingLine(f.Finding), printable(f.OverrideID), how, sharedOverrideNote(f))
	}
	switch count := len(v.PromptOverrides); count {
	case 0:
	case 1:
		fmt.Fprintln(w, "  The reviewers were shown 1 finding you overrode and told not to raise it again")
	default:
		fmt.Fprintf(w, "  The reviewers were shown %d findings you overrode and told not to raise them again\n", count)
	}
	writeConvergence(w, v.Convergence)
	if len(findings) > 0 && (override == nil || override.Status != review.OverrideAccepted) {
		fmt.Fprintln(w, "  Fix the real findings this change causes or makes worse. A real one outside its scope is a follow-up: raise it with the user, "+
			"and if they defer it, run `slopcop override <id> --reason \"real, out of scope; deferred to <issue>: ...\"`. "+
			"For one that is wrong, run `slopcop override <id> --reason \"why it does not hold\"`, then check again")
	}
	for _, r := range v.Reviewers {
		fmt.Fprintf(w, "  %s %s %s: %s\n", printable(r.Name), printable(r.Model), printable(r.Effort), r.Status)
		if r.StandsInFor != "" {
			fmt.Fprintf(w, "    Stands in for %s, which failed\n", printable(r.StandsInFor))
		}
		if r.Warning != "" {
			fmt.Fprintf(w, "    Warning: %s\n", printable(r.Warning))
		}
		if line := secondPassLine(r.SecondPass); line != "" {
			fmt.Fprintf(w, "    %s\n", printable(line))
		}
		for _, line := range coverageLines(r.Coverage) {
			fmt.Fprintf(w, "    %s\n", printable(line))
		}
		if line := usageLine(r); line != "" {
			fmt.Fprintf(w, "    Usage: %s\n", printable(line))
		}
		if r.Text != "" {
			for _, line := range strings.Split(r.Text, "\n") {
				fmt.Fprintf(w, "    %s\n", printable(line))
			}
		}
		if malformed[r.Name] {
			fmt.Fprintln(w, "    Not parsed: the reply has no `- [Pn]` finding, so it has no priority or location")
		}
		if r.Error != "" {
			fmt.Fprintf(w, "    Error: %s\n", printable(r.Error))
		}
		if r.Log != "" {
			fmt.Fprintf(w, "    Log: %s\n", printable(r.Log))
		}
		if r.FirstError != "" && r.Status != review.StatusFailed {
			fmt.Fprintf(w, "    Retried after: %s\n", printable(r.FirstError))
		}
		if r.FirstLog != "" {
			fmt.Fprintf(w, "    First attempt log: %s\n", printable(r.FirstLog))
		}
	}
	if line := costLine(v); line != "" {
		fmt.Fprintf(w, "  Cost: %s\n", printable(line))
	}
	if line := billingHint(v); line != "" {
		fmt.Fprintf(w, "  %s\n", printable(line))
	}
	if failed := failedReviewers(v); failed > 0 && v.Status != review.StatusFailed {
		fmt.Fprintf(w, "  %d of %d reviewers failed; the review stands on the reviewers that finished\n", failed, len(v.Reviewers))
	}
	if v.Error != "" {
		fmt.Fprintf(w, "  Error: %s\n", printable(v.Error))
	}
	if v.IntentSource != "" {
		fmt.Fprintf(w, "  Intent: %s\n", printable(v.IntentSource))
	}
	if v.LogDir != "" {
		fmt.Fprintf(w, "  Logs: %s\n", printable(v.LogDir))
	}
	switch {
	case v.PatchReuse != nil && v.Reused:
		fmt.Fprintf(w, "  Reused previous review, which read what changed since the clean review of %s\n", printable(v.PatchReuse.From))
	case v.PatchReuse != nil:
		fmt.Fprintf(w, "  Reviewed what changed since the clean review of %s (%d files); the other %d files of the change are as it read them\n", printable(v.PatchReuse.From), len(v.PatchReuse.Reviewed), len(v.PatchReuse.Reused))
	case v.Reused:
		fmt.Fprintln(w, "  Reused previous review")
	}
}
