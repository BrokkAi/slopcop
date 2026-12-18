---
title: Plans and what they cost
description: "Each workspace has a plan with a number of reviewed changes a month: Free has 20, for personal workspaces only. A change is a pull request, a branch or a day's pushes to the default branch, with 8 checks included. Change credits pay for more, within a spend cap. Members and repositories are free."
sidebar:
  order: 5
---

**SlopCop is priced by reviewed change.** Each workspace has a plan, and the
plan includes a number of changes each month. A change is the work you check,
not each time you check it: a pull request checked eight times counts once,
at its size (see [What a change counts](#what-a-change-counts)).
Members are unlimited on every plan, and repositories are free.

| Plan | Price a month | Changes a month |
| --- | --- | --- |
| Free | $0 | 20, for a personal workspace only |
| Solo | $15 | 40 |
| Team | $59 | 150 |
| Scale | $149 | 400 |
| Business | $299 | 750 |
| Enterprise | by agreement | by agreement |

A workspace's owner picks the plan on the workspace's **Credits** page in
SlopCop and pays by card. For Enterprise, write to support@slopcop.com.

A personal workspace starts on Free. A new team workspace starts with 14 days
of Team without a card; if its owner has not picked a plan by then, the
workspace is paused until they do.

## What a change is

SlopCop counts a change once, with its first 8 checks included:

- **A pull request** (or a GitLab merge request) is one change: its pull
  request checks and every `slopcop check` of its branch.
- **A branch** checked with `slopcop check` before it has a pull request is
  one change, and stays the same change when a pull request is opened from
  it.
- **Pushes to the default branch**: one person's checks of the default branch
  in one day (UTC) are one change.
- A check of a detached HEAD, with no branch, counts with that person's other
  such checks of the repository that day.

`slopcop check` sends a hash of the workspace and the branch name with each
check, never the branch name itself, so SlopCop can tell which change a check
belongs to.

## What a change counts

Most changes count as one. A change counts by the text SlopCop analyses in
it, and by how many times it is checked:

- **Small changes count half.** A change with less than about 2 KB of analysed
  text counts as half a change.
- **Large changes count once per started 250 KB** of analysed text: 300 KB is
  two changes. Only the text SlopCop analyses counts. Binary files, and
  generated files and lockfiles that SlopCop or your
  [`[check] exclude`](/checks/false-positives/#the-three-scopes) leaves out,
  are not counted. A pull request or branch is as large as its largest check,
  since each check sees the whole change; a day's pushes add up.
- **8 checks are included in each change.** Each further 8 checks of the same
  change count as one more.

A check the service cannot run, or that stops with an error before it
finishes, is not counted. A check that finishes is counted, even when its
findings, or the local review, make `slopcop check` exit non-zero. Stopping
`slopcop check` with Ctrl-C does not stop a check already sent: it finishes,
and counts, on the service. The local
review, which runs on your own model logins, is never counted: it costs
SlopCop nothing.

An [audit of existing code](/checks/audit-existing-code/) is one change of the
branch it runs on, however many slices it sends. Every slice is checked
against the same commit, so the audit's largest slice sets its size, and every
8 slices after the first 8 count once more. `slopcop audit --plan` says what
the audit comes to before anything is sent.

## When the changes run out

A paid plan can go past its changes with **change credits**: one change credit
pays for one change. They cost $0.60 each, or $0.50 each when you buy 200 or
more at once. They don't expire, and they are used only once the month's
changes are used up. Free has no change credits: move to a paid plan, or wait
for next month.

A **spend cap**, on by default, limits how many change credits a workspace
spends in a month. By default it is as many as the plan includes changes
(Business: 750, so 1,500 changes a month in all). The owner changes it, or
turns it off, on the Credits page.

When a workspace has used its month's changes and has no change credits it
may spend (Free has none), or its plan is paused:

- **The static check of a new change is skipped, never failed.** A pull
  request check reports "Skipped: this workspace has no checks left" as a
  neutral result on GitHub, skipped on GitLab and stopped on Bitbucket, never
  a failure. On GitLab, whether a skipped status blocks a merge is the
  project's [Skipped pipelines are considered successful](/checks/pull-requests/#block-a-merge-on-it-1)
  setting. `slopcop check` reports the static half `skipped`
  with `code: no_checks_left` and exits as the local review decides; see
  [Exit codes](/checks/exit-codes/#a-workspace-with-no-checks-left).
- **The local review keeps running**, on your own model logins.
- **On a plan that ran out, a change already counted keeps its checks** while
  they add nothing to it: up to its block of 8 checks, at the size it was
  counted at. A paused plan skips every static check, these included.
- When the changes ran out, checks start again when the next month's changes
  arrive, or as soon as the owner moves to a larger plan or adds change
  credits the spend cap lets the workspace spend: with the cap reached, the
  owner raises it or turns it off too. When the plan is paused, checks start
  again only once the owner picks a plan.

## See what is left

- The **Credits** page shows the plan, the changes left this month, the change
  credits, and every change counted this month with its checks and what it
  used. Any member can read it; the owner changes the plan and buys change
  credits there.
- `slopcop status` and `slopcop whoami` print the plan and a `Changes:` line:
  the changes left this month, when the next month's arrive, and the change
  credits.
- When less than a fifth of the month's changes is left, counting change
  credits, `slopcop check` prints one line about it on stderr, and the
  workspace's billing alert recipients (the owner, by default) get an email.
  They get another when the changes run out.
- In `--format json`, a check's report carries the same figures as a
  [`changes` block](/checks/output-formats/#json).

A paid plan's month runs from the day the plan started, and Free's is the
calendar month in UTC. Changes left at the end of a month don't carry over;
change credits do.

## Plans are the workspace's

A plan belongs to a workspace, and every member's checks count toward it: an
agent's, CI's and pull request checks alike. [Which workspace a check runs
in](/account/workspaces/#which-workspace-pays) decides which plan it counts
toward. Repositories are free, and a workspace has as many as it likes.

Credits a workspace held before plans were priced by change became change
credits, and a workspace that ran checks in the 30 days before got its first
month of Solo (personal) or Team (team) free. The Credits page shows both.

## Scans in the web app

The web app's own scans of a whole repository, whether started by hand,
triggered by a push or pull request, or run over history, are not counted as
changes. A check never starts a scan, and never needs one to have run. See
[The web app](/account/web-app/).
