// Package service speaks the SlopCop check API defined by the bifrost-service
// control plane in server/src/check.rs.
package service

import (
	"encoding/json"
	"strings"
	"time"
)

// Check statuses and their exit codes, mirrored from CheckStatus. Pending and
// failed are the CLI's own: the service answered check_running until
// --timeout ran out, or refused the check with an error.
const (
	StatusClean      = "clean"
	StatusFindings   = "findings"
	StatusIncomplete = "incomplete"
	StatusPending    = "pending"
	StatusFailed     = "failed"
)

// Exit codes. Pending has its own code so a caller can tell "run the same
// check again" from a check that finished incomplete. NeedsPerson is a
// refusal only a person can clear, so a script stops instead of retrying.
// Interrupted is the shell's code for a process stopped by Ctrl-C: no result
// was waited for.
const (
	ExitClean       = 0
	ExitFindings    = 1
	ExitIncomplete  = 2
	ExitPending     = 3
	ExitNeedsPerson = 4
	ExitInterrupted = 130
)

// Request is the POST /v1/check body. The service decodes with
// `deny_unknown_fields`, so the fields and their JSON names must match
// CheckRequest in server/src/check.rs exactly.
type Request struct {
	// RepoURL is the canonical https repository URL. SSH remotes must be
	// canonicalized by the caller.
	RepoURL string `json:"repoUrl"`
	// BaseCommit is the full 40-character hex commit the change applies to; the
	// service does not support SHA-256 repositories.
	BaseCommit string `json:"baseCommit"`
	// Change is the standard base64 encoding of one git patch.
	Change string `json:"change"`
	// Selection is optional; an empty selection runs the hosted catalog.
	Selection *Selection `json:"selection,omitempty"`
	// FailOn is never, finding, note, warning, or error.
	FailOn string `json:"failOn,omitempty"`
	// Certainty is all, or empty for the service's default, definite: it
	// then answers only definite findings and never sends the rest.
	Certainty string `json:"certainty,omitempty"`
	// Attribution is optional and advisory: the service validates each field
	// on its own and drops what fails, so it never refuses a check.
	Attribution *Attribution `json:"attribution,omitempty"`
	// AddRepository adds the repository to the workspace that then checks
	// and bills it. The CLI sends it when that workspace has never added the
	// repository, never for one it has disabled.
	AddRepository bool `json:"addRepository,omitempty"`
	// AuditPaths lists repository-relative files to check as they stand in
	// the checked tree, every line counting as written. It shares the
	// change's budget: 2,000 files and 4 MiB with the patch. `slopcop audit`
	// sends it; a plain check leaves it out.
	AuditPaths []string `json:"auditPaths,omitempty"`
	// Include lists gitignore lines, the syntax of [check] exclude, matched
	// from the repository root and kept in order, so a later `!` line wins.
	// A changed file they match is checked by this one check even though
	// .bifrostignore or [check] exclude keeps it out; [[check.exclude_rules]]
	// still apply to it. At most MaxIncludePatterns entries of at most
	// MaxIncludePatternBytes each. A service from before it refuses a
	// request that carries it, so it is left out when empty.
	Include []string `json:"include,omitempty"`
	// LocalReview says what this command is about to do with the local
	// review, so the workspace can show whether a member's setup works. It
	// is advisory, like Attribution. A service from before it refuses a
	// request that carries it, and the check is then sent again without it.
	LocalReview *LocalReview `json:"localReview,omitempty"`
	// Workflow names the pull request a CI workflow is checking, so the
	// service can say when the SlopCop GitHub App also started a check of
	// its head. It is advisory, like Attribution. A service from before it
	// refuses a request that carries it, and the check is then sent again
	// without it.
	Workflow *Workflow `json:"workflow,omitempty"`
	// ChangeKey says which change the check belongs to: review.ChangeKey of
	// the check's workspace and the branch that was checked out, a hash that
	// never carries the branch's name. Empty on a detached HEAD. The service
	// keeps it with every check, whether or not the workspace tracks
	// reviews. Advisory, like Attribution: a malformed one is dropped. A
	// service from before it refuses a request that carries it, and the
	// check is then sent again without it, PullRequestNumber and
	// DefaultBranch.
	ChangeKey string `json:"changeKey,omitempty"`
	// PullRequestNumber is the pull request the check runs for, known only
	// in a GitHub Actions run of a pull request of the checked repository.
	PullRequestNumber int `json:"pullRequestNumber,omitempty"`
	// DefaultBranch says whether the checked-out branch is origin's default
	// branch, so the check is of a direct push. Nil when either is unknown.
	DefaultBranch *bool `json:"defaultBranch,omitempty"`
}

// HasChangeLink says the request names any part of the change it belongs to.
func (r Request) HasChangeLink() bool {
	return r.ChangeKey != "" || r.PullRequestNumber != 0 || r.DefaultBranch != nil
}

// DropChangeLink takes the change link out of the request, for a service
// from before it.
func (r *Request) DropChangeLink() {
	r.ChangeKey, r.PullRequestNumber, r.DefaultBranch = "", 0, nil
}

// WorkflowGitHubActions is the only Workflow.Provider the service knows.
const WorkflowGitHubActions = "github_actions"

// Workflow is the pull request a CI workflow's check is for. All of it is
// asserted by the client; the service matches it only against checks of the
// same workspace and repository.
type Workflow struct {
	Provider    string `json:"provider"`
	PullRequest int    `json:"pullRequest"`
	// HeadCommit is the pull request's head commit, 40 hex digits: not the
	// merge commit a pull_request workflow checks out.
	HeadCommit string `json:"headCommit"`
	// RunID is the workflow run, when known.
	RunID int64 `json:"runId,omitempty"`
}

// PullRequestOverlap is the service's note that the SlopCop GitHub App also
// started a static check of the pull request head a workflow's check named.
// It is advisory: it changes no status, exit code or comment.
type PullRequestOverlap struct {
	PullRequest int    `json:"pullRequest"`
	HeadCommit  string `json:"headCommit"`
	AppCheckID  string `json:"appCheckId"`
	// AppCheckURL is the App check's page, when the service knows its own
	// address.
	AppCheckURL string `json:"appCheckUrl,omitempty"`
	// Message is the service's wording, to print as it is.
	Message string `json:"message"`
}

// The modes and skip reasons a LocalReview names.
const (
	LocalReviewBoth   = "both"
	LocalReviewStatic = "static"
	// SkippedNoReviewers: no reviewer is set up on this machine.
	SkippedNoReviewers = "noReviewers"
	// SkippedCI: a CI job, which runs no review by default.
	SkippedCI = "ci"
	// SkippedHook: an agent's Stop hook, which only ever runs the rules.
	SkippedHook = "hook"
	// SkippedChosen: the person chose --mode static or set it in the config.
	SkippedChosen = "chosen"
)

// LocalReview is all the service learns about a check's local review unless
// the workspace tracks reviews: whether one runs, why not, and how many
// reviewers are set up. Counts and fixed codes only: never a model, a
// provider, a finding or a count of findings.
type LocalReview struct {
	// Mode is LocalReviewBoth or LocalReviewStatic. A check in ai mode sends
	// no request, so it has none.
	Mode string `json:"mode"`
	// Skipped says why a static check runs no review; empty for both.
	Skipped string `json:"skipped,omitempty"`
	// Reviewers is how many reviewers are set up, at most 8.
	Reviewers  int    `json:"reviewers"`
	CLIVersion string `json:"cliVersion,omitempty"`
}

// LocalReviewSummary is a LocalReview with how the review went, sent after
// it: how many reviewers finished and how many failed.
type LocalReviewSummary struct {
	LocalReview
	Finished int  `json:"finished"`
	Failed   int  `json:"failed"`
	Reused   bool `json:"reused,omitempty"`
}

// SetupNote is one thing the service says the caller's setup is missing,
// printed as "Setup: <message>". The wording is the service's.
type SetupNote struct {
	Code    string `json:"code"`
	Message string `json:"message"`
}

// Bounds of Request.Include, which the service enforces too.
const (
	MaxIncludePatterns     = 64
	MaxIncludePatternBytes = 256
)

// Attribution mirrors the check request's attribution: which agent harness
// and models wrote the change. All of it is asserted by the client.
type Attribution struct {
	Harness        string `json:"harness,omitempty"`
	HarnessVersion string `json:"harnessVersion,omitempty"`
	// SessionID is the harness's own opaque session id.
	SessionID string            `json:"sessionId,omitempty"`
	Models    []AttributedModel `json:"models,omitempty"`
}

// AttributedModel is one model, at one effort level, and the
// repository-relative files it wrote. The service keeps only the files the
// change writes, and ties a finding to the model whose files hold its path.
type AttributedModel struct {
	Model  string   `json:"model"`
	Effort string   `json:"effort,omitempty"`
	Source string   `json:"source,omitempty"`
	Files  []string `json:"files,omitempty"`
}

// Selection mirrors CheckSelection. File entries are repository-relative
// .rqlp paths resolved inside the patched tree, which the service runs on top
// of its hosted catalog. The CLI sends the selected files, policy IDs, packs,
// and categories.
type Selection struct {
	Files      []string `json:"files,omitempty"`
	Packs      []string `json:"packs,omitempty"`
	PolicyIDs  []string `json:"policyIds,omitempty"`
	Categories []string `json:"categories,omitempty"`
}

// IsEmpty reports whether the selection would serialize to an empty object.
func (s Selection) IsEmpty() bool {
	return len(s.Files) == 0 && len(s.Packs) == 0 &&
		len(s.PolicyIDs) == 0 && len(s.Categories) == 0
}

// Response is the successful POST /v1/check body, mirrored from
// CheckResponse. The service answers structure only; the client renders it.
type Response struct {
	Checks []CheckNotice `json:"checks"`
	// CheckID is the check that answered. A service from before it omits it.
	CheckID string `json:"checkId,omitempty"`
	// ReviewTracking is "findings" when the workspace has turned on review
	// tracking, so the CLI reports its local review. Anything else, absent
	// included, means it sends nothing.
	ReviewTracking string `json:"reviewTracking,omitempty"`
	// Setup is what the service says the caller's setup is missing: at most
	// one note, on a member's early checks. A service from before it omits it.
	Setup []SetupNote `json:"setup,omitempty"`
	// WorkspaceID is the workspace the check ran in. An operator token's
	// answer and a service from before it omit it.
	WorkspaceID string             `json:"workspaceId,omitempty"`
	Status      string             `json:"status"`
	BaseCommit  string             `json:"baseCommit"`
	Applied     bool               `json:"applied"`
	Summary     Summary            `json:"summary"`
	Findings    []Finding          `json:"findings"`
	Incomplete  []IncompletePolicy `json:"incomplete"`
	// Inconclusive names at most 50 of the Summary.Inconclusive checks, one
	// per policy, sorted by id. A service from before it omits it.
	Inconclusive []IncompletePolicy `json:"inconclusive"`
	// InconclusiveElsewhere names the Inconclusive checks about files the
	// change does not write, at most 50, sorted by id.
	InconclusiveElsewhere []IncompletePolicy `json:"inconclusiveElsewhere"`
	// RunFailures names each cause that left every check in an analyzer run
	// incomplete, most-affected first. A service from before them omits it.
	RunFailures []RunFailure `json:"runFailures,omitempty"`
	// Failure says why the analysis did not complete, when it failed.
	Failure string `json:"failure,omitempty"`
	// RepositoryAdded says the check carried an approved add and the service
	// added the repository to the workspace. A service from before it omits
	// it.
	RepositoryAdded bool `json:"repositoryAdded,omitempty"`
	// PullRequestChecksTurnedOn says whether this check turned the
	// workspace's Check pull requests setting on for the repository, as the
	// workspace's default does at an owner's or manager's first check of a
	// repository whose pull request checks nobody has decided. It is nil
	// from a service that does not say.
	PullRequestChecksTurnedOn *bool `json:"pullRequestChecksTurnedOn,omitempty"`
	// ReusedFrom names the workspace member whose identical check answered
	// this one, when another login in the workspace started it. The service
	// did not charge for it. The caller's own check, and a service from
	// before it, omit it.
	ReusedFrom *ReusedFrom `json:"reusedFrom,omitempty"`
	// InlineSuppressed lists every finding an inline `slopcop: ignore`
	// comment accepted, the change's own first, at most 300;
	// Summary.InlineSuppressed counts them all. They never change the status.
	// A service or analyzer from before BrokkAi/bifrost-service#1089 omits it.
	InlineSuppressed []InlineSuppressedFinding `json:"inlineSuppressed,omitempty"`
	// DirectiveWarnings lists each inline `slopcop: ignore` comment that
	// accepted nothing, at most 300; Summary.DirectiveWarnings counts them
	// all. They are warnings, never findings, and never change the status.
	DirectiveWarnings []DirectiveWarning `json:"directiveWarnings,omitempty"`
	// Exclusions is what the [check] section of the checked tree's
	// .slopcop/config.toml excluded. Nil when the tree has none, or from a
	// service from before BrokkAi/bifrost-service#1103.
	Exclusions *Exclusions `json:"exclusions,omitempty"`
	// RepositoryFailOn is the [check] fail_on of the checked tree's and the
	// base commit's .slopcop/config.toml. Nil when neither sets one, or from
	// a service or runner from before BrokkAi/bifrost-service#1526.
	RepositoryFailOn *RepositoryFailOn `json:"repositoryFailOn,omitempty"`
	// RepositorySize is how much of the checkout bounds the check's checkout
	// used, counts only. A service or runner from before
	// BrokkAi/bifrost-service#1192 omits it.
	RepositorySize *RepositorySize `json:"repositorySize,omitempty"`
	// OrgRules names the shared rules from the owner's .slopcop repository
	// that the check ran. Nil when it ran none, or from a service that
	// predates organization rules.
	OrgRules *OrgRules `json:"orgRules,omitempty"`
	// Credits is what funds the workspace's next checks. Nil for a workspace
	// that is never charged for a check, and from a service from before it.
	Credits *Credits `json:"credits,omitempty"`
	// Changes is the workspace's plan when it is priced by reviewed change,
	// in place of Credits. Nil for a service that prices by check, and from
	// a service from before plans.
	Changes *Changes `json:"changes,omitempty"`
	// PullRequestOverlap is set when the request named a workflow's pull
	// request head and the SlopCop GitHub App also started a static check
	// of it. A service from before it, and every other check, omit it.
	PullRequestOverlap *PullRequestOverlap `json:"pullRequestOverlap,omitempty"`
}

// Credits mirrors CheckCredits: the workspace's free checks and credits as
// the service admits a check, free checks first, then credits at the
// check's price.
type Credits struct {
	// FreeChecksLeft and FreeChecksPerPeriod count the free checks left in
	// the current period and the ones it holds.
	FreeChecksLeft      int64 `json:"freeChecksLeft"`
	FreeChecksPerPeriod int64 `json:"freeChecksPerPeriod"`
	// Period is day or month: how often the free checks come back, at
	// ResetsAt.
	Period   string `json:"period"`
	ResetsAt string `json:"resetsAt"`
	// AvailableCredits is what admission can spend, exactly; it may be a
	// fraction, or below zero.
	AvailableCredits float64 `json:"availableCredits"`
	// CheckPriceCredits is the price of a check once the free checks are
	// used.
	CheckPriceCredits float64 `json:"checkPriceCredits"`
	// ChecksLeft counts the checks the free checks and credits pay for
	// together.
	ChecksLeft int64 `json:"checksLeft"`
	// Low says the service judges ChecksLeft low enough to warn about.
	Low bool `json:"low"`
	// TopUpURL is where to add credits.
	TopUpURL string `json:"topUpUrl,omitempty"`
}

// OrgRules is the set of an owner's shared rules a check ran: where they
// came from and which files, never their content.
type OrgRules struct {
	// Repository is the owner's rules repository, owner/.slopcop.
	Repository string `json:"repository"`
	// Commit is the commit of its default branch the rules were read at.
	Commit string `json:"commit"`
	// Files is each rule file's path in that repository.
	Files []string `json:"files"`
}

// RepositorySize mirrors CheckRepositorySize. It names no paths: a client
// told the repository is near the limit finds what is large in its own
// checkout.
type RepositorySize struct {
	// Files and Bytes are what the checkout held, its fetched history
	// included, which is what the bounds count.
	Files int64 `json:"files"`
	Bytes int64 `json:"bytes"`
	// MaxFiles and MaxBytes are the bounds.
	MaxFiles int64 `json:"maxFiles"`
	MaxBytes int64 `json:"maxBytes"`
	// ExcludedFiles and ExcludedBytes count the files of the checked tree
	// that .bifrostignore and [check] exclude left out, and their size.
	ExcludedFiles int64 `json:"excludedFiles"`
	ExcludedBytes int64 `json:"excludedBytes"`
	// NearLimit says the checkout used at least 80% of either bound.
	NearLimit bool `json:"nearLimit"`
}

// Exclusions mirrors CheckExclusions. Paths, rules and reasons come from the
// analyzed repository and are hostile.
type Exclusions struct {
	// Config is the file the scopes come from, .slopcop/config.toml.
	Config string `json:"config"`
	// Scopes lists exclude first, when set, then each exclude_rules entry in
	// the file's order, including one that matched nothing in this change.
	Scopes   []ExclusionScope   `json:"scopes"`
	Warnings []ExclusionWarning `json:"warnings"`
	// ExcludedFiles counts the changed files exclude kept from every rule.
	ExcludedFiles int `json:"excludedFiles"`
	// ExcludedPairs counts the distinct (file, rule) pairs the
	// exclude_rules entries kept from the check.
	ExcludedPairs int `json:"excludedPairs"`
	// ExcludedFindings counts the findings those entries dropped.
	ExcludedFindings int `json:"excludedFindings"`
	// OnlyExcluded says the change wrote files and [check] left nothing to
	// check, so a clean status means nothing ran.
	OnlyExcluded bool `json:"onlyExcluded"`
	// Included is what the request's include brought back into the check.
	// Nil when the request sent no include, or from a service from before
	// it.
	Included *IncludedFiles `json:"included,omitempty"`
}

// IncludedFiles is the changed files a request's include brought back into
// the check although .bifrostignore or [check] exclude keeps them out. They
// no longer count in ExcludedFiles. Paths and files come from the analyzed
// repository and are hostile.
type IncludedFiles struct {
	// Paths are the request's include patterns.
	Paths []string `json:"paths"`
	// Files are the changed files brought back, sorted, at most 300, which
	// FileCount counts.
	Files     []string `json:"files"`
	FileCount int      `json:"fileCount"`
}

// RepositoryFailOn mirrors the service's repositoryFailOn: the threshold a
// repository commits in [check] fail_on for every reader of its checks.
type RepositoryFailOn struct {
	// Config is the file the threshold comes from, .slopcop/config.toml.
	Config string `json:"config"`
	// Level is the checked tree's fail_on; empty when the change removed the
	// base's.
	Level string `json:"level,omitempty"`
	// BaseLevel is the base commit's fail_on; empty when it sets none.
	BaseLevel string `json:"baseLevel,omitempty"`
	// Changed says the change itself set, removed or altered the threshold.
	Changed bool `json:"changed,omitempty"`
	// Applied says Level decided the status, because the request named no
	// failOn.
	Applied bool `json:"applied,omitempty"`
}

// ExclusionScope mirrors ExclusionScope: exclude (AllRules) or one
// exclude_rules entry.
type ExclusionScope struct {
	// Paths are the entry's gitignore patterns.
	Paths    []string `json:"paths"`
	AllRules bool     `json:"allRules,omitempty"`
	// RulePatterns are the entry's rules as written; Rules the selected
	// policies they name, at most 300, which RuleCount counts.
	RulePatterns []string `json:"rulePatterns,omitempty"`
	Rules        []string `json:"rules,omitempty"`
	RuleCount    int      `json:"ruleCount,omitempty"`
	Reason       string   `json:"reason,omitempty"`
	// Files are the changed files the paths match, at most 300, which
	// FileCount counts.
	Files     []string `json:"files"`
	FileCount int      `json:"fileCount"`
	Pairs     int      `json:"pairs,omitempty"`
	// NotRun names the rules excluded on every changed file, which did not
	// run at all.
	NotRun []string `json:"notRun,omitempty"`
}

// ExclusionWarning mirrors ExclusionWarning. Kind is unmatched_rule for a
// rule pattern that names no selected policy, or unknown.
type ExclusionWarning struct {
	Kind string `json:"kind"`
	Rule string `json:"rule"`
}

// InlineSuppressedFinding mirrors InlineSuppressedFinding: a finding an inline
// comment accepted. Text fields come from the analyzed repository and are
// hostile.
type InlineSuppressedFinding struct {
	PolicyID  string `json:"policyId"`
	Severity  string `json:"severity"`
	Certainty string `json:"certainty"`
	Path      string `json:"path"`
	StartLine *int   `json:"startLine"`
	EndLine   *int   `json:"endLine"`
	Title     string `json:"title"`
	// New says the change wrote the finding's lines or the comment's line.
	New       bool            `json:"new"`
	Directive InlineDirective `json:"directive"`
}

// InlineDirective is the comment that accepted an InlineSuppressedFinding.
type InlineDirective struct {
	// Line is the comment's one-based line.
	Line *int `json:"line"`
	// Blanket says the comment names no policy and accepts any finding on its
	// line.
	Blanket  bool     `json:"blanket"`
	Policies []string `json:"policies"`
	Reason   *string  `json:"reason"`
}

// DirectiveWarning mirrors DirectiveWarning: an inline comment that accepted
// nothing. Kind is unused, missing_reason, malformed or unknown.
type DirectiveWarning struct {
	Kind     string   `json:"kind"`
	Path     string   `json:"path"`
	Line     *int     `json:"line"`
	Policies []string `json:"policies"`
	Reason   string   `json:"reason,omitempty"`
	// Detail says what does not parse, for a malformed comment.
	Detail string `json:"detail,omitempty"`
	// New says the change wrote the comment's line.
	New bool `json:"new"`
}

// Directive warning kinds.
const (
	DirectiveUnused        = "unused"
	DirectiveMissingReason = "missing_reason"
	DirectiveMalformed     = "malformed"
)

// Summary mirrors CheckSummary.
type Summary struct {
	Files int `json:"files"`
	// AuditedFiles counts the request's AuditPaths. The service leaves it
	// out of a check that audits nothing.
	AuditedFiles int `json:"auditedFiles,omitempty"`
	// Findings counts the listed findings. The service lists only new ones,
	// so it equals NewFindings; ExistingFindings counts the rest.
	Findings int `json:"findings"`
	// NewFindings counts the findings the change introduced or touched. Only
	// these decide the status.
	NewFindings int `json:"newFindings"`
	// ExistingFindings counts the findings that were already in the code.
	// They never change the status.
	ExistingFindings   int `json:"existingFindings"`
	IncompletePolicies int `json:"incompletePolicies"`
	// IncompletePolicyIDs names at most 50 incomplete checks;
	// IncompletePolicies counts them all.
	IncompletePolicyIDs []string `json:"incompletePolicyIds"`
	// Inconclusive counts the checks that ran and could not prove there is
	// nothing more to find. That is the norm for static analysis, not a
	// fault: they never change the status and IncompletePolicies does not
	// include them.
	Inconclusive int `json:"inconclusive"`
	// InconclusiveElsewhere counts the Inconclusive checks about files the
	// change does not write. A service from before Inconclusive counted only
	// these, and IncompletePolicies counted the rest.
	InconclusiveElsewhere int `json:"inconclusiveElsewhere"`
	// OmittedFindings counts new findings left out because a check found
	// more than it may report. A check keeps new findings first, so this is
	// not zero only when the change itself has more than the bound; findings
	// already in the code that were left out count in ExistingFindings. They
	// never change the status.
	OmittedFindings uint64 `json:"omittedFindings"`
	// RemappedIgnores counts the findings flagged PreviouslyIgnored, so a
	// match to an earlier ignore can be audited. A service from before
	// BrokkAi/bifrost-service#953 omits it.
	RemappedIgnores int    `json:"remappedIgnores"`
	FailOn          string `json:"failOn"`
	// LessCertainFindings counts the new findings the service left out
	// because their certainty is not definite and the request did not ask
	// for all. Findings and NewFindings do not count them and they never
	// change the status. It is 0 under --certainty all. A service from
	// before it omits it, so nil means not sent, never none left out.
	LessCertainFindings *int `json:"lessCertainFindings,omitempty"`
	// ExcludedFiles and ExcludedPairs count what .slopcop/config.toml [check]
	// kept from the check (Exclusions lists it). OnlyExcluded says the change
	// wrote files and [check] left nothing to check: the status is then
	// clean, and nothing ran. A service from before them omits them.
	ExcludedFiles int  `json:"excludedFiles,omitempty"`
	ExcludedPairs int  `json:"excludedPairs,omitempty"`
	OnlyExcluded  bool `json:"onlyExcluded,omitempty"`
	// InlineSuppressed counts the findings inline `slopcop: ignore` comments
	// accepted, listed in Response.InlineSuppressed up to its bound. A
	// service from before it omits it.
	InlineSuppressed int `json:"inlineSuppressed,omitempty"`
	// DirectiveWarnings counts the inline comments that accepted nothing,
	// listed in Response.DirectiveWarnings up to its bound.
	DirectiveWarnings int `json:"directiveWarnings,omitempty"`
}

// IncompletePolicy mirrors IncompletePolicy: a check that did not complete
// and why (timed_out, unreliable, base_comparison_failed, unsupported, or
// other; a service from before unreliable says inconclusive).
type IncompletePolicy struct {
	PolicyID string `json:"policyId"`
	Reason   string `json:"reason"`
	// Detail names, for an unreliable, unsupported or other check, Bifrost's
	// identifiers for why it did not complete as key=value pairs, such as
	// `type=failed reasons=source_read_failed`. A service from before
	// BrokkAi/bifrost-service#993 omits it, and one from before run failures
	// omits it for unreliable.
	Detail string `json:"detail,omitempty"`
	// Files names, for an inconclusive check, the repository paths Bifrost
	// says the verdict concerns, spelled as findings spell them. The service
	// sends them only when Bifrost named every one, and one from before
	// BrokkAi/slopcop#141 never does.
	Files []string `json:"files,omitempty"`
	// Diagnostic is what the analyzer said about one of the repository's own
	// rule files that did not load, compile or run. The service never sends
	// it for a catalog rule, nor does one from before
	// BrokkAi/bifrost-service#1210.
	Diagnostic *PolicyFileDiagnostic `json:"diagnostic,omitempty"`
	// Scope is "run" when every check in the analyzer run shares the cause,
	// which RunFailures then names once. Empty otherwise.
	Scope string `json:"scope,omitempty"`
	// DeclaredReasons is, for an inconclusive check whose rule ended that way
	// on purpose (Detail then has `reasons=declared_inconclusive`), what the
	// rule's author wrote about why. It is the author's text, so it is data
	// to escape. A service from before BrokkAi/bifrost-service#2259 omits it.
	DeclaredReasons DeclaredReasons `json:"declaredReasons,omitempty"`
}

// The service's bounds on a check's declared reasons.
const (
	maxDeclaredReasons     = 4
	maxDeclaredReasonBytes = 512
)

// DeclaredReasons are the reasons a rule's author gave for ending a check
// inconclusive, each one bounded line.
type DeclaredReasons []string

// UnmarshalJSON keeps the reasons within the service's bounds and drops the
// rest. A malformed list is dropped whole instead of failing the check: the
// verdict itself still answers.
func (r *DeclaredReasons) UnmarshalJSON(data []byte) error {
	*r = nil
	var sent []string
	if json.Unmarshal(data, &sent) != nil {
		return nil
	}
	for _, reason := range sent {
		if len(*r) == maxDeclaredReasons {
			break
		}
		if strings.TrimSpace(reason) == "" || len(reason) > maxDeclaredReasonBytes || strings.ContainsAny(reason, "\n\r\u2028\u2029") {
			continue
		}
		*r = append(*r, reason)
	}
	return nil
}

// PolicyFileDiagnostic mirrors PolicyFileDiagnostic. Message is one bounded
// line of the analyzer's text about the caller's own rule file, so it is
// repository data. Line and Column are 1-based, in the rule file, when the
// analyzer placed it there.
type PolicyFileDiagnostic struct {
	Message string `json:"message"`
	Line    *int   `json:"line,omitempty"`
	Column  *int   `json:"column,omitempty"`
}

// ScopeRun marks an incomplete check whose cause is the whole analyzer run's.
const ScopeRun = "run"

// RunFailure mirrors RunFailure: one cause that left every check in an
// analyzer run incomplete. Policies counts every check it left incomplete,
// including those past the listed bound.
type RunFailure struct {
	Reason   string `json:"reason"`
	Detail   string `json:"detail,omitempty"`
	Policies int    `json:"policies"`
}

// Finding mirrors CheckFinding. Text fields come from the analyzed repository
// and are hostile.
type Finding struct {
	RelatedLocations []RelatedLocation `json:"relatedLocations,omitempty"`
	// ID names this finding for `slopcop ignore`. A service from before
	// findings could be ignored omits it.
	ID        string `json:"id,omitempty"`
	PolicyID  string `json:"policyId"`
	Severity  string `json:"severity"`
	Certainty string `json:"certainty"`
	Path      string `json:"path"`
	StartLine *int   `json:"startLine"`
	EndLine   *int   `json:"endLine"`
	// StartColumn and EndColumn are the analyzer's span: 1-based, StartColumn
	// on StartLine and EndColumn just past the span on EndLine. A service
	// from before BrokkAi/bifrost-service#1143 omits them, and so does one
	// for a finding the analyzer gave no span, or a possible credential.
	StartColumn *int   `json:"startColumn,omitempty"`
	EndColumn   *int   `json:"endColumn,omitempty"`
	Title       string `json:"title"`
	// Message is what the analyzer observed beyond Title, one line of at
	// most 500 characters, such as a quality score and its threshold or the
	// protocol step a typestate rule found broken. Absent when it would say
	// no more than Title.
	Message string `json:"message,omitempty"`
	// New says the change introduced or touched the finding.
	New bool `json:"new"`
	// PreviouslyIgnored is the id of an ignored finding this one plausibly
	// is: the same rule in the same file at the same place, under a new id
	// because its code changed. The ignore does not cover it; `slopcop
	// ignore` with ID does. A service from before
	// BrokkAi/bifrost-service#953 omits it.
	PreviouslyIgnored string `json:"previouslyIgnored,omitempty"`
	// SuggestedWord is, for a misspelled-identifier finding, the flagged
	// identifier part, which `slopcop dictionary add` with ID adds to the
	// workspace dictionary. A service from before
	// BrokkAi/bifrost-service#962 omits it.
	SuggestedWord string `json:"suggestedWord,omitempty"`
	// Dependency is set on a dependency advisory finding: the package, the
	// advisory and the fix. A service from before BrokkAi/bifrost-service#884
	// omits it, and the client drops one it cannot validate.
	Dependency *Dependency `json:"dependency,omitempty"`
	// CommentKey names the finding across checks, where ID is new in every
	// one: `static:` and 20 hex digits from the finding's rule and stable
	// key. `slopcop comment` marks a finding's pull request comment with it,
	// as the SlopCop GitHub App does, so neither comments it twice. A
	// service from before BrokkAi/bifrost-service#1572 omits it.
	CommentKey string `json:"commentKey,omitempty"`
}

// RelatedLocation identifies a candidate location reported alongside a finding.
type RelatedLocation struct {
	Path      string `json:"path"`
	StartLine int    `json:"startLine"`
	EndLine   int    `json:"endLine"`
	Message   string `json:"message"`
}

// CheckNotice describes a check's readiness independently of analysis completeness.
type CheckNotice struct {
	PolicyID string `json:"policyId"`
	Status   string `json:"status"`
	Message  string `json:"message"`
}

// KnownStatus reports whether this client knows the response status.
func (r Response) KnownStatus() bool {
	switch r.Status {
	case StatusClean, StatusFindings, StatusIncomplete:
		return true
	}
	return false
}

// ExitCode maps the response status to the analyzer exit contract. Only
// clean exits 0: a status this client does not know never passes a check.
func (r Response) ExitCode() int {
	switch r.Status {
	case StatusClean:
		return ExitClean
	case StatusFindings:
		return ExitFindings
	default:
		return ExitIncomplete
	}
}

// Pending is a check that was still running when --timeout ran out. The
// service keeps running it, and the same check asked again attaches to it.
type Pending struct {
	// RetryAfter is the service's suggested wait in seconds before asking
	// again.
	RetryAfter int
	// Message and Remedy are the service's check_running text.
	Message string
	Remedy  string
	// NotStarted says the service rate-limited the check until the wait ran
	// out, so it never started and no result will come of it.
	NotStarted bool
}

const (
	pendingMessage = "The check is still running."
	pendingRemedy  = "Run the same check again to wait for its result."
)

func (p *Pending) Error() string { return p.Message }

// RemedyText is the message and remedy an agent prints verbatim.
func (p *Pending) RemedyText() string {
	return strings.TrimSpace(p.Message + "\n" + p.Remedy)
}

// ReusedFrom is who started the check another member's request reused, by
// the display name the workspace's member list shows, and when.
type ReusedFrom struct {
	Name      string    `json:"name"`
	StartedAt time.Time `json:"startedAt"`
}
