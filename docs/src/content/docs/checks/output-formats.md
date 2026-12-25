---
title: Output formats
description: "The human, JSON, and SARIF renderings of a check report, with the fields each carries and how failures and pending checks appear in each."
sidebar:
  order: 4
---

The hosted service and local review answer separately; the CLI merges
and renders their results. `--format` only
changes the rendering, never the request, so the service answers the same check
whichever is used, and running the same check again in another format picks up
the same analysis.

## human

The default. One block per new finding, then a summary line, then any omitted
new findings, incomplete rules, and the `Inconclusive:` count. Each block has
the finding's rule and title, a `Message:` line when the analyzer observed more
than the title says, its location (with the column when the service sent the
span), and a `Code:` line quoting a short one-line span from the files the
check uploaded. It has an `ID:` line when the service names one.

```text
New findings
  [warning] bifrost.javascript-codeql-quality.misspelled-identifier: an identifier may be misspelled
    Location: client/lib/feed.ts:16:11
    Code: `segmnet`
    Certainty: possible
    ID: 0f8fad5b-d9cb-469f-a165-70867728950e
    Word: segmnet; add it to the workspace dictionary with `slopcop dictionary add 0f8fad5b-d9cb-469f-a165-70867728950e`

  [warning] bifrost.maintainability.cognitive-complexity: Cognitive complexity 32: renderFeed
    Message: Bifrost computed a score of 32; the quick-review threshold is 15.
    Location: client/lib/feed.ts:40:1
    Certainty: definite
    ID: 7c9e6679-7425-40de-944b-e07fc1f90ae7

2 new findings across 1 file(s); 72 already in the code | Analysis complete
Inconclusive: 1 check(s); they never fail the check.
```

The title, message and quoted code come from the analyzed repository; the
CLI prints them with control characters replaced.

A static-only failed check prints nothing on stdout; stderr starts with
`slopcop: <code>:` followed by the service's message and remedy, verbatim, and
any install or top-up link. `--verbose` names each inconclusive rule and up to five files it concerns, prints the reason a rule's author gave for ending it there (`The rule says:`), explains each reason code once in plain words, and, when a rule may concern the change, says a clean result does not show those rules found nothing there.

After the static report, human output includes a Review section with each
reviewer's verdict, text, log path, and intent source. A reviewer whose adapter
reports its tokens has a `Usage:` line with them and what they cost, and the
section ends with the review's `Cost:`; see
[What a review costs](/reference/configuration/#what-a-review-costs).
Review progress goes to stderr. The prompt carries the captured diff. Reviewers read repository content,
which is untrusted. Claude and DeepSeek reviewers may only read and search
files in a temporary copy of the change; Slopcop refuses their requests to run
commands, change files, or read outside it, but a read outside the checkout that
your own Claude Code settings allow is never asked about. Codex
reviewers run in Codex's read-only sandbox.

## json

```console
slopcop check --format json
```

```json
{
  "checkId": "6f1c2a7e-3b4d-4e5f-8a9b-0c1d2e3f4a5b",
  "status": "findings",
  "approved": false,
  "baseCommit": "0123456789abcdef0123456789abcdef01234567",
  "summary": {
    "files": 1,
    "findings": 74,
    "newFindings": 2,
    "existingFindings": 72,
    "incompletePolicies": 0,
    "incompletePolicyIds": [],
    "inconclusive": 1,
    "omittedFindings": 0,
    "failOn": "warning"
  },
  "findings": [
    {
      "id": "0f8fad5b-d9cb-469f-a165-70867728950e",
      "policyId": "bifrost.javascript-codeql-quality.misspelled-identifier",
      "severity": "warning",
      "certainty": "possible",
      "path": "client/lib/feed.ts",
      "startLine": 16,
      "endLine": 16,
      "startColumn": 11,
      "endColumn": 18,
      "title": "an identifier may be misspelled",
      "new": true,
      "suggestedWord": "segmnet"
    },
    {
      "id": "7c9e6679-7425-40de-944b-e07fc1f90ae7",
      "policyId": "bifrost.maintainability.cognitive-complexity",
      "severity": "warning",
      "certainty": "definite",
      "path": "client/lib/feed.ts",
      "startLine": 40,
      "endLine": 88,
      "startColumn": 1,
      "endColumn": 2,
      "title": "Cognitive complexity 32: renderFeed",
      "message": "Bifrost computed a score of 32; the quick-review threshold is 15.",
      "new": true
    }
  ],
  "incomplete": [],
  "inconclusive": [
    { "policyId": "bifrost.correctness.resource-lifecycle", "reason": "inconclusive", "detail": "type=inconclusive reasons=partial_discovery", "reasons": ["partial_discovery"], "files": ["src/pool.rs"], "elsewhere": true }
  ],
  "inconclusiveReasons": [
    { "reason": "partial_discovery", "meaning": "the analysis could not find all the code the check needs to follow, such as a call it could not resolve, so some paths went unchecked", "checks": 1 }
  ]
}
```

| Field | Meaning |
| --- | --- |
| `checkId` | the check that answered; absent from an older service |
| `staticStatus` | the static half's status when it differs from merged `status` |
| `exitReason` | present only when the check exits `1`: `static_findings` (new static findings crossed `--fail-on`), `review_findings` (only the local review's findings failed it; `summary.findings` can then be `0`), or `static_and_review_findings`. Also in every other `json` document that can exit `1`, and in `sarif` as `properties["slopcop.exitReason"]` |
| `review` | `status`, `reviewers`, `findings`, `error`, `logDir`, `intentSource`, `baseTree`, `tree`, and `reused`. `findings` is what the reviewers reported, parsed from each one's reply: `id` (`rv-` and twelve hex digits, which [`slopcop override <rv-id>`](/checks/false-positives/#override-a-review-finding) takes), `reviewer`, `priority` (`P0` to `P3`, absent when untagged), `path`, `startLine` and `endLine` when the reviewer named a location, `title`, and `message`. When reviewers make the same point, in the same file at overlapping lines with the same text or enough of the same words, it is one finding: the first reviewer's, with the most urgent `priority`, `reviewers` listing each reviewer that raised it, and `alsoReported` holding each other reviewer's own finding as it wrote it (`reviewer`, `id`, `priority`, `startLine`, `endLine`, `title` and `message`); an override of its `id` covers each reviewer's finding in it that repeats the overridden text, and one that does not stays as a finding of its own. Two models seldom word one bug alike, so the bar for the same words is lower here than for an override; read `alsoReported` when its title reads like another point. A reply without a tagged finding is one finding with `malformed: true`, holding the whole reply with no priority or location; read the reviewer's `text`. `overridden`, present when it has any, lists the reported findings left out because they match a finding overridden with `slopcop override <rv-id>`: each with the fields of a finding, `overrideId`, the id of the override it matched, and `match`: `text` for the same text at the same place, `words` for a rewording at the same place, worth reading to be sure it is the same point; and, when the override is one the workspace shares, `sharedBy` (the name of the account that made it, absent when the service names none), `actor` (`person`, `agent` or `agent (<harness>)`) and its `reason`; they are not in `findings` and do not fail the check. `shownOverrides`, present when it has any, lists the ids of the findings overridden with `slopcop override <rv-id>` that the reviewers were shown and told not to raise again; a reviewer that heeds one reports nothing for `overridden` to list. `convergence` places the review in its branch's fix-and-check loop: `round` (1 for the first review since the last clean one, or the next after a round a whole-review override keeps; a reused review keeps the round it ran as and adds none), and how many findings are `new`, `stillOpen` (they repeat an earlier round's finding whose lines are unchanged), `reraised` (they repeat one whose lines changed since, so a fix the reviewers raise again) and `overridden`; `repeats` names, for each repeat, its `id` and `reviewer`, the earlier `round`, the earlier finding it repeats (`of`) and `fixed` when it is reraised. A repeat is a finding in the same file, within 20 lines of where the earlier one's lines are now, with the same text or enough of the same words. A loop converges when `new` falls round on round; rising `new` or `reraised` counts on the same lines is churn. An entry of `reviewers` that was asked to look again has `secondPass` (only with `review.secondPass` on): `text`, its second reply as it gave it, whose findings are already in the entry's `text` and in `findings`, or `error`, why the pass did not finish, in which case its first reply stands; see [The second pass](/checks/read-a-report/#the-second-pass). An entry of `reviewers` that failed has `failureKind`, why in one word: `timeout`, `inactivity` (stopped for sending nothing), `canceled`, `auth`, `quota`, `rate_limit`, `provider_error`, `connection_reply` (the adapter replied with its own connection error), `violation` (SlopCop stopped it for what it tried to do), `incomplete_turn`, `session_setup`, `no_reply`, `invalid_reply` (the reply was not a verdict), `unsupported_change` (it could not read the change), `limit` (it reached one of its limits) or `other`; its `error` says the rest. Each entry of `reviewers` that was prompted has `coverage`, how much of the change it opened: `files` and `opened`, the changed files it was asked to review and those it opened; `changedLines` and `openedLines`, the changed lines in each; and `notOpened`, the changed files it is not known to have opened, absent when it opened them all; see [What each reviewer opened](/checks/read-a-report/#what-each-reviewer-opened). Each entry of `reviewers` that was prompted has `usage`, what its adapter reported for this check, retry and second pass included: `prompts`, `unreported` (prompts that ended without a token report), `inputTokens` (not cached), `cachedReadTokens`, `cachedWriteTokens`, `outputTokens` (reasoning included), `reasoningTokens`, `reportedUsd` when the adapter gave its own cost, `requestMultiplier` for a Copilot model, and `partial` when the report covers less than the reviewer used (OpenCode gives only a turn's last model call, and a retry can give a cost for one attempt alone). Its `cost`, absent when nothing prices the usage, has `usd`, `source` (`configured` for a price you set in `review.prices`, `reported` for the adapter's figure, `list` for the built-in list price), `price` (the price entry used, such as `sonnet 5.5` for a list price) and `partial` when a prompt went unreported or the usage is `partial`; `billing` is `metered`, `subscription` or `local` when known. The review's `cost` adds them up: `usd`, `priced` (how many reviewers `usd` covers; at `0` there is no figure, not a free review), `unpriced` (the prompted reviewers with no figure), `partial`, and `billingUnknown`, the adapters of prompted reviewers whose `billing` could be a plan or an API key and is not set in `review.billing`. A reused review has none of these, since it ran no model; see [What a review costs](/reference/configuration/#what-a-review-costs). `durationMs` says, in milliseconds, how long the review ran, and on each entry of `reviewers` how long that reviewer ran: its own adapter's launch and its review, retry included, but not the wait while the other reviewers' adapters started one after another, which only the review's `durationMs` counts; a fallback's entry has its own. A reused review has no `durationMs`, since it ran nothing in this check. `slopcop review show --format json` prints the latest review again from the reviewer logs, with a top-level [`reviewOverride`](/reference/cli/#slopcop-review-show) when `slopcop override` accepted it; `approved` stays `false` there |
| `reviewSkipped` | present when the local review did not run, and why: `noReviewers` (no mode set and no reviewers configured), `ci` (no mode set in a CI job), `staticMode` (static mode chosen by flag or config), `repositoryInactive` (the check was refused as `repository_disabled` or `active_repository_limit_reached` before the review started), or `onlyExcluded` (every changed file is excluded from checks, so there was nothing to review). A static-only `clean` is not a reviewed change |
| `approved` | whether the checked tree got push approval; always present |
| `setup` | present when the service has something to say about your setup: a list of `code` (`no_reviewers` or `pull_request_checks_off`) and `message`. The same messages are printed on stderr as `Setup:` lines in every format. They appear on a member's first few checks in a workspace and never change the status or the exit code |
| `advisoryFindings` | present when the change has new findings below the push level: how many, counting `summary.omittedFindings`; under `--certainty all` those can include less certain findings, which a pull request check does not fail on, so the count can run high. They do not keep `approved` from being `true`, but a [pull request check fails on them](/checks/exit-codes/#the-push-gate-and-pull-request-checks). In `sarif`, `properties["slopcop.advisoryFindings"]` on the first run |
| `repositoryFailOn` | present when the checked tree or its base sets `[check] fail_on`: `config`, `level` (the checked tree's, absent when the change removed it), `baseLevel` (the base's, absent when it sets none), `changed` (`true` when the change set, removed or altered it) and `applied` (`true` when it decided the status; the CLI sends the threshold itself, so this is absent from its checks). In `sarif`, `properties["slopcop.repositoryFailOn"]`; in `human`, a `Threshold:` line. See [The repository's threshold](/checks/exit-codes/#the-repositorys-threshold) |
| `status` | merged result: `clean`, `findings`, `incomplete`, `pending`, `failed`, or `skipped` (the static check did not run: see `code`). It is `findings` whenever the change has new findings, whatever `--fail-on` is; `--fail-on` decides only the exit code |
| `baseCommit` | the commit the patch was applied to |
| `certainty` | `all` when the check ran with `--certainty all`; absent for `definite`. `slopcop comment` reads it, and `summary.failOn`, so it comments what the check listed |
| `workspace` | the id of the workspace the check ran in, when `--workspace`, `$SLOPCOP_WORKSPACE` or a mapping chose it; absent for the login's own. `slopcop comment` asks in it |
| `service` | the URL of the service the check ran against, without any credentials in it. `slopcop comment` asks it when this machine stores a login for it and `$SLOPCOP_TOKEN` is unset, and neither `--service` nor `$SLOPCOP_SERVICE` names one |
| `summary` | `newFindings`, `existingFindings`, `omittedFindings`, `lessCertainFindings`, `incompletePolicies`, `incompletePolicyIds`, `inconclusive`, `remappedIgnores`, and `reviewFindings` when a review ran, which counts `review.findings` (the static counts never include them); `lessCertainFindings` counts the new `possible` and `heuristic` findings left out because `--certainty` was not `all`, is `0` under `--certainty all`, and is absent only when an older service did not send it; and, when the check met a `slopcop: ignore` comment, `inlineSuppressed` and `directiveWarnings` |
| `findings` | each new finding with its `id`, `new`, `policyId`, `severity`, `certainty`, `path`, `startLine` and `endLine`, and `title`, the rule's sentence. `startColumn` and `endColumn` are the analyzer's span when it gave one: 1-based, with `endColumn` the column just past it on `endLine`. `message` is what the analyzer observed beyond the title, such as a score and its threshold or the protocol step a typestate rule found broken: one line of at most 500 characters, absent when it would repeat the title. `previouslyIgnored` is the id of an ignored finding it matches, and a finding with it is listed even when it is not new; `suggestedWord` is a misspelled-identifier finding's flagged word. `commentKey` names the finding across checks, where `id` is new in each: `slopcop comment` and the SlopCop GitHub App mark the finding's pull request comment with it, so a later check does not comment it again. A possible credential carries no columns or message |
| `incomplete` | rules that did not complete, each with `policyId`, `reason`, `detail` when the service sent one, `diagnostic` (`message`, and `line` and `column` when known) for a repository rule file that did not load, compile or run, and `scope: "run"` when the whole analyzer run shared the cause; at most fifty |
| `runFailures` | present when an analyzer run as a whole failed: each cause once, with `reason`, `detail`, and `policies`, the number of rules it left incomplete |
| `incompleteUnlisted` | present when the service cut `incomplete`: how many of `summary.incompletePolicies` it does not name |
| `incompleteReasons` | present when a rule did not complete: the named rules grouped by `reason` and `detail`, each with a `policies` count, most common first |
| `inconclusive` | rules that ran but could not prove completeness, each with `policyId`, `reason`, `detail` when sent, `reasons` (the analyzer's reason codes read from `detail`) when it names any, `declaredReasons` (at most four single lines, what the rule's author wrote about why the rule stops without a verdict here) when `reasons` has `declared_inconclusive` and the service sent them, `files` (the repository paths the check concerns) when the analyzer named them all, `elsewhere` |
| `inconclusiveReasons` | present when a named inconclusive rule gave a reason code: the codes, most common first, each with `reason`, `meaning` (plain words, when the CLI knows the code) and `checks` (how many named rules gave it) |
| `inconclusiveUnlisted` | present when the service cut `inconclusive`: how many of `summary.inconclusive` it does not name |
| `changeCovered` | `true` only when some rules were inconclusive, every one concerns only files the change does not write, every other rule completed in full, and no changed file was omitted or excluded: the inconclusive verdicts say nothing about the change itself. Absent otherwise |
| `inlineSuppressed` | present when a [`slopcop: ignore` comment](/checks/false-positives/#ignore-in-the-code) ignored a finding: each one with the fields of a finding except `id`, and `directive` with the comment's `line`, `blanket`, `policies` and `reason`; at most 300 |
| `directiveWarnings` | present when a `slopcop: ignore` comment ignored nothing: each with `kind` (`unused`, `missing_reason`, `malformed`), `path`, `line`, `policies`, `detail` for a malformed one, and `new`; at most 300 |
| `failure` | present when the analysis as a whole did not complete |
| `repositoryAdded` | `true` when this check carried an approved add and the service added the repository to the workspace |
| `addedToWorkspace` | with `repositoryAdded`: `id` and `name` of the workspace the repository was added to, `source` (`flag`, `env`, `mapping` or `login`) saying how it was chosen, and `change`, how a person checks it in another workspace instead |
| `pullRequestChecksTurnedOn` | present when this check turned on the repository's [pull request checks](/checks/pull-requests/#the-first-check), as the workspace's default does at an owner's or manager's first check of it: `workspaceId`, `workspaceName`, `repository`, and `turnOff`, how to turn them off and how to stop the default. A check says it once per repository |
| `reusedFrom` | `name` and `startedAt` of the workspace member whose identical check answered this one, when another member started it; not charged again |
| `emptyChange` | `true` when the patch was empty |
| `omittedFiles` | files omitted from both upload and local review by the size filter or because `.bifrostignore` or `[check] exclude` keeps them out of checks, each with `path`, `bytes` (the larger base/current size), and `reason` (`large-json`, `large-binary` or `excluded`); their contents were not analyzed, except that an excluded file `[review] non_code`, `[review] include` or `--include` had the local review read has `reviewed: true` (no hosted rule checked it). An excluded file also has `scope`: `non-code`, `review-only` or `ignored` (see [The three scopes](/checks/false-positives/#the-three-scopes)) |
| `binaryFiles` | changed files Git treats as binary that stayed in scope, each with `path`, `bytes`, `format` when a parser decoded the image and found nothing after its end, in the new version and any version it replaces (`png` or `jpeg`), `verified`, and `deleted` for a file the change removes; a file with `verified: false` has not been fully reviewed. SARIF carries it as `slopcop.binaryFiles` |
| `skillUpdated` | present when this run installed or updated an [agent skill](/agents/skill/): each entry's `dir`, `from` (absent for a skill new in this release), `to`, `changed`, and `backup` |
| `repositorySize` | the service's measure of the check's checkout, as it sent it: `files`, `bytes`, `maxFiles`, `maxBytes`, `excludedFiles`, `excludedBytes`, and `nearLimit`; absent from an older service |
| `sizeBreakdown` | present when `repositorySize.nearLimit` is true: the base tree measured locally, with `base`, `files`, `bytes`, `excludedFiles`, `excludedBytes` (what `.bifrostignore` and `[check] exclude` already leave out), `rankedBy` (`bytes` or `files`), `largest` (at most five paths, each with `path`, `directory`, `files`, `bytes` and the `[check] exclude` `pattern` that leaves it out), the config's current `exclude` list and `hasCheck`, and `configError` when `.slopcop/config.toml` does not parse |
| `largeFiles` | present when a source file (a language the analyzer reads; no minified bundles or data) of the checked tree is at least `near` (768 KiB) of the `limit` (1 MiB) at which checks cover a file only in part, measured locally after what `.bifrostignore` and `[check] exclude` leave out: `files` (at most ten, the ones the change touches first, each with `path`, `bytes`, `changed` and `over`), and the counts `total`, `changed` and `over`. The `ai`, pending, skipped and failed reports carry it too. SARIF carries it as `slopcop.largeFiles` |
| `changes` | the workspace's [plan](/account/credits/), as the service sent it: `plan` (`free`, `solo`, `team`, `scale`, `business` or `enterprise`), `status` (`active`, `trialing`, `free_month` or `paused`), the month's `periodStartedAt` and `periodEndsAt` (when the next month's changes arrive), `changesIncluded`, `changesUsed` and `changesLeft` (a small change counts `0.5`; `changesIncluded` and `changesLeft` are absent for a plan with no fixed number), `credits` and `creditsSpendable` (change credits held, and those the spend cap lets it spend now), `low` (less than a fifth left, credits included), `runOut` (nothing left to pay for a new change), `planUrl`, and, when they apply, `nextPlan` and `nextPlanFrom` (a move to a smaller plan waiting for the month to end) and `endsAtPeriodEnd`. Absent from a service that does not price by change, and when it could not be read |
| `credits` | what funds the workspace's next checks, from a service that prices by check rather than by change: `freeChecksLeft` and `freeChecksPerPeriod` in the current `period` (`day` or `month`, next at `resetsAt`), `availableCredits`, `checkPriceCredits`, `checksLeft`, `low`, and `topUpUrl`. slopcop.com sends `changes` instead |
| `health` | present when the repository's [code health](/checks/read-a-report/#code-health) is in its `watch` or `refactor` band, or the change edits one of its top ten refactor hotspots: `repository`, `state`, `bands` (`watchPct`, `refactorPct`), `stateBasis` (`relative`, `absolute` or `both`: whether the baseline, the fixed floor or both put it in its band), `floor` (`band`, `complexityPerFile`, `watchAt`, `refactorAt`), `metrics` (those in the `watch` or `refactor` band, each with `key`, `latest`, `baseline`, `changePct` and `band`), `touchedHotspots` (each with `rank` from 1, `path`, `churn`, `dependents`, `functionsOverThreshold`, `complexityOverThreshold` and `score`), and `message`, the sentence `human` prints on stderr. Absent when the lookup failed, took over three seconds, or was still running half a second after the check had its result, with `SLOPCOP_NO_HEALTH_NOTICE` set, and in failed, pending, skipped and `ai` reports. It never changes the status or exit code |
| `orgRules` | present when the check ran shared rules from the owner's [`.slopcop` repository](/checks/repository-rules/#share-rules-across-an-organization): `repository`, the `commit` they were read at, and each rule file's path in `files` |

Failure, pending, skipped, and AI-only JSON also include `approved` and any
`omittedFiles`. If the size filter omits every changed file, the result is `skipped`
with no approval or analysis. If `.bifrostignore` or `[check] exclude` keeps every
changed file out of checks, the result is `skipped` with `code:
all_files_excluded`, `emptyChange: true`, `reviewSkipped: onlyExcluded` (in a mode
with a review) and `exclusions` with `onlyExcluded: true`, `excludedFiles` counting
the files and `config` naming where the exclusions came from (`.slopcop/config.toml`,
`.bifrostignore`, or both). Nothing was sent or reviewed, it exits `0`, and
`approved` is `true`, since nothing in the change is in scope. When `[review]`
has the reviewers read some of those files, the change is not skipped: the
static check is sent with a patch that holds none of them, and the review
runs. The first SARIF run has `slopcop.approved` in its
properties; `slopcop.omittedFiles` lists omissions on each run. A local review's
`tree` identifies the complete snapshot, while optional `diffTree` identifies
the filtered scope actually reviewed.

A failed check prints `{"status": "failed", "code": …, "message": …,
"remedy": …, "retryable": …}`, plus `installUrl` or `topUpUrl` when the service
sent one, `retryAfterSeconds` when the service named how long to wait before
retrying (as it does for `rate_limited`; SARIF carries it as
`slopcop.retryAfterSeconds`), and `sizeBreakdown` for `repository_too_large`. A check still running at `--timeout` prints `{"status": "pending",
"retryAfter": 5, "message": …, "remedy": …}`. `--if-enabled` with a disabled
repository prints `{"status": "skipped", "code": "repository_not_enabled",
"state": …, "repository": …, "message": …}` and exits `0`, because it sent
nothing. A check in a workspace with no checks left prints `{"status":
"skipped", "code": "no_checks_left", "state": "out-of-checks", "repository": …,
"message": …, "remedy": …}`, plus `topUpUrl` when the service sent one, the
workspace's `changes` when its plan has run out or is paused, and the
`review` beside it in `both` mode;
`status` is `findings`, with `"staticStatus": "skipped"`, when the review found
something. See [Exit codes](/checks/exit-codes/#a-workspace-with-no-checks-left).

[Read a report](/checks/read-a-report/) explains what each field claims.

## sarif

```console
slopcop check --format sarif > slopcop.sarif
```

A SARIF 2.1.0 log with a second run, `slopcop-review`, containing
one result per reviewer finding and failures as notifications. Each review
result's `ruleId` is the reviewer, its `level` follows the priority (`error`
for `P0` and `P1`, `note` for `P3`, otherwise `warning`), its
`properties["slopcop.priority"]` is the priority,
`properties["slopcop.findingId"]` is its `rv-` id, and it has a location when
the reviewer named one. A finding several reviewers raised is one result under
the first reviewer's `ruleId`, with `properties["slopcop.reviewers"]` naming
them all. A reviewer finding left out because it matches an
overridden finding is a result with an `external` suppression and the
override's id in `properties["slopcop.overrideId"]`.
Each static result's `message.text` is the finding's title, then its
`message` on a second line when it has one, and its region carries
`startColumn` and `endColumn` when the service sent the span.
The static results carry `baselineState` `new` and the finding id
in `properties["slopcop.findingId"]`, and the id of an ignored finding it
matches in `properties["slopcop.previouslyIgnored"]`, counted in the run's
`slopcop.remappedIgnores`. Each incomplete rule is a `warning` notification
with `slopcop.reason` and, when sent, `slopcop.detail`; a repository rule
file that did not load also has `slopcop.ruleMessage`, and `slopcop.ruleLine`
and `slopcop.ruleColumn` when known, with the message in its text; when the service cut
the list, one more `warning` notification counts the rest in
`slopcop.unlisted`, and the run carries `slopcop.incompleteUnlisted` and
`slopcop.incompleteReasons`. Each run failure is a `warning` notification with
`slopcop.runFailure`, `slopcop.reason`, `slopcop.detail`, and
`slopcop.policies`, and the run carries `slopcop.runFailures`. Inconclusive rules appear as `note`
notifications with `slopcop.inconclusive`, `slopcop.elsewhere`, and, when sent,
`slopcop.detail`, `slopcop.reasons` and `slopcop.declaredReasons` properties (the message text repeats the declared reasons), and one location per file the check concerns
when the service named them, and the run carries `slopcop.inconclusiveUnlisted`
when that list was cut;
a finding a `slopcop: ignore` comment ignored is a result with an `inSource`
suppression whose `justification` is the comment's reason, and each comment
that ignored nothing is a `warning` notification with
`slopcop.directiveWarning`; the run counts both in `slopcop.inlineSuppressed`
and `slopcop.directiveWarnings`;
an empty change sets `properties["slopcop.emptyChange"]`; a skill update sits in
`properties["slopcop.skillUpdated"]`. The first run's
`properties["slopcop.approved"]` says whether the checked tree got push
approval.

The static run's `slopcop.status` names the result the same way: `findings`
whenever the change has new findings, even when `--fail-on` lets the check exit
`0`.

A failed check prints a run with `slopcop.status` `failed`, whose invocation is
unsuccessful and carries an `error` notification whose descriptor id is the
code. A pending check prints a run with `slopcop.status` `pending`; a skipped
one prints `skipped` with a `note` notification. One skipped because every
changed file is excluded also sets `slopcop.onlyExcluded` and
`slopcop.exclusions`, and one skipped because the workspace has no checks left
sets `slopcop.topUpUrl` when the service sent it.

SARIF is what GitHub code scanning and most CI annotators read; see
[Run checks in CI](/checks/ci/).

## Account commands

`whoami`, `status`, `workspace list`, and `repo list` take `--format human|json`,
as do `workspace use` and `repo enable|disable` for their answer. See the
[CLI reference](/reference/cli/).
