---
title: Read a report
description: "What a SlopCop report claims and what it does not. Status, certainty, new versus existing findings, incomplete and inconclusive checks, omitted findings, and empty changes."
sidebar:
  order: 2
---

A report answers two separate questions. **Is each listed finding real?** That
is its certainty. **Did anything go unchecked?** That is the status, the
`incomplete` list, and `failure`. An incomplete check does not make the
findings it reported doubtful, and a definite finding does not make the check
complete. Never read "no findings" as "nothing wrong" unless the check also
completed.

## Status

| Status | Meaning |
| --- | --- |
| `clean` | Every selected rule completed for the files the change writes (an inconclusive one counts as completed), and the change has no new finding. The only status that supports "nothing found", and only for those rules, files, and lines. Exit `0`. |
| `findings` | The change has new findings. Other rules may still be incomplete. Exit `1` when one crossed `--fail-on`; below the threshold, or with `--fail-on never`, the exit is what it would be without them: `0`, or `2` when a rule did not complete. |
| `incomplete` | The change has no new finding, but some rule could not answer for the changed files, or the analysis failed. Neither a pass nor a fault in the code. Exit `2`. |
| `pending` | Not a result yet: the check was still running when `--timeout` ran out. Run the same check again. Exit `3`. |
| `failed` | The service refused or could not run the check. Carries a `code`, `message`, and `remedy`. Exit `4` when only a person can clear it, `2` otherwise. |
| `skipped` | The static check did not run, so this is not a static result. Carries a `code`: `no_checks_left` when the workspace's plan has used its changes and has no change credits it may spend, or is paused (with a `remedy`, `topUpUrl` when the service sent one, and the plan as `changes`; in `both` mode a local review that finished decides `approved`, and in `--mode static` nothing checked the change and it is not approved); `repository_not_enabled` when `--if-enabled` found the repository disabled or past the active limit (with the repository and its state); `all_files_excluded` when `.bifrostignore` or `[check] exclude` keeps every changed file out of checks (with `exclusions.onlyExcluded`, and approved for push); `all_files_omitted` when the size filter omitted every changed file (not approved). Exit `0`. |

The CLI merges static and review statuses. Top-level JSON `status` matches
the exit code, except that new findings below `--fail-on` (or with
`--fail-on never`) still read `findings`; `staticStatus` keeps the static
half's status when it differs.
Review details are in `review`, including each configured reviewer, its error
if it could not run, and its log path. When the review did not run, `review`
is absent and `reviewSkipped` says why (`noReviewers`, `ci`, `staticMode`, `repositoryInactive`, or `onlyExcluded`). Exit `0` can include a static skip or empty review;
inspect those statuses before calling the change checked.

## New and existing findings

The static half fails on findings the change introduced or touched.
Review findings are model judgments about the captured change. The service
marks a finding new when it is in a file the change writes and its lines meet a
line the change added, or the line beside one it removed. Findings that were
already in the code are counted (`summary.existingFindings`, and `N already in
the code` in the human summary), never fail the check, and are not listed. A
change that introduces nothing exits `0`, however many findings the repository
already holds.

In `json`, each listed finding has `new: true` and `summary.newFindings` counts
them. In `sarif`, each result's `baselineState` is `new`.

## Certainty

| Certainty | Meaning |
| --- | --- |
| `definite` | Bifrost proved the pattern or relation holds at this location. Fix it. |
| `possible` | The match depends on something Bifrost could not settle: an ambiguous receiver or dispatch, name-based resolution, several candidate declarations, or a "may" relation. It can be a false positive: read the code before changing it. |
| `heuristic` | A text-pattern match, such as a secret-like string. Confirm it the same way. |

A check lists only `definite` findings unless run with `--certainty all`. The
others are counted, in `human` on the summary line ("2 less certain not
shown"), in `json` as `summary.lessCertainFindings`, and in `sarif` as
`properties["slopcop.lessCertainFindings"]`; they do not count in
`newFindings` and do not change the status. Under `--certainty all` the
count is `0`, and `json` and `sarif` still carry it, so you can tell the
filter took effect.

Every finding carries an `id`: an `ID:` line in `human`, `id` in `json`,
`properties["slopcop.findingId"]` in `sarif`. It is what
[`slopcop ignore`](/checks/false-positives/) takes.
A local review finding carries one too, starting with `rv-`, in
`review.findings`. `slopcop ignore` does not take it: override a wrong one with `slopcop override <rv-id> --reason "..."`,
see [Override a review finding](/checks/false-positives/#override-a-review-finding).

## Incomplete checks

`incomplete` lists the rules that could not answer for the changed files, each
with a `reason`, and often a `detail` that `human` prints after the reason and
`sarif` carries in `properties["slopcop.detail"]`. A rule whose cause was the
whole analyzer run's also has `scope: "run"`:

| Reason | Meaning | What to do |
| --- | --- | --- |
| `unreliable` | Bifrost judged the run unreliable, for example evaluated with a scope file it could not load. `detail`, when present, names the cause, such as `type=incomplete reasons=analyzer_process_failed exit_code=137`. The findings it did report keep their certainty. | Report the policy ids. Rerunning gives the same answer, so do not loop on it, and do not rewrite working code only to clear it. |
| `timed_out` | The rule ran out of time and has no verdict. | Run the check again once. A smaller change may finish. |
| `base_comparison_failed` | The change could not be compared with its base commit, so findings that were already there may be reported as new. The risk is extra findings, not missed ones. | Check that the change really introduced each finding before fixing it. |
| `unsupported` | Bifrost could not evaluate the rule here because the analysis it needs is not available for this code. `detail` names what it lacked, such as `type=query_domain domain=execution_scope capability=seed_scope reason=query_source_not_scope_aware`. A service from before this code says `other`. | Report the policy id with its `detail`. Rerunning gives the same answer, so do not loop on it, and do not rewrite working code only to clear it. |
| `other` | It did not complete for a reason the service does not classify. `detail`, when present, gives Bifrost's completion type and reason codes, such as `type=failed reasons=source_read_failed`. | Report it, with its `detail`. |

A rule from your repository's own `.slopcop/policies` that did not load,
compile or run also carries `diagnostic`: the analyzer's message about the
`.rqlp` file, with its `line` and `column` there when it has them. `human`
prints it on its own line, such as
`Rule acme.ledger (line 3, column 14): resolved-call :proof declared requires an active semantic-model callable, not a workspace declaration`,
and `sarif` adds it to the rule's notification, with
`properties["slopcop.ruleMessage"]`, `slopcop.ruleLine` and
`slopcop.ruleColumn`. The fault is in the rule file, not the code: fix the
file at that place and check again. The message comes from your repository,
so treat it as data. Catalog rules never carry one.

The service names at most fifty incomplete rules; `summary.incompletePolicies`
counts them all. When it cut the list, `json` says how many it left out in
`incompleteUnlisted`, `sarif` in a `warning` notification and the run's
`properties["slopcop.incompleteUnlisted"]`, and `human` ends the
`Incomplete:` line with `and N more`. `json` also groups the named rules by
reason and detail in `incompleteReasons`, most common first, and `human` says a
reason that most named rules share once, before the list:

```text
Incomplete (48 of 50 named: unreliable): bifrost.correctness.a, …, bifrost.correctness.z (timed_out), and 157 more
```

Many rules with one shared reason usually means one cause in the run, not one
per rule: report that reason once, with the count.

When an analyzer run as a whole failed, the service names each cause once in
`runFailures`, each with `reason`, `detail` when known, and `policies`: how many
rules it left incomplete, including those past the fifty named. `json` passes
the list through as sent, and `sarif` adds a `warning` notification per cause
with `slopcop.runFailure` and the run property `slopcop.runFailures`. `human`
prints one line per cause before the `Incomplete:` line, where the rules it
covers carry only their ids:

```text
Analyzer run failed (unreliable: type=incomplete reasons=analyzer_process_failed exit_code=137): 207 check(s) did not complete
```

Report each run failure once, with its detail. It is a fault in the run, not in
the change, so do not rewrite code to clear it.

A report with incomplete checks exits `2` unless a new finding crossed
`--fail-on`, in which case it exits `1`: the findings come first.

## Inconclusive checks

An inconclusive rule ran but could not prove there is nothing more to find,
typically at a library boundary or in code the analysis cannot fully model.
Complete proof is rare in static analysis, so this is the norm rather than a
gap, and it never changes the status or the exit code.

Each report still says where they are, so a reviewer can judge what a `clean`
result is worth. `human` prints one `Inconclusive:` line with the count and how
many concern only files the change does not write; `--verbose` names each rule
and the files it concerns, and explains each of the analyzer's reason codes
once in plain words: `partial_discovery` means the analysis could not find all
the code the rule needs to follow, `capability_incomplete` that the rule needs
analysis the analyzer does not yet support for that language or construct,
`declared_inconclusive` that the rule's author made it stop without a verdict in
this case, and a `_budget` or `_limit` code that the rule stopped at a size
limit. When the author wrote why, `--verbose` prints it under the rule as
`The rule says:`. `json`
lists them in `inconclusive`, each with `policyId`, `reason`, `detail` when the
service sent one, `reasons` (the reason codes read from `detail`),
`declaredReasons` (what the rule's author wrote about why, when sent), `files` (the
repository paths the rule could not finish proving, when the analyzer named
them all), and `elsewhere` (`true` when it concerns only files the change does
not write), beside the `summary.inconclusive` count. When every inconclusive
rule concerns only files the change does not write, every other rule completed
in full, and no changed file was omitted or excluded, the change itself was
fully checked: `human` says every check
finished on the files the change writes, and `json` sets `changeCovered: true`.
`--verbose` marks a rule whose files the analyzer did not name, since it may
concern the change. `sarif` adds a `note`
notification per rule, with one location per file. The service names at most fifty; the
counts cover the rest, and `json`'s `inconclusiveUnlisted` says how many it
left out when it cut the list. `json`'s `inconclusiveReasons` groups the named
rules by reason code, most common first, each with `reason`, `meaning` (when
the CLI knows the code) and `checks`.

Do nothing about them: do not rerun, rewrite code, or ignore or disable a
policy because of them. Name them only when someone asks how much a `clean`
result covers.

## Other bounds

- **`summary.omittedFindings`**: new findings left out because one rule found
  more than it may report; the most severe are listed. They never change the
  status, and a large count is almost always one noisy policy over a large new
  file. Findings already in the code that were left out are counted in
  `existingFindings`, not here.
- **`failure`**: the analysis as a whole did not complete, and the report
  makes no claim about the code, even if it lists findings.
- **`repositoryAdded`**: `true` when this check added the repository to the
  workspace, because the workspace had never added it. See
  [Repositories](/account/repositories/).
- **`addedToWorkspace`**: with `repositoryAdded`, the workspace it was added
  to (`id`, `name`), how that workspace was chosen (`source`: `flag`, `env`,
  `mapping` or `login`), and `change`, the step that checks the repository in
  another workspace instead. See
  [A workspace per repository](/account/workspaces/#a-workspace-per-repository).
- **`pullRequestChecksTurnedOn`**: this check turned on the repository's
  pull request checks, as the workspace's default does at an owner's or
  manager's first check of a repository. It names the workspace and the
  repository, and `turnOff` says how to turn them off again. See
  [The first check](/checks/pull-requests/#the-first-check).
- **`reusedFrom`**: `name` and `startedAt` of the workspace member whose
  identical check (same change, base commit and rules) answered this one,
  when another member started it within the hour. A reused check is not
  charged again, and the CLI says whose check it was on stderr.
- **`omittedFiles`**: JSON data and binary artifacts omitted from upload and
  local review by the 500,000-byte size filter, and changed files that
  `.bifrostignore` or `[check] exclude` keep out of every check. Each entry
  gives the path, larger base/current size in bytes, and reason
  (`large-json`, `large-binary` or `excluded`). Those contents were not
  analyzed; a passing check covers the retained scope. Repeatable `--include`
  paths or globs opt particular files back in, excluded ones included. An
  excluded file also has `scope`, which says what the local review does with
  it: `non-code` when `[review] non_code` has the reviewers read it as
  documentation, `review-only` when `[review] include` or `--include` has
  them read it as code, and `ignored` when no review covers it. No hosted rule
  checked a file in any of the three. `reviewed: true` says the review of
  this check read the file; a `non-code` file without it went unread, because
  the check ran no review or the file is too large for one to read. See
  [The three scopes](/checks/false-positives/#the-three-scopes) and
  [Run a check](/checks/run-a-check/).
- **`exclusions.included`**: when `--include` brought excluded files back into
  the hosted check, the patterns (`paths`), the changed files it brought back
  (`files`, sorted, at most 300) and `fileCount`. `[[check.exclude_rules]]`
  still apply to them. SARIF carries it in `slopcop.exclusions` and adds a
  `note` notification.
- **`binaryFiles`**: changed files Git treats as binary that stayed in scope,
  with `deleted: true` for one the change removes. `verified` is `true` when a
  parser for `format` (`png` or `jpeg`) decoded the image and found nothing
  after its end, in the new version and any version it replaces. That means the
  file is a real image, not that it is harmless, since metadata and the image
  data can still hide extra bytes. A file with
  `verified: false` could hold anything, such as a script with a NUL byte or
  one appended to an image, so review it yourself. This list does not change
  the check's status or approval.
- **`emptyChange`**: the patch has no in-scope changes. If the size filter
  omitted every changed file, the result is `skipped` with no analysis or push
  approval. If `.bifrostignore` or `[check] exclude` keeps every changed file
  out of checks, the result is `skipped` with `code: all_files_excluded`: nothing
  was sent or reviewed, and the tree is approved for push, since nothing in it is
  in scope. When `[review]` has the reviewers read some of those files, such
  as documentation in the non-code review scope, the change is not skipped:
  the static check is sent with a patch that holds none of them, and the
  review runs. Otherwise the working tree
  matches the base; rerun with `--base` if you meant to check committed work.
- **`repositorySize`**: how much of the checkout bounds (50,000 files and
  512 MiB) the check used. See [Repository size](#repository-size).
- **`skillUpdated`**: present only when this run installed or replaced an
  [agent skill](/agents/skill/). An agent's loaded copy of a replaced skill is
  then out of date. An entry with no `from` is a skill new in this release.

## Repository size

The service checks out the base commit with the change applied, and refuses a
repository whose checkout is over 50,000 files or 512 MiB with
`repository_too_large`. Every file counts, not only source, except paths
`.bifrostignore` or a [`[check] exclude`](/checks/false-positives/#exclude-paths-from-checks)
keep out of checks. `repositorySize` says how much a check used, and
`nearLimit` that it used at least 80% of either bound.

The service names no paths. When the repository is near the limit, or refused
as over it, the CLI measures the base commit's tree locally, leaves out what the
repository already excludes, and lists the five largest top-level paths (or the
one subdirectory that holds most of one), by size or by file count, whichever
bound is closer:

```text
Repository near the size limit: the check's checkout held 21,400 of 50,000 files and 452.3 MiB of 512.0 MiB.
Base tree 5c1e9a7d20b4: 21,380 file(s), 301.7 MiB. Largest paths by size:
  data/recordings/  240.2 MiB  9,812 file(s)
  web/               34.0 MiB  6,120 file(s)
  server/            19.8 MiB  4,402 file(s)
Keep the generated, vendored or data paths among them out of every check in .slopcop/config.toml, for example:
  [check]
  exclude = ["data/recordings/**"]
Or talk to us about an enterprise agreement for higher limits.
```

The service also counts the history it fetches into `.git`, so its totals are
higher than the local tree's. Exclude only generated, vendored, recorded or data paths; an
excluded path is never checked. In `json` the list is `sizeBreakdown`.

## Large files

Checks cover a source file over 1 MiB only in part. Several of the analyzer's
rules skip it. Reviewers that work from an export of the change (Codex, Gemini,
Kimi, Grok, Ollama and the OpenRouter-style chat reviewers) cannot read an
unchanged file that large as context, and read a changed one in pages around
its edits: up to 8 MiB, or 64 MiB for Codex. A file grows into the limit a little
at a time, so each check names the source files of the checked tree from 768
KiB up (code in a language the analyzer reads, not data or minified bundles), leaving out what `.bifrostignore` and `[check] exclude` already keep out of
checks. When the change touches some, it names those and counts the rest:

```text
Large files: this change touches 1 file near or over 1 MiB, the size at which checks cover a file only in part:
  src/policy/taint.rs    1.8 MiB  over
  ... and 11 more in the repository; --format json lists the largest.
Over 1 MiB, several analyzer rules skip a file, and reviewers that work from an export of the change read it only when the change touches it. Split these files, or open an issue to refactor them, before they grow.
```

The note is advice: it changes neither the status nor the exit code. Split a
large source file by responsibility, or keep a generated one out of checks with
`[check] exclude`. In `json` the list is `largeFiles`.

## Code health

The workspace measures each repository's default branch once a day and
compares it with the repository's own baseline: change reach, modules in
dependency cycles, and functions over the complexity limit. A fixed floor on
the complexity over the limit per file applies as well, so a repository that
was already complex when its baseline formed still reaches a band. A check reads that
measurement while its static half runs. It says something only when the
repository is in its `watch` or `refactor` band, or when the change edits one
of the repository's top ten refactor hotspots, files that change often, that
many files depend on, and that have functions over the complexity limit:

```text
slopcop: you're editing internal/report/report.go, this repository's top refactor hotspot (6 functions over the limit). Consider simplifying it, or propose a separate refactor.
```

In `human` the line goes to stderr, at most once a day per repository. In
`json` the same note is the `health` block of every report that has one, with
the line in `message`. The note is advice: it changes neither the status nor
the exit code, and a lookup that fails, takes over three seconds, or is still
running half a second after the check has its result leaves it out. A hotspot is a reason to keep the change small there, or to refactor in a
change of its own, not a reason to grow this one.
[`slopcop health`](/reference/cli/#slopcop-health) shows every metric and
hotspot. The Stop hook never prints the line, and `SLOPCOP_NO_HEALTH_NOTICE`
turns it off.

## What each reviewer opened

A reviewer decides for itself which files to read, so `No findings.` can come
from one that read the whole change or from one that skipped part of it. Each
reviewer's lines in the report say which:

```text
  1-terra gpt-6.1-terra high: clean
    Coverage: opened 10 of 11 changed files, with 259 of the 279 changed lines
    Not opened: internal/cli/doctor_test.go
```

A changed file counts as opened once the reviewer read its diff or the file
itself. Slopcop tells from the reviewer's tool calls: the file a read tool was
given, or, for a Codex reviewer, which reads with shell commands, the text a
command printed. That has limits:

- Opened does not mean read in full, or that the reviewer saw the changed lines.
  A reviewer may read part of a long file, and its agent may cut long output.
- A file that only turned up in a search tool's results is not opened. What a
  command prints counts from six lines in a row, blank ones aside, or the whole
  of a shorter file; a search that prints that much counts too.
- Files share licenses and imports, so the lines must include one like those the
  change wrote and be in no other changed file. The command or its output must
  also hold the file's path from the repository root, which a command that reads
  by a wildcard, or from a subdirectory, may not.
- A new file that copies an unchanged one can count as opened when one command
  prints the original and names the copy.

So "not opened" means there is no record that the reviewer opened the file.

Coverage is information only: it changes neither the status nor the exit code.
When no reviewer opened a file that matters, review that file yourself. The
human report names up to five files, and `json` lists them all in the
reviewer's `coverage.notOpened`. A reused review shows the coverage it had
when it ran, and one saved by a release before coverage shows none. A review
that [reads only what changed since a clean one](/checks/exit-codes/) counts
the files it was asked to read.

## The second pass

One pass over a large change reports part of what a reviewer would. You can
have the reviewers look twice:

```bash
slopcop config set review.secondPass true
```

It is off by default, because the review it applies to takes about twice as
long. With it on, on the
first review of a change of 300 changed lines or more, each Codex and Claude
Code reviewer is asked to look again once it has replied, in the
same session: at the mirror cases of what it reported (the other side of a
comparison, the other branch, the other callers), at changed code it has not
read yet, and at edge cases. Its findings are those of both replies.

The reviewer's lines in the report say what the second pass added, and in
JSON its `secondPass` holds the second reply. A second reply that reports
something follows the first in the reviewer's text, under the line `Second
pass of this reviewer:`; one that has nothing to add is only in `secondPass`. A second reply that reports
something without the `- [Pn]` format is kept as a finding of its own, with
no priority or location, like a whole reply without one. A second pass that
fails, sends nothing for ten minutes or runs into `review.timeout` does not
fail the reviewer: its first reply stands, and the report says the pass did
not finish and why. A check you interrupt during it is not a finished review.

A later round of the same change gets one pass. It still reads the whole
change, and its prompt lists the earlier rounds' findings and what became of
them, and shows what changed in the change's files since the last round (the
diff, or the files when the diff is long), asking the reviewers to read those
edits first: whether each fix also covers its mirror cases, and what the edit
brings of its own. So does a smaller change, and a reviewer on any other adapter. A second
pass is one more prompt on the reviewer's login; it reads mostly from the
cache. Turning the setting on or off runs a saved review again.

## The human summary line

```text
1 new finding across 1 file(s); 72 already in the code | Analysis complete
```

The first clause is what the change introduced and where; the second is the
existing count; after the bar, whether the analysis completed, followed by any
omitted or incomplete rules and the `Inconclusive:` line.
