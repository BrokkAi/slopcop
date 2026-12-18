// Package review runs the local LLM review half of a check: independent
// reviewer agents, started over the Agent Client Protocol, read the change
// from the base tree to a snapshot of the working tree, and each must answer
// exactly "No findings." for the review to be clean.
package review

import "time"

// Family is a reviewer model family, in the order reviewers are chosen.
type Family string

const (
	// Terra is GPT Terra through the Codex ACP adapter.
	Terra Family = "terra"
	// Sol is GPT Sol through the Codex ACP adapter.
	Sol Family = "sol"
	// Flash is DeepSeek Flash through the dsh ACP adapter.
	Flash Family = "flash"
	// Haiku is Claude Haiku through the Claude ACP adapter.
	Haiku Family = "haiku"
	// Sonnet is Claude Sonnet through the Claude ACP adapter, restricted as
	// Haiku is.
	Sonnet Family = "sonnet"
	// Opus is Claude Opus through the Claude ACP adapter, restricted as
	// Haiku is.
	Opus Family = "opus"
	// Gemini is Google Gemini through the Antigravity CLI's ACP server. It is
	// opt-in: Antigravity's web search cannot be turned off or refused, so it
	// runs only when named in review.reviewers or review.fallbacks.
	Gemini Family = "gemini"
	// Kimi is Moonshot's Kimi K3 through Kimi Code CLI's ACP server. It is
	// opt-in: it needs an API key, and it sends the change to Moonshot.
	Kimi Family = "kimi"
	// Grok is xAI Grok through the Grok Build CLI's ACP server. It is opt-in:
	// its restrictions have layers SlopCop cannot verify from outside, such
	// as what the CLI itself sends over the network.
	Grok Family = "grok"
	// Ollama is a model the user installed in Ollama, through OpenCode's ACP
	// server. It is opt-in: it needs a chosen model, and a small local model
	// is a weaker reviewer, so it runs only when named in review.reviewers or
	// review.fallbacks.
	Ollama Family = "ollama"
	// OpenRouter is a model the user names in review.models.openrouter, run
	// by SlopCop's read-only chat agent. It is opt-in: it needs that choice
	// and sends the review through a third party.
	OpenRouter Family = "openrouter"
)

// Families lists, in priority order, the families `slopcop init` may choose.
// Sonnet and Opus follow Haiku, so a machine with Claude Code alone gets a
// second Claude reviewer instead of one, and Opus, the costliest, comes last.
// Gemini, Kimi, Grok, Ollama and OpenRouter are left out because they are opt-in.
var Families = []Family{Terra, Sol, Flash, Haiku, Sonnet, Opus}

const (
	MaxReviewers         = 4
	DefaultReviewerCount = 2
	// DefaultTimeout bounds each reviewer, from adapter launch to its reply.
	DefaultTimeout = 20 * time.Minute
	// DefaultMinCompleted is how many reviewers must finish for a review
	// to be clean when review.minCompleted is unset, or the number of
	// reviewers when fewer are configured.
	DefaultMinCompleted = 2
	// CleanReply is the exact reply that approves the change.
	CleanReply = "No findings."
)

// Status is the outcome of a review, or of one reviewer.
type Status string

const (
	// StatusClean: at least Settings.MinCompleted reviewers replied exactly
	// CleanReply, and every other reviewer failed after its retry.
	StatusClean Status = "clean"
	// StatusFindings: at least one reviewer reported findings. Other
	// reviewers may have failed.
	StatusFindings Status = "findings"
	// StatusFailed: fewer than Settings.MinCompleted reviewers finished
	// and none reported findings, or the review could not run.
	StatusFailed Status = "failed"
	// StatusEmpty: the base tree and the working-tree snapshot are the same,
	// so there was nothing to review and no reviewer ran.
	StatusEmpty Status = "empty"
)

// Settings choose and bound the reviewers.
type Settings struct {
	Reviewers       []Family
	ReviewerEfforts []string
	// Timeout bounds each reviewer.
	Timeout time.Duration
	// Fallbacks stand in, in order, for reviewers that still fail after
	// their retry, while fewer than MinCompleted reviewers have finished.
	Fallbacks       []Family
	FallbackEfforts []string
	// MinCompleted is how many reviewers, primaries or fallbacks, must
	// finish for a clean review; a reviewer that still fails is reported but
	// does not block one. Zero means DefaultMinCompleted, capped at the
	// number of reviewers.
	MinCompleted int
	// SecondPass asks each Codex and Claude Code reviewer to look again on
	// the first review of a change of secondPassLines or more. It is off
	// unless set: it about doubles how long that review takes.
	SecondPass bool
	// Adapters overrides argv by adapter name. An adapter without an entry
	// uses its pinned npx package.
	Adapters map[string][]string
	// Provider, when ProviderCopilot, runs every family GitHub Copilot
	// serves through the Copilot CLI instead of the family's own adapter.
	Provider string
	// Models names the model of each family that does not choose its own:
	// an installed Ollama model for Ollama, a vendor/model for a chat family.
	Models map[Family]string
	// DSHKeyFile, when set, is an absolute path to a file holding the
	// DeepSeek API key. The default dsh command passes it with
	// --api-key-file; a configured dsh command is used as written.
	DSHKeyFile string
	// Prices are the user's own prices, by model id, family or adapter.
	// One always applies over an adapter's own figure and the list prices.
	Prices PriceTable
	// Billing says, by adapter, how the user's login pays.
	Billing map[string]string
}

// ProviderCopilot routes the families Copilot serves through Copilot CLI.
const ProviderCopilot = "copilot"

func (s Settings) minCompleted() int {
	if s.MinCompleted > 0 {
		return s.MinCompleted
	}
	return min(DefaultMinCompleted, max(len(s.Reviewers), 1))
}

// Capture names exactly what was reviewed.
type Capture struct {
	BaseCommit string `json:"baseCommit"`
	BaseTree   string `json:"baseTree"`
	// Tree is the snapshot of the working tree: HEAD plus every tracked,
	// untracked and deleted path, without ignored files.
	Tree string `json:"tree"`
	// DiffTree is the subset reviewed after large data artifacts are omitted.
	// Tree remains the full snapshot identity used for approval and overrides.
	DiffTree string `json:"diffTree,omitempty"`
	// Numstat is `git diff --numstat BaseTree CheckedTree()`.
	Numstat string `json:"numstat"`
	// Branch is the branch that was checked out when the snapshot was taken,
	// "" when HEAD was detached. The review's rounds are that branch's. It is
	// not stored: the round ledger already keys the rounds by it.
	Branch       string   `json:"branch,omitempty"`
	ChangedLines int      `json:"changedLines,omitempty"`
	MergedIn     []string `json:"mergedIn,omitempty"`
	Unattributed string   `json:"unattributed,omitempty"`
	// NonCode lists, sorted, the changed files in the non-code review scope:
	// documentation and other prose the repository's [review] non_code
	// names. The reviewers read them for accuracy and clarity, not as code.
	NonCode []string `json:"nonCode,omitempty"`
	// LeftOut lists, sorted by path, the changed files the check kept out
	// of the reviewed tree: the ones .bifrostignore or [check] exclude keeps
	// out of checks, and large data files. The reviewers are told they are
	// part of the change, so a reference to one is not reported as missing.
	LeftOut []LeftOutFile `json:"leftOut,omitempty"`
}

// LeftOutFile is a changed file the check kept out of the reviewed tree.
type LeftOutFile struct {
	Path string `json:"path"`
	// Change is "added", "modified" or "deleted".
	Change string `json:"change"`
	Bytes  int64  `json:"bytes"`
	// Reason is gitx.OmittedExcluded or a size filter reason, such as
	// "large-json" or "large-binary".
	Reason string `json:"reason"`
}

// CheckedTree names the contents actually sent to the reviewers.
func (c Capture) CheckedTree() string {
	if c.DiffTree != "" {
		return c.DiffTree
	}
	return c.Tree
}

// Empty reports whether the capture has nothing to review.
func (c Capture) Empty() bool { return c.BaseTree == c.CheckedTree() }

// Reviewer is one reviewer's result.
type Reviewer struct {
	// Name is "<position>-<family>", such as "1-terra".
	Name   string `json:"name"`
	Family Family `json:"family"`
	// Adapter names the ACP adapter that ran the reviewer.
	Adapter string `json:"adapter,omitempty"`
	Model   string `json:"model,omitempty"`
	// ModelVersion is the version an adapter's alias for its family's
	// current model, such as Claude Code's "opus", stood for when the
	// reviewer ran, as the adapter's model list named it ("Opus 5.5").
	// Empty when Model names its own version or the list named none.
	ModelVersion string `json:"modelVersion,omitempty"`
	Effort       string `json:"effort,omitempty"`
	Status       Status `json:"status"`
	// Text is the reviewer's final reply: agent message text after its last
	// tool call.
	Text  string `json:"text,omitempty"`
	Error string `json:"error,omitempty"`
	// Log is the reviewer's inbound ACP stream as JSON lines.
	Log string `json:"log,omitempty"`
	// FirstError and FirstLog describe the failed first attempt of a
	// reviewer that was retried; the fields above describe the retry.
	FirstError string `json:"firstError,omitempty"`
	FirstLog   string `json:"firstLog,omitempty"`
	// FailureKind says why a failed reviewer did not finish, from a fixed
	// list; empty for one that finished, and for a failure saved before the
	// kind was.
	FailureKind FailureKind `json:"failureKind,omitempty"`
	// StandsInFor names the reviewer a fallback replaced.
	StandsInFor string `json:"standsInFor,omitempty"`
	// Warning says how the reviewer ran differently from what was asked,
	// such as on Copilot's Auto model or at its default effort.
	Warning string `json:"warning,omitempty"`
	// UnreadChange says which changed file a reviewer that reported findings
	// could not read. Its findings stand, but overriding them cannot approve
	// the change, since the reviewer did not cover it.
	UnreadChange string `json:"unreadChange,omitempty"`
	// SecondPass is the reviewer's second look in the same session, when it
	// was asked for one. Text above already holds the findings it added.
	SecondPass *SecondPass `json:"secondPass,omitempty"`
	// Coverage is how much of the change the reviewer opened, over both
	// passes; nil when it was never prompted or that could not be told. It
	// is the attempt's that gave the reply, not a failed first one's.
	Coverage *Coverage `json:"coverage,omitempty"`
	// Usage is what the reviewer's model calls used in this check, retry
	// included; nil when it was never prompted, and on a reused review.
	Usage *Usage `json:"usage,omitempty"`
	// Cost is what Usage comes to; nil when nothing prices it.
	Cost *Cost `json:"cost,omitempty"`
	// Billing is how the reviewer's login pays: BillingMetered,
	// BillingSubscription or BillingLocal, and empty when not known.
	Billing string `json:"billing,omitempty"`
}

// SecondPass is what a reviewer replied when it was asked to look again
// after its first reply.
type SecondPass struct {
	// Text is the second reply as the reviewer gave it: more findings, or
	// the clean reply when it had none to add.
	Text string `json:"text,omitempty"`
	// Error says why the pass did not finish. The first reply then stands
	// alone as the reviewer's review.
	Error string `json:"error,omitempty"`
}

// Added is how many findings the pass added to the reviewer's reply.
func (p *SecondPass) Added() int {
	if p == nil {
		return 0
	}
	added := passAdds(p.Text)
	if added == "" {
		return 0
	}
	return len(ParseFindings("", added, nil))
}

// Verdict is the outcome of one review.
type Verdict struct {
	Status       Status     `json:"status"`
	Capture      Capture    `json:"capture"`
	IntentSource string     `json:"intentSource,omitempty"`
	LogDir       string     `json:"logDir,omitempty"`
	Reviewers    []Reviewer `json:"reviewers,omitempty"`
	// Error says why a failed review failed when no single reviewer is
	// responsible, such as missing configuration or unwritable state.
	Error string `json:"error,omitempty"`
	// Incomplete is set when fewer than Settings.MinCompleted reviewers
	// finished; with findings, the check still cannot pass.
	Incomplete bool `json:"incomplete,omitempty"`
	// Reused is set when the verdict is an earlier complete review of the
	// same capture by the same reviewers, returned without running again:
	// with the same intent, or with any intent for a clean review of a tree
	// still approved for push, and for a review with a finding override made
	// since.
	Reused bool      `json:"reused,omitempty"`
	Time   time.Time `json:"time"`
	// Overridden are the findings that matched a finding the author overrode
	// with `slopcop override <rv-id>`, or that repeat, at lines unchanged
	// since, a finding of an earlier round the author accepted with
	// `slopcop override --reason`. Findings leaves them out, and they do not
	// make the review's Status findings.
	Overridden []OverriddenFinding `json:"overridden,omitempty"`
	// PromptOverrides are the ids of the overridden findings the reviewers
	// were told not to report. A review is not reused once one is undone: a
	// reviewer may have left that finding out only because it was told to.
	PromptOverrides []string `json:"promptOverrides,omitempty"`
	// Convergence places the review in its branch's rounds and says how many
	// of its findings are new; nil on a record from before it was kept.
	Convergence *Convergence `json:"convergence,omitempty"`
	// PatchReuse is set on a review after the base moved under a branch
	// whose last review was clean: the reviewers read only what changed
	// since that review's snapshot. With Reused, a later check reused that
	// review.
	PatchReuse *PatchReuse `json:"patchReuse,omitempty"`
	// DurationsMs is how long each reviewer ran, retry included, by Name. It
	// is kept here rather than on Reviewer because the check's JSON report
	// prints Reviewer as it is.
	DurationsMs map[string]int64 `json:"durationsMs,omitempty"`
	// DurationMs is how long the review ran, from its start until its
	// reviewers were done; zero on a review that ran no reviewer.
	DurationMs int64 `json:"durationMs,omitempty"`
}

// OverriddenFinding is a reported finding that matched a finding override.
type OverriddenFinding struct {
	Finding
	// OverrideID is the id of the overridden finding it matched: its own ID when
	// it is the same text, and another when a reviewer reworded it.
	OverrideID string `json:"overrideId"`
	// Match says how it matched: MatchText or MatchWords.
	Match string `json:"match"`
	// Round, when set, is the earlier review round whose override accepted
	// the finding it repeats, at lines unchanged since; OverrideID is then
	// that finding's id. Zero means a finding override matched.
	Round int `json:"round,omitempty"`
	// SharedBy, Actor and Reason are set when the override it matched is
	// shared with the workspace: the name of the account that made it,
	// "person", "agent" or "agent (<harness>)" as its CLI said, and its
	// reason. SharedBy is empty when the service named no account.
	SharedBy string `json:"sharedBy,omitempty"`
	Actor    string `json:"actor,omitempty"`
	Reason   string `json:"reason,omitempty"`
}

// Options are the inputs of Run.
type Options struct {
	// Mode is the check's mode, "both" or "ai", recorded in last.json.
	Mode string
	// Root is the repository's top-level directory.
	Root string
	// BaseCommit is the commit the change is reviewed against; the check's
	// static half uses the same one.
	BaseCommit string
	// Intent is the --intent fallback, used only when no transcript names
	// the user's own messages.
	Intent   string
	Settings Settings
	// Scope, when set, scopes the delta of a review since a clean one, from
	// base to tree, as the check scoped the change: omitted are the paths the
	// review would leave out of it (by .bifrostignore, [check] exclude or the
	// size filter, less what --include and the [review] scopes bring back),
	// and nonCode the ones it reads as documentation. Without it the delta
	// is read whole, and as code.
	Scope func(base, tree string) (omitted, nonCode []string, err error)
	// Starting, when set, is called once, just before the first reviewer
	// starts. A review that is reused, or that ends before any reviewer
	// starts, does not call it.
	Starting func()
}

// Record is what last.json holds: the latest check that ran a review, with
// the static half's exit and status when the check had one, so an override
// can reject static findings, failures, and pending checks.
type Record struct {
	ReuseKey string `json:"reuseKey,omitempty"`
	// ContentKey is ReuseKey without the intent: what the reviewers read
	// and who read it. A clean review of an approved tree, and a review with
	// a new finding override, are reused when only the intent changed.
	ContentKey string `json:"contentKey,omitempty"`
	// ConfigKey is ContentKey without the capture: who read the change and
	// how they were asked. After the base moves, only a clean review under the
	// same one lets the next review read just what changed since.
	ConfigKey string `json:"configKey,omitempty"`
	// Mode is "both" or "ai".
	Mode string `json:"mode"`
	// StaticExit is the static half's exit code; nil in "ai" mode.
	StaticExit *int `json:"staticExit,omitempty"`
	// StaticBlocksPush records whether the hosted result prevents approval.
	StaticBlocksPush bool `json:"staticBlocksPush,omitempty"`
	// StaticRunFailed records that the hosted result blocks only because it
	// checked nothing: an analyzer run failed with no finding at or above the
	// push level, or the service rate-limited the check (which only a person
	// may accept); and the check judged the review to pass or its findings
	// overridable. `slopcop override --reason` may accept such a
	// tree. A record from before it leaves it false, so it never does.
	StaticRunFailed bool `json:"staticRunFailed,omitempty"`
	// StaticNotRun says why StaticRunFailed: run_failed, or rate_limited
	// for a static half the service refused under its rate limit, which only
	// a person may accept. A record from before it leaves it empty for a
	// failed analyzer run.
	StaticNotRun NotRun `json:"staticNotRun,omitempty"`
	// StaticStatus is the hosted half's own status; empty in AI mode.
	StaticStatus string `json:"staticStatus,omitempty"`
	// StaticRequired records that this "ai" review ran where the static half
	// could have run: the checkout has an origin, the CLI holds a token, and
	// origin has a branch the service can read. Neither the check nor an
	// override approves such a tree on the review alone, so a review-only
	// check cannot stand in for the static half at the push gate.
	StaticRequired bool `json:"staticRequired,omitempty"`
	// Accepted is the `slopcop override` that accepted this review's findings.
	// It is on the record rather than the verdict so that a later check, which
	// saves a new record even when it reuses the verdict, does not inherit it.
	Accepted *AcceptedOverride `json:"acceptedOverride,omitempty"`
	// Check is the hosted check this review ran beside, when it answered with
	// an id. Like Accepted it is on the record, so a later check that reuses
	// the verdict does not inherit it.
	Check *CheckRef `json:"check,omitempty"`
	Verdict
}

// AcceptedOverride is an override of a whole review, as it was made. Whether
// it still applies is OverrideState's to say.
type AcceptedOverride struct {
	Reason string    `json:"reason"`
	Time   time.Time `json:"time"`
	// Proposal is set when a person accepted it with `slopcop override
	// --accept` from a proposal an agent recorded with --propose.
	Proposal *AcceptedProposal `json:"proposal,omitempty"`
}
