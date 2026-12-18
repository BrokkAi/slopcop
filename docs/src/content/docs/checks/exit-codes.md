---
title: Exit codes
description: "The closed exit-code contract of the slopcop CLI, what each code means, and what a script or agent should do with it."
sidebar:
  order: 3
---

The CLI merges the hosted static status and the local review status.
Interrupts win, then findings, a static refusal needing a person, static
failure or incompleteness, static pending, a failed review, and clean. A
failed review with a pending static half exits `3`, because running the check
again also runs the review again; `review.status` still says `failed`.
`--if-enabled` can skip one locally, with `status: skipped` and exit `0`; so
is a change whose every changed file is excluded from checks, and the static
half of a check in a [workspace with no checks left](#a-workspace-with-no-checks-left). A
script or an agent can act on the code alone for check completion; use
`approved` or the approval ref to decide whether the tree may be pushed.

| Exit | Meaning | What to do |
| --- | --- | --- |
| `0` | The check completed and no new finding crossed `--fail-on`; or `--if-enabled` found the repository disabled or past the active limit and sent nothing; or every changed file is excluded from checks, so nothing was sent or reviewed. | Carry on. On an empty change or a skip, nothing was checked; see below. |
| `1` | A new static finding crossed `--fail-on`, or a reviewer reported a finding (under any `--fail-on` but `never`). JSON `exitReason` says which. | Fix the new findings and run the check again. |
| `2` | No new finding crossed `--fail-on`, but some rule did not complete; or the CLI or service failed. | With a report: say which rules did not complete, and why; running again usually gives the same answer. Without one: read the code on stderr. Never treat it as clean. |
| `3` | The check was still running when `--timeout` ran out. | Run the same check again; it picks up the same analysis. |
| `4` | The service refused the check, and only a person can clear it. | Do not retry. Tell the person the `code` and remedy. |
| `130`, `143` | Interrupted (Ctrl-C, or SIGTERM) before the check answered. No report was printed. | Run the same check again. |

These are the codes of `slopcop check`. `slopcop override --accept` has its
own, `5` to `9`, one for each way it accepts nothing; see
[`slopcop override`](/reference/cli/).

Exit `0` can also include a skipped static half or an empty review. Inspect the
report before calling the change checked. A status this CLI does not know exits
`2`, so a newer service can never pass a check by accident, and stderr names the
status. An inconclusive rule never changes the exit code (see [Read a
report](/checks/read-a-report/#inconclusive-checks)).

In JSON, top-level `status` matches the exit code, except that it is
`findings` whenever the change has new static or review findings, even when
`--fail-on` lets them exit `0` (below the threshold, or `--fail-on never`).
`staticStatus` keeps the static half's status when it differs. `review.status` is `clean`, `findings`,
`failed`, or `empty`; `review.reviewers` explain the outcome, with an error on
each reviewer that could not run, `firstError` and `firstLog` on one that
was retried, and `standsInFor` on a fallback. A review is clean when at least
`review.minCompleted` reviewers (default 2, at most the number configured)
finished clean and the others failed after their retry. `review.incomplete`
is true when fewer finished; with findings, that still exits `2` under
`--fail-on never`. Review findings count toward exit `1` unless `--fail-on never` is
set. A complete review is reused when its inputs have not changed. Its inputs are the
reviewed content, the reviewers (with their fallbacks, efforts, commands and
minimum count), the review revision and the intent, the user's messages in the
session. The slopcop version is not one: the review revision changes only in a
release that changes the review prompt or how replies are judged, so an upgrade
keeps a saved review unless it changes the revision or a reviewer's command. A new intent alone does not rerun a clean review of a tree that is
still approved for push, such as after asking the agent to amend a commit
message or squash commits, nor a review that a
[finding override](/checks/false-positives/#override-a-review-finding) made
since its last check leaves a finding out of. Undoing an override that the
reviewers were told about reruns the review.

After a merge, pull or rebase moves the base under a branch whose last review
was clean, the next review reads only what changed since that review's
snapshot: what the new base brought in, merge resolutions and edits since,
and the whole diff of each file of the change that the new base also changed,
so a merge that reverses a base change is seen. The
reviewers are asked how those changes and the branch's change bear on each
other, not to review the change again. `review.patchReuse` names that
snapshot (`from`), the files read (`reviewed`) and the change's other files
(`reused`). When what changed since is as large as the change itself, or the
delta holds a binary file, or nothing changed since, the change is reviewed
whole, as before.

## Exit 1: findings

New findings that cross `--fail-on` exit `1` even when some rule did not
complete. The findings are the work: fix them in the working tree and run the
same check again. Exit `2` remains incomplete even when `summary.newFindings`
is `0`.

In JSON, `exitReason` says which findings made the check exit `1`:
`static_findings`, `review_findings`, or `static_and_review_findings`. It is
absent for every other exit.

A reviewer's finding fails the check by default, under every `--fail-on`
level but `never`. Review findings carry a priority (`P0` to `P3`), not a
static severity, so `note`, `warning` and `error` do not filter them. They fail
by default because a script, CI job or agent loop that reads only the exit code
would otherwise pass a change a reviewer flagged. The static counts in
`summary` (`findings`, `newFindings`) never include them, so a check the
review alone fails can show `summary.findings: 0` and `staticStatus: clean`
and still exit `1`. JSON `exitReason` names what failed it, and stderr says so
in every format, with the count and where the review findings are listed.
Fix the real ones the change causes or makes worse and check again. A real
one outside the change's scope is a follow-up to raise with the user; if they
defer it, run
`slopcop override <rv-id> --reason "real, out of scope; deferred to <issue>: ..." --category defer`.
For a wrong one, run
`slopcop override <rv-id> --reason "..." --category false-positive` and check again: the reused review
leaves it out, so the check passes, and later reviews do not report it.
`slopcop override --reason "..."` without an id approves this tree for push
with all its findings, but does not change the exit code; `--fail-on never`
keeps review findings, and static ones, from exiting `1`.

## Which results approve the tree

A check records `refs/slopcop/reviewed/<tree>` when a nonempty change has a
clean review (or no review), and the static half completed with no new finding
at or above `gate.blockOn` (or was skipped or did not run). The default push
level is `error`, or [the repository's threshold](#the-repositorys-threshold)
when that is stricter; findings below it are advisory even when `--fail-on`
makes them exit `1`. `--fail-on` changes the exit code, not push approval. A static
rule may be incomplete while the completed findings still approve the tree,
but a run failure (`runFailures` in `json`) does not: it left every check of
an analyzer run without an answer, so that run checked nothing. Run the check
again. If the run keeps failing the same way, `slopcop override --reason "..."`
approves this tree only, with the reason recorded, when the review passed (or
its findings are accepted with it) and no static finding blocks the push;
stderr says so in every format. Report the failure to SlopCop too. A static
half the service refused with `rate_limited` checked nothing either, and the
limit says nothing about the change: wait the `retryAfterSeconds` it names and
check again. If the limit lasts, only a person may accept the tree, beside a
review that passed or whose findings they accept with it: `slopcop override
--propose --reason "..."` records it for them, and they accept it with
`slopcop override --accept`; an agent's `slopcop override --reason` refuses,
because the CLI cannot tell what the service knows of the tree (an earlier
check of it may still be running, or the workspace may not check the
repository). A check the service had already accepted is pending (exit `3`),
not refused, when asking for its result is limited, and so is a limited rerun
of a tree whose earlier check was left pending. Any other static failure still
refuses an override.
A failed review, static failure, refusal, pending or unknown status never
approves it.

A review-only check (`--mode ai`) approves a tree only where the static half
cannot run: the checkout has no origin the service can name, the CLI has no
login, or origin has no branches yet. Where the static half could have run,
a passing review-only check reports `approved: false`, stderr says why in
every format, and `slopcop override --reason` will not approve the tree on that
review either: run `slopcop check` so both halves check it, or
`slopcop check --mode static`. An approval a review-only check gave is marked
with `refs/slopcop/review-only/<tree>`, and the push gate refuses it once the
static half can run, such as after logging in again or once the first push has
given origin a branch. A later check that does not approve the same nonempty tree removes
its approval ref, including an override. Rerun `slopcop override` if the review
findings are unchanged. JSON `approved` reports the decision directly.

One exception keeps a hung review from undoing the way around it. A clean
`slopcop check --mode static` approves the tree, with or without reviewers
configured. When the local reviewers hang and you run that static check while
the full check is still running, the full check may end later with a review
that did not finish (it failed, timed out or was stopped, with no findings)
and a static half with nothing at or above the push level, and no reviewer
reported findings. It then leaves standing an approval given after it
started, or one a static-only check renewed after it started, and says on stderr that the tree
may be pushed because another check approved it while it ran. Its own
`approved` stays `false`. A check that found something, or one that started
after the approval, still removes it.

## The push gate and pull request checks

Three thresholds judge the same new static findings:

| Gate | Fails on | Set with |
| --- | --- | --- |
| The exit code of `slopcop check` | new findings at or above `--fail-on`; default the repository's threshold, else `finding`, any new finding | the flag |
| Push approval: `approved`, and the push gate | new findings at or above `gate.blockOn`; default `error`, or the repository's threshold when that is stricter | the [user config file](/reference/configuration/#push-approval-level) |
| A [pull request check](/checks/pull-requests/) | new findings at or above the repository's threshold; without one, any new finding | the repository's threshold |

### The repository's threshold

A repository gives all three one threshold by committing `fail_on` in the
`[check]` section of `.slopcop/config.toml`:

```toml
[check]
# The least severe new finding that fails a check of this repository:
# never, finding, note, warning or error.
fail_on = "warning"
```

The service reads it from the code it checks, like the rest of
[`[check]`](/checks/false-positives/#exclude-paths-from-checks), so pull
request checks, the MCP `check` tool and `slopcop check` read the same value,
and a change to it takes effect in the change that makes it. With
`fail_on = "warning"`, a new `note` exits `0`, is approved for push and passes
the pull request check; a new `warning` exits `1`, blocks the push and fails
the pull request check.

- `--fail-on` still wins for its own check, so a script that passes it gets
  the exit code it asked for.
- It rates static severities only. Local review findings still fail the
  check under `fail_on = "never"`; only a `--fail-on never` you pass stops
  them.
- The threshold can raise the default push level, never lower it: a change
  can edit its own `fail_on`, and what blocks a push stays a person's to
  loosen. A `gate.blockOn` set in the user config file stands as it is.
- A change that sets, removes or alters `fail_on` says so, in the report
  (`repositoryFailOn` in `json`, `slopcop.repositoryFailOn` in `sarif`) and
  on the pull request, so a change that lowers its own bar is seen in review.

Without a repository threshold, a new `note` or `warning` exits `1`, is
approved for push, and fails the pull request check. The exit code and the
pull request check agree; push approval is the looser one. An `info` finding
fails none of the three.

A check that approves a tree with findings a pull request check fails on says
so. `advisoryFindings` in `json` (`slopcop.advisoryFindings` in `sarif`)
counts them, and where the push gate is installed stderr says, in every
format, that a pull request check fails on them. Before you open the pull
request, fix them or [ignore the false positives](/checks/false-positives/).
To have the push gate block what the pull request check fails on, commit the
repository's threshold, or set `gate.blockOn` to the same level;
`advisoryFindings` is then never present.

None of the three treats a test or fixture path differently from any other
path. What a check leaves out is decided by
[`[check]` in `.slopcop/config.toml`](/checks/false-positives/#exclude-paths-from-checks),
so a path excluded there is excluded from all three alike. For test inputs
that are small or wrong on purpose, name the style rules in an
`exclude_rules` entry for their paths: every other rule, the security rules
among them, keeps checking those files.

## Exit 2: incomplete, or an error

Two different things exit `2`:

- **A check report with incomplete rules.** Stdout has the report; its
  `incomplete` list names the rules that did not complete and why. In every
  format, stderr also names up to five of them with their reasons, such as
  `slopcop: the check is incomplete: 1 policy didn't finish:
  bifrost.correctness.loop-body-never-repeats (timed out).` A rule that did not
  finish did not check the code, whatever the findings count says. Rerunning
  usually gives the same answer, so do not loop on it.
- **A failure.** Stdout is empty in `human`; in `json` it is a `failed` report
  with the service's `code`, `message`, `remedy`, and `retryable`. Stderr starts
  with `slopcop: <code>:`. Retry only when `retryable` is `true`. Any other
  error from the CLI itself exits `2` with an empty stdout.

## Exit 4: a person must act

A check exits `4` when the service refused it and only a person can clear the
refusal: signing in (`auth_required`, `auth_expired`), access to the repository
(`repo_not_indexed`, `app_not_installed`, `app_no_repo_access`,
`gitlab_not_connected`, `gitlab_login_required`, `bitbucket_not_connected`,
`bitbucket_not_added`, `no_access`), credits (`insufficient_credits`, from
`slopcop audit` only: a check [skips its static half](#a-workspace-with-no-checks-left) instead), what the
workspace checks (`repository_disabled`, `repository_add_unconfirmed`,
`repository_not_allowed`,
`workspace_repository_limit_reached`, `active_repository_limit_reached`,
`owner_required`), or something only the browser can do (`browser_required`).
The CLI exits `4` with `repository_disabled` itself when the workspace has
disabled the repository, and with `active_repository_limit_reached` when it is
past the active limit: it refuses locally, before sending anything or starting
the local reviewers. A repository the workspace has never added is added by
the check instead. Scripts stop instead of retrying.
[Error codes](/reference/error-codes/) lists the remedies.

## An empty change

A check whose patch is empty, because the working tree matches the base, still
exits by the service's status, usually `0`. The report carries
`"emptyChange": true` and stderr says so. A script that must check committed
work passes `--base`; an agent reads the flag and does the same. See
[Run a check](/checks/run-a-check/#an-empty-patch).

## A skipped repository

`--if-enabled` exits `0` without sending a check when the workspace has
disabled the repository or has it past the active limit. The machine formats
carry `"status": "skipped"` and the reason, so it cannot be mistaken for a
clean check. A plain check of such a repository exits `4` instead.

## A workspace with no checks left

When the workspace's [plan](/account/credits/#when-the-changes-run-out) has
no changes left this month and no change credits it may spend, or the plan is
paused, the service refuses the static check of a new change. `slopcop check`
reports that half as skipped, not failed. It says so on stderr and in the text
report, with what a workspace owner can do and when the next month's changes
arrive, and the machine formats carry `"code": "no_checks_left"`, `"state":
"out-of-checks"`, a `remedy`, `topUpUrl` when the service sent one, and the
plan as `changes` when the workspace is the login's own.

The local review runs on your own model subscription, so it still runs and
decides the result: the exit code is the review's, and a clean review of the
whole change sets `approved` to `true`, so the [push gate](/agents/stop-hook/)
lets the tree through. A review that read only part of the change, as when the
branch merged in upstream changes that only the static check was to read, or
that had nothing to read, approves nothing. With a clean review `status` is `skipped`; with review findings it is
`findings`, with `"staticStatus": "skipped"`, and the check exits `1` (under
`--fail-on never`, `0` when the review completed).

A static-only check has no review to fall back on. It exits `0` with
`"status": "skipped"` and `"approved": false`, because nothing checked the
change, and it leaves in place an approval an earlier check gave the same
tree. `slopcop audit` is static only and still fails with
`insufficient_credits` and exit `4`.

## A change with only excluded files

When `.bifrostignore` or [`[check] exclude`](/checks/false-positives/#exclude-paths-from-checks)
keeps every changed file out of checks, there is nothing to check. The CLI says
so on stderr, for example `all 1 changed file is excluded by
.slopcop/config.toml; nothing to check`, sends no hosted check (so it counts toward no
change) and starts no reviewer. The report has `"status": "skipped"`,
`"code": "all_files_excluded"`, `"emptyChange": true`, `exclusions.onlyExcluded`
set to `true` and `exclusions.excludedFiles` counting the files, and
`reviewSkipped` is `onlyExcluded`. It exits `0`, and `approved` is `true`: the
[push gate](/agents/stop-hook/) lets the tree through, since nothing in it is in
scope, or excluding a path would block every push that touches only it. A
change to `.slopcop/config.toml` or a `.bifrostignore` file is never excluded,
so a change cannot exclude itself. A change that also has a file in scope, or
one the size filter left unread, is checked as usual. So is one whose excluded
files `[review]` has the reviewers read, such as documentation in the
[non-code review scope](/checks/false-positives/#the-three-scopes): its static
check is sent with a patch that holds none of them, and the review runs. So is
one whose base
is on no `origin` remote-tracking ref, such as an unpushed commit or one only
on a fork, named with `--base-exact`: the service judges that base.
