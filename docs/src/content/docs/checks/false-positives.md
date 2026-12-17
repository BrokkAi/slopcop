---
title: False positives
description: "Ignore one finding with slopcop ignore so later checks of the repository leave it out. What an ignore covers, who it applies to, and what it does not do."
sidebar:
  order: 5
---

Each finding a check reports carries an `id`. When a finding is a false
positive, ignore it:

```console
slopcop ignore 0f8fad5b-d9cb-469f-a165-70867728950e
```

Add `--reason "why it does not hold"` so a person who reads the ignore later
can tell a mistake to undo; `slopcop ignored` lists it. A service that does
not record reasons yet still ignores the finding, and the command says the
reason was not kept.

That finding is not reported again for this repository. Ignoring covers that
one finding, its rule plus its place in the code, in its repository for your
workspace; the rule keeps reporting everything else. Ignoring a finding twice
is fine.

## Ignore in the code

A finding can also be ignored with a comment next to the code, in the
language's own comment syntax:

```text
// slopcop: ignore[bifrost.security.sql-injection] -- the input is a constant
x = query(input)  // slopcop: ignore[bifrost.security.sql-injection]
// slopcop: ignore -- generated code, reviewed upstream
```

- A comment alone on its line covers the next line with code; one after code
  covers its own line.
- `[...]` lists the rules it ignores, by the finding's `policyId`, separated by
  commas. Without a list it ignores every finding on the line, and then it
  must give a reason after `--`, or it ignores nothing.
- Text after `--` is the reason; give one even when it is optional.

Use a comment when the code is right and a reviewer should see why: it shows
in the diff, moves with the line, and applies to everyone who checks the
repository. Use `slopcop ignore <id>` when the finding itself is wrong: it
holds for your workspace and leaves the code alone.

A comment never hides what it ignored. Every finding one ignored is still
listed, apart from the findings and without failing the check: in `human`
under *Ignored inline by slopcop: ignore*, in `json` under `inlineSuppressed`
with the comment's line and reason, and in `sarif` as a suppressed result.
A comment that ignores nothing is a warning, also never failing the check:
`unused` when it matches no finding (the rule or the line is wrong),
`missing_reason` for a list-less comment without a reason, and `malformed`
when it does not parse. Comments are read only in files where a check has a
finding, so a stale comment in a file without one is not reported.

## Read before you ignore

A `definite` finding is one Bifrost proved; it is rarely wrong. A `possible`
finding depends on something Bifrost could not settle, and a `heuristic` one is
a text match. Read the code before deciding either is a false positive, and
when it is, say so: the [Checks page](/account/web-app/#checks) of the web app
shows your workspace which rules its agents ignore most, which is how a noisy
rule gets fixed.

An agent following the skill does exactly this: it reads a `possible` or
`heuristic` finding, ignores it only when the code shows it is wrong, and tells
you.

## What an ignore is

- It applies in your workspace, for that repository. The same finding in
  another workspace is that workspace's, with its own id. That includes the
  workspace that checks the repository's
  [pull requests](/account/workspaces/#pull-request-checks-have-their-own-workspace),
  when it is not yours: `slopcop ignore` then warns that the pull request's
  check still reports the finding, and names the `-w` to check and ignore it
  there.
- It uses the same login and service URL as a check, and `-w`/`--workspace` to
  ignore in another workspace this once.
- It exits `0` with a one-line confirmation, and otherwise `2` with the
  service's message and remedy. `finding_not_found` means the id is unknown or
  comes from a check outside your workspace: use one a check printed.
- The [Stop hook](/agents/stop-hook/) does not hand an ignored finding back to
  the agent.

An ignore is tied to the finding's identity, which follows the code: an
unrelated edit elsewhere in the file keeps it, while changing the flagged code
itself gives a new finding that is reported again.

When the service recognises such a finding as one you ignored, by its rule,
file and place, the report says so instead of presenting it as new: a
`Matches ignored finding <old id> (code changed)` line in `human`,
`previouslyIgnored` in `json`, and `properties["slopcop.previouslyIgnored"]` in
`sarif`, with the count in `remappedIgnores`. The old ignore does not cover it;
if it is still a false positive, `slopcop ignore` its new id.

## Undo an ignore

Ignored the wrong finding? Unignore it:

```console
slopcop unignore 0f8fad5b-d9cb-469f-a165-70867728950e
```

Later checks of the repository report it again. The id can be the one it was
ignored from, or the same finding's id from any later check of the repository.
Unignoring a finding that is not ignored is fine. It takes `-w`/`--workspace`
and exits like `ignore`.

Lost the id? `slopcop ignored` lists the findings your workspace ignored in
this repository, newest first, with each one's id, location, rule, and when and
by whom it was ignored. It shows 25 at a time; pass `--page 2` for the next.

## Override a review finding

`slopcop ignore` is for static findings, which the service reports and keeps.
The local LLM review runs on your machine, so a wrong finding is overridden in
your clone, and the override is then
[shared with your workspace](#overrides-are-shared-with-the-workspace). If your
workspace turned on [review tracking](/account/privacy/#review-tracking), the
override, its reason and its category are also recorded with the check. Each finding carries
an id starting with `rv-`: `id` in `review.findings` in `json`, and beside each
finding under the review's count in `human`.

```console
slopcop override rv-3f9a1c0b7d2e --reason "the npm job needs goreleaser, so npm never publishes first" --category false-positive
```

`--category` says what kind of override it is, beside the reason, which it
never replaces:

| Category | When |
|---|---|
| `false-positive` | the finding is wrong |
| `defer` | the finding is real and put off, such as one outside the change's scope that you track in an issue |
| `wont-fix` | the finding is real and will not be fixed |

It is optional, and an override works the same without one; any other value is
refused. The slopcop skill tells agents to always give one. Overriding the same
finding again replaces its reason and its category.

Then check again. While the code and reviewers are unchanged, a review every
reviewer finished is [reused](/checks/exit-codes/), even after a new message to
your agent or a slopcop upgrade that keeps the review revision. The reviewers
don't run, and the review leaves the finding out, so it no longer fails the
check or holds back the push gate.

Reviewers word the same point differently from one review to the next, so a
finding override covers more than the exact text, in every later review of the
clone:

- Later reviews are shown the overridden findings about the files they review,
  with your reason, and told not to raise them again in any wording. Write the
  reason for them.
- A finding a reviewer reports anyway is left out when it repeats an overridden
  one at the same place (the same file, within 20 lines of the overridden
  one): the same text (`match: text`), or enough of the same words
  (`match: words`). A short finding, such as a title alone, is left out only
  when its text is the same. The same text far from the overridden lines is
  another instance and is reported.
- An override leaves out each reviewer's finding that repeats it. Several
  reviewers' findings shown as one are left out together when each repeats
  it, as reviewers that word a point alike do. A reviewer's finding in it
  that does not, one only loosely worded like it, may be another defect at
  the same lines: it stays, as a finding of its own with its own id.
- An override follows its lines when they move. It keeps a fingerprint of each
  line the finding cited, and before a review SlopCop looks for those lines in
  the reviewed file and treats the override as being where they are now, so
  code added above them does not end it. At least half the fingerprinted lines
  must still be there, in order, and at least two of them: one line alone
  never moves an override, so an override of a single line stays at the lines
  it was made on, as does one whose lines are no longer found. The
  fingerprints are of the lines the reviewers read, so an override whose
  review is no longer on record has none and stays at its lines too.

A finding left out this way is never hidden. It is listed apart from the
findings and does not fail the check: in `human` under *findings left out*,
with the id it matches, in `json` under `review.overridden` with `overrideId`,
and in `sarif` as a suppressed result. If one of them is a real problem, undo
the override. A review that runs again and whose reviewers heed the override
reports nothing for it, so nothing is left out: `review.overridden` holds only
the findings a reviewer reported anyway, or those of a reused review. Which
overrides the reviewers were shown is in `review.shownOverrides`, by id, and
in `human` as a count.

```console
slopcop override --list
slopcop override --undo rv-3f9a1c0b7d2e
```

`--undo` takes the overridden id, or the id of a finding listed as matching
it. It withdraws the push approval of every tree whose review relied on the
override, and a review whose reviewers were told to leave the finding out runs
again on the next check.

A finding override is kept in the clone's git directory, shared by all its
worktrees and branches, and not committed, so it does not change the reviewed
tree.

### Overrides are shared with the workspace

An override of a finding is also sent to the workspace your checks of the
repository run in (`-w`/`--workspace` names another, as for `check`). Every
member's next check that reviews reads the repository's shared overrides
first, so the finding is left out of their reviews too. Sharing is on by
default; an owner or manager can turn it off in the workspace's settings. What
is sent is listed under
[Shared review overrides](/account/privacy/#shared-review-overrides): the
finding's place and text, your reason, and fingerprints of the cited lines.
Code blocks and long inline code are stripped from the text first, though it
can still quote your code. Never the prompt, the diff, or a reviewer's reply.

```console
slopcop override rv-3f9a1c0b7d2e --reason "..." --local   # keep this one in the clone
slopcop override --share rv-3f9a1c0b7d2e                  # share one the clone already has
slopcop override --share --all                            # share those made here that the workspace lacks
```

- `--local` keeps one override in the clone and sends nothing. It is
  refused for an override the workspace already shares, whose reason is the
  workspace's.
- A finding that cites no file and line range is never shared, and the command
  says so.
- Overrides the clone already had are not uploaded on their own; `--share`
  publishes them.
- Without a login or an `origin` remote the service checks, the override stays
  in the clone. When the service does not answer, the override or undo is sent
  by the next check that reviews. A clone keeps at most 100 of these for 30
  days, and one dropped past that is not sent. Share a dropped override again
  with `--share <rv-id>`. After a dropped undo the workspace still has the
  override, so the next check that reviews brings it back into the clone;
  undo it again then, or in the web app.

A shared override names who made it. `slopcop override --list` says for each
override whether it is `local` or `shared`, when it was made, and the reason.
For a shared one it also says the account that made it, whether a person or an
agent ran the command (`agent (claude-code)`), and the check that reported the
finding; `--format json` carries the same
under `shared`, with `scope`. A review that leaves a finding out because of a
shared override says who overrode it and why: in `human` under the finding, and
in `json` as `sharedBy`, `actor` and `reason` on the `review.overridden` entry.
The agent-or-person note is what the CLI saw in its environment, so read it as
a label, not as proof.

Any member can undo a shared override, with `slopcop override --undo <rv-id>`,
and that undoes it for the whole workspace: there is no undo of a shared
override for one clone only. At their next check that reviews, an override that
arrived from the workspace is removed from every other clone, and the trees
that passed because of it lose their push approval there, as with a local
undo. An override you made yourself stays in your clone when another member
undoes it: `--list` shows it as `undone for the workspace by` that member, the
check says so once, and it is shared again only if you run
`slopcop override --share <rv-id>`. If the workspace turns sharing off, the
overrides that arrived from it are removed from each clone the same way, and
the ones made in the clone stay.

`slopcop override --reason "..."` without an id is the other form: it accepts
every finding of the latest complete review for the current tree only. Later
reviews of the same branch are shown the reason beside those findings. A later
finding that repeats one of them, in the same or other words, at lines that
have not changed since, is left out and listed under `review.overridden` with
the `round` whose override accepted it. Once you edit those lines, or a review
of the branch is clean, the findings can come back.

Where the push gate is installed, an agent can accept the review and push in
one command, `slopcop override --reason "..." && git push`, when the latest
review is of the committed tree. Join them with `&&`: the gate refuses `;`,
which would push even when the override fails.

## Let an agent propose an override

An agent may not be allowed to approve its own work: Claude Code's auto mode
refuses `slopcop override --reason`. Rather than retype the agent's command,
let it propose the override and accept it with one short command:

```console
slopcop override --propose --reason "the retry is bounded by the caller's deadline" --category false-positive   # the agent
slopcop override --pending                                                           # what waits for you
slopcop override --accept                                                            # you
```

`--propose` checks that the latest review could be overridden for the current
working tree, records the proposal with its reason and the findings it answers,
and approves nothing. `--accept` approves the tree with the proposal's reason and category,
as `slopcop override --reason` would, and the override records that it was
accepted from that proposal. It is refused if the working tree changed or the
tree was checked again since the proposal; the agent then proposes again.

When no check has run in the checkout, as in a fresh worktree where the check
cannot run, there are no findings to accept: `slopcop override --reason`
refuses and says so. `--propose` then records an unchecked proposal for the
tree, and the proposal, `--pending` and `--accept` all say that no check ran.
Accepting it approves the tree with no check, and the override log records it
as unchecked, with the reason and the proposal it came from.

The decision stays yours: the push gate's hook blocks the agent from running
`slopcop override --accept`, and a blocked push names the proposal that waits
for you. In Claude Code, type `! slopcop override --accept --root <checkout>`
in the prompt to run it yourself, with the checkout the agent's proposal
named; not `! cd <checkout> && ...`, which never runs slopcop because the
shell reads `! cd` as a negated `cd`. Each git worktree keeps its own
proposals, so `--root` matters when the agent works in another worktree: an
`--accept` that finds nothing in its checkout names the worktree where a
proposal waits. Its last line, on stderr, says what was accepted for which
tree, or why nothing was, and the exit code names the outcome (see
[`slopcop override`](/reference/cli/)).

## Add a word to the dictionary

A misspelled-identifier finding flags one part of an identifier as a typo. When
that part is a real word in your project, such as a domain term, a product name
or an abbreviation, add it to your workspace dictionary instead of ignoring the
finding. The report names the word and the command:

```console
Word: parsr; add it to the workspace dictionary with `slopcop dictionary add 98a2d745-fa33-467b-8289-2a9f3d05a0c8`
```

```console
slopcop dictionary add 98a2d745-fa33-467b-8289-2a9f3d05a0c8
slopcop dictionary add --word Kubectl
slopcop dictionary list
slopcop dictionary remove parsr
```

A word in the dictionary is accepted in every repository of the workspace, in
any case, so later checks stop reporting it anywhere. Any member can add a
word; only owners and managers can remove one.

## Exclude paths from checks

Some files are wrong on purpose, such as test inputs whose findings are their
expected output. Rather than ignore each finding, keep their paths out of
checks with a `[check]` section in `.slopcop/config.toml`, committed at the
root of the repository:

```toml
[check]
# Paths no rule checks (gitignore syntax).
exclude = ["vendor/**"]

# Paths only the listed rules skip: exact rule ids, or a prefix ending in `*`.
[[check.exclude_rules]]
paths = ["fixtures/policy/**"]
rules = ["bifrost.java-codeql-quality.undocumented-*"]
reason = "Policy fixtures are deliberately minimal test inputs."
```

The service reads the file from the code it checks, so `slopcop check`, the
MCP `check` tool and pull request checks all use the same scope, and a change
to it is reviewed like any other code. Unlike `.bifrostignore`, it changes only
what SlopCop checks, never what Bifrost analyzes elsewhere. `.bifrostignore`
still applies first; `[check]` only removes more.

- `exclude` keeps the files it matches from every rule. The CLI leaves the
  changed files it matches out of the upload as well, and lists them in the
  report's `omittedFiles` with reason `excluded`. The local reviewers skip
  them too, unless `[review]` names them: see
  [The three scopes](#the-three-scopes). The reviewers are still told each
  skipped file's path, whether it was added, modified or deleted, its size
  and why it was left out, so a manifest, test or import that names one is
  not reported as missing it. A list too long for the prompt is cut, and the
  reviewers are then told that a path it does not name may be left out too.
- A lockfile excluded by its file name is the exception to `exclude`: the
  dependency check still reads a changed lockfile, such as `package-lock.json`,
  `Cargo.lock`, `go.mod` or a pip `requirements.txt`, that a pattern such as
  `Cargo.lock`, `*.lock` or `requirements*.txt` matches and reports packages with a published security advisory, so excluding
  lockfiles as generated code does not hide those. A lockfile or build file
  under an excluded directory, such as a test fixture's `pom.xml` under
  `fixtures/**`, gets no dependency finding. The CLI sends a lockfile
  excluded by its file name for that
  check and lists it on stderr; no code rule reads it, and the local
  reviewers only if `[review]` or `--include` names it. Lockfile changes over
  2 MiB together are the limit: the CLI then names the lockfiles it could not
  send.
- An `exclude_rules` entry drops only its rules' findings on its paths. Every
  other rule keeps checking those files.
- An exclusion is never silent. Every report lists each scope with its reason,
  `--verbose` adds the changed files and rules each one resolved to, and the
  summary counts the excluded files and `(file, rule)` pairs. In `json` they
  are `exclusions` and `summary.excludedFiles`/`excludedPairs`; in `sarif`,
  `properties["slopcop.exclusions"]`.
- A rule that matches no rule the check runs, such as one that was renamed, is
  a warning.
- A change that touches only excluded files is not sent. When `[review]`
  names none of them either, the CLI says `all N changed files are excluded
  by …; nothing to check`, reports `status: skipped` with `code:
  all_files_excluded` and `exclusions.onlyExcluded`, and starts no reviewer. It exits `0`, and the [push gate](/agents/stop-hook/) lets its tree
  through, since nothing in it is in scope. A change that also has files the
  size filter left unread is not approved. (`slopcop enable` still sends its
  first check, which adds the repository; the service then says `Nothing
  checked`, with `summary.onlyExcluded`.)
- `fail_on` in `[check]` is not an exclusion: it sets the least severe new
  finding that fails a check of the repository. See
  [The repository's threshold](/checks/exit-codes/#the-repositorys-threshold).
- A `[check]` the service cannot read fails the check with
  `check_config_invalid` rather than check nothing.

### The three scopes

A check has two halves: the hosted static check, which runs the rules, and the
local review. `[check] exclude` and `[review] non_code` together put every
path in one of three scopes:

| Scope | Static check | Local review | How a path gets there |
| --- | --- | --- | --- |
| Code review | runs | reads it as code | the default: no list names it |
| Non-code review | skipped | reads it as documentation | `[check] exclude` (or `.bifrostignore`) and `[review] non_code` both match it |
| Ignore always | skipped | skipped | `[check] exclude` (or `.bifrostignore`) matches it, and nothing in `[review]` does |

Documentation is the usual non-code path: a rule written for code has nothing
to say about a guide, but a guide can still describe a flag the change just
renamed. Binaries, lock files, experiment and benchmark output, fixtures and
vendored or generated code are the usual paths to ignore always.

```toml
[check]
# Out of the static check. Ignored always, unless [review] names the path.
exclude = [
  "docs/**",
  "experiments/results/**",
  "vendor/**",
  "*.lock",
]

[review]
# Non-code review: of the paths above, the ones the reviewers read as prose.
non_code = ["docs/**"]
```

- `non_code` is a list of gitignore lines, as `exclude` is, so a line means
  the same paths in both lists. It takes at most 64 lines of 256 bytes.
- `non_code` only picks among paths the static check already leaves out. A
  path it matches that neither `[check] exclude` nor `.bifrostignore` matches
  stays in the code review scope. So `non_code = ["*.md"]` is every excluded
  Markdown file, and a Markdown file you left in the static check on purpose
  is still reviewed as code.
- The reviewers get a different brief for a non-code file. They report a
  statement that is wrong or out of date against the code in the change or
  the repository, a link, path or symbol that does not resolve, an
  instruction a reader cannot follow, and wording unclear enough to mislead.
  They do not report typos that mislead no one, or preferences of wording,
  tone or formatting. Their findings fail the check like any other review
  finding.
- It applies wherever slopcop runs the local review: `slopcop check` in `both`
  or `ai` mode, and the [GitHub Action](/checks/ci/) with `review: true`. The
  hosted half, the Stop hook and the SlopCop pull request check do not review
  locally, so there a non-code path is only left out of the static check.
- A change that touches only non-code files is still reviewed. Its static
  check is sent as well, with a patch that holds none of them, as a change of
  only `[review] include` files is: that check's id is what a pull request
  comment through the GitHub App and review tracking hang on. It has nothing
  to find, so the review decides the result. A change that touches only
  ignored files is skipped whole, as described above.
- A scope says which of a change's files a check uploads and reviews. It is
  not an access control. The reviewers read files from a copy of the reviewed
  tree, and may open a tracked ignored file there for context while they
  review another. What the ignore-always scope promises is that the file is
  not uploaded and that its changes are not in the diff the reviewers are
  asked to review.
- A rename is read whole. When a change moves a file between a path the
  review reads and an ignored one, the reviewers get both ends of the
  rename, and the report lists the ignored end as `review-only`.
- Every report says which scope each excluded file is in: `scope` in
  `omittedFiles` is `non-code`, `ignored` or `review-only`, with `reviewed:
  true` once a review has read the file. See
  [Read a report](/checks/read-a-report/).
- It does not override the 500,000-byte size filter: large JSON and binaries
  it names stay unread, like any the filter leaves out.
- `[review]` only brings files into the review. It cannot exclude anything, so
  a change may set it for itself.
- A config from before `non_code` means what it did: a `[check] exclude` path
  is ignored always until `[review]` names it.
- A slopcop from before `non_code` does not know the key, and stops a check
  that reviews with `[review] has unknown key "non_code"`. Everyone who checks
  the repository, and its CI, needs a release that has it before the key is
  committed. `slopcop update` installs the newest.
- A newer slopcop does more with a `[review]` key it does not know: it asks
  GitHub whether a newer release is out. With one out, a slopcop
  that [updates itself](/get-started/install/#automatic-updates) installs it
  and asks you to run the check again, and any other names the command that
  upgrades it (`config_needs_newer_slopcop`). With none out, it says the key
  is misspelled (`config_unknown_key`). See
  [Error codes](/reference/error-codes/#repository-config).
- `--include` still brings a path of any scope into one check, both halves.
  It is the only way back for an ignored path, it lasts one check, and the
  report lists what it brought back. See [Run a check](/checks/run-a-check/).

Binary files get no scope of their own, and none by default. A changed binary
in the code review scope is uploaded with the patch, the reviewers are shown
the readable text in it, and the report lists it in
[`binaryFiles`](/checks/read-a-report/), with whether slopcop could verify
its format. An excluded binary is left out of the upload and of that list,
like any excluded file, so nothing verifies it. Exclude a folder of
binaries when that is what you want, such as build output or model weights,
and leave in scope the ones a change should not be able to slip past a check.

### Have the reviewers read excluded files

An excluded folder can also hold code that deserves a review beside the inputs
that should stay away from the rules, such as a research folder of probe
inputs with the scripts that run them. `[review] include` has the local
reviewers read the files it matches as code, although `[check] exclude` or
`.bifrostignore` keeps them out of the hosted rules:

```toml
[check]
exclude = ["research/**"]

[review]
# The reviewers read these as code; no hosted rule does.
include = ["research/**/*.py"]
```

- Unlike `non_code`, `include` is a list of paths or globs: a literal path, or
  a glob where `*` stays within a directory and `**` crosses directories.
- The report gives each file it brought back `scope: review-only` in
  `omittedFiles`, with `reviewed: true` once the review finishes.
- Like `non_code`, it applies wherever slopcop runs the local review, only
  brings files back, and leaves the 500,000-byte size filter as it is.
- A path is reviewed as documentation or as code. A line in both lists, or a
  changed file that both lists match, stops the check and names it.
- In a check that reviews, a `[review]` table with a key other than `non_code`
  or `include`, a list that is not a list of patterns, or a
  `.slopcop/config.toml` that does not parse or is over 64 KiB stops the
  check, so a mistake does not quietly review less.

## Alternatives

- **A comment at the code** ignores a finding for everyone who checks the
  repository; see [Ignore in the code](#ignore-in-the-code).
- **Pre-existing findings** need no ignore: they never fail a check and are not
  listed. See [Read a report](/checks/read-a-report/#new-and-existing-findings).
- **A whole rule** cannot be turned off from the CLI. If one is noisy for your
  codebase, tell us on [Discord](https://discord.gg/KVk8n5sENg) or through the
  web app.
- **Inconclusive rules** are not findings and need nothing from you.
