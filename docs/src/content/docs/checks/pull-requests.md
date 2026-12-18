---
title: Check pull requests
description: "Turn on pull request checks for a GitHub or Bitbucket Cloud repository, or merge request checks for a GitLab.com project, and every push is checked. What it needs, what a pull request or merge request shows, and when it is not checked."
sidebar:
  order: 8
---

Turn on pull request checks for a GitHub repository, and every pull request
opened, reopened, or pushed to gets a **SlopCop** check in GitHub. It is the
same answer `slopcop check --base <target branch>` gives on the pull request's
head: the change since the pull request branched, checked against every rule,
your [repository's own rules](/checks/repository-rules/) included, with any new
finding failing it. Nothing runs in your CI and no token is
stored.

A GitLab.com project's merge requests are checked the same way and show the
result as a commit status: see
[GitLab merge requests](#gitlab-merge-requests). A Bitbucket Cloud
repository's pull requests show it as a build and a report: see
[Bitbucket pull requests](#bitbucket-pull-requests). The sections before
those two describe GitHub.

## Turn it on

Connecting GitHub turns nothing on and adds no repository. The SlopCop GitHub App and the
workspace's connection to it let SlopCop reach a repository; its pull requests
are checked only once someone chooses it.

1. Install the [SlopCop GitHub App](https://github.com/apps/slop-cop) on the
   account or organization that owns the repository, and connect the
   workspace to it from the workspace's settings in the web app. See
   [Private repositories](/account/private-repositories/); a public repository
   needs the App as well, since the App is what posts the check.
2. Accept the App's **Checks** permission. GitHub asks the App's owner once,
   on the installation's settings page. Until then the installation's pull
   requests get no check and nothing else changes; nobody signs in again.
3. Turn checks on for the repository, in one of these ways:
   - In the web app, open the repository's **Settings** and turn on **Check
     pull requests**. A workspace owner or manager can change it; a member
     sees whether it is on.
   - In the workspace's **Pull requests** settings, which list every
     repository the connection reaches with its own switch. The workspace
     owner can also turn checks on for all of them at once; SlopCop first
     says how many repositories that is and about how many checks a month
     their pull requests come to.
   - Run `slopcop check` in a checkout of the repository, as a workspace
     owner or manager. See [The first check](#the-first-check).

The next push to a pull request is checked. Pull requests opened before that
are checked on their next push, or when someone re-runs the check.

### The first check

While the workspace's **Turn checks on when a repository is first checked**
setting is on, an owner's or manager's first `slopcop check` of a GitHub
repository the workspace's connection reaches turns **Check pull requests** on
for it, as if they had turned it on in the repository's settings. The setting
is on in a new workspace. A check an agent's [Stop hook](/agents/stop-hook/)
runs, or one through SlopCop's [hosted MCP server](/agents/app-builders/),
counts the same way, and so does an owner or manager
[choosing the repository](/account/repositories/#choose-repositories-from-github)
in the web app. A member's check, and a pull request's own check, never do.

It happens once per repository. A repository whose checks someone has turned
off stays off however often it is checked, and so does every repository a
workspace already had before the setting existed. The check that turns them on
says so on stderr, naming the repository and the workspace, and its `json`
report carries it as
[`pullRequestChecksTurnedOn`](/checks/output-formats/#json):

```text
slopcop: this check turned on pull request checks for acme/widgets in "Acme", as that workspace's default does at an owner's or manager's first check of a repository. Unless another workspace turned them on first, pull requests to it on GitHub now get a SlopCop check from that workspace, ... To turn them off, ...
```

To turn one repository's checks off again, untick **Check pull requests** in
its **Settings**. To stop first checks turning them on, the workspace owner
turns off **Turn checks on when a repository is first checked** in the
workspace's **Pull requests** settings. Checks already on stay on.

### Pull requests opened by bots

In a new workspace, a pull request opened by an account GitHub marks as a bot,
such as Dependabot or Renovate, is not checked. Its **SlopCop** check is
neutral, "Not checked: a bot opened this pull request", so nothing is charged
and a required check does not block its merge. To check them too, the
workspace owner turns on **Check pull requests opened by bots** in the
workspace's **Pull requests** settings; **Re-run** on such a check then checks
it.

GitHub's account type decides, not the account's name. Coding agents that
open pull requests for someone, such as Copilot or Claude, are always checked.
A workspace made before this setting existed keeps checking bots' pull
requests. GitLab and Bitbucket do not say whether a merge or pull request's
author is a bot, so there every one is checked.

## What a pull request shows

The check appears in the pull request's checks list as **SlopCop**, and its
**Details** open the full answer:

| Check | Meaning |
| --- | --- |
| Success, "No new findings" | Every rule completed for the files the pull request changes, and it adds no finding. |
| Failure, "N new findings" | The pull request adds findings. Each one is annotated on its line in **Files changed**, with the rule, severity and message, up to 100 per check. |
| Neutral, "Incomplete" | Some rule could not finish for the changed files. Not a pass: the check lists the rules that did not finish. |
| Neutral, "Not checked: …" | SlopCop did not check this push, and says why (below). |
| Skipped, "Nothing checked: every changed file is excluded" | Every file the pull request changes is excluded from checks by `.bifrostignore` or `[check] exclude`, so nothing was checked. A skipped check still lets the pull request merge, as a passing one does. |

As in a [report](/checks/read-a-report/), only findings on the lines the pull
request added or touched count. Findings already in the code are counted in
the summary and never fail the check.

## Re-run a check

To check a head again without pushing, for example once a
manager has turned the setting back on, open the **SlopCop** check on GitHub,
from the pull request's **Checks** tab or the check's own page, and press
**Re-run** or **Re-run all checks**. GitHub shows the button to anyone with
write access to the repository.

A re-run does not confirm a move to another workspace. It goes to the
workspace that checked that push, so after you turn **Check pull requests**
off in one workspace and on in another, a re-run of an earlier check adds no
new check, and GitHub can leave it queued. The next push to the pull request
is the first one the new workspace checks.

Re-run from GitHub's web page, not its API. GitHub's REST endpoint for it,
`POST /repos/{owner}/{repo}/check-runs/{id}/rerequest`, answers
`404 Not Found` to a personal token, `gh api` included, whatever your access
to the repository and for any App's check run: GitHub accepts that call only
from a GitHub App. The `404` says nothing about the check or about SlopCop's
settings.

## More than one workspace

Each workspace has its own **Check pull requests** setting for a repository.
When more than one workspace turns it on for the same repository, the first
to have turned it on checks its pull requests and pays for those checks; the
others do not post a second check. Every check's summary ends by naming the
workspace that ran it, and `slopcop status` names it on its `PR checks` line,
and the other workspaces of yours whose setting is on, and does nothing, on
its `PR also on` line.

The workspace a checkout checks in locally (`slopcop workspace map`,
`--workspace`, or the login's) has no say in this, and an ignore made in that workspace does not apply to the
pull request's check; `slopcop check` and `slopcop ignore` warn when the two
differ. To move a repository's pull
request checks, run `slopcop workspace move <name>` in a checkout, or turn the
setting on in the workspace that should run them and off in the one that does,
in each repository's **Settings**; see
[Pull request checks have their own workspace](/account/workspaces/#pull-request-checks-have-their-own-workspace).

## Block a merge on it

SlopCop never changes branch protection. To keep a pull request with new
findings from merging, a repository admin adds **SlopCop** as a required
status check in the branch's protection rule or ruleset. A neutral check
counts as passing for GitHub, so an incomplete check does not block a merge on
its own; read its details before merging.

## Pull requests from forks

A fork's pull request is checked when its author is an owner, member, or
collaborator of the repository. Anyone else's gets a neutral check saying it
was not checked, so the repository does not run checks for outside
contributors without asking.

## When a push is not checked

| Check says | What to do |
| --- | --- |
| SlopCop isn't connected for this repository | No workspace checks the repository's pull requests. Connect GitHub to a workspace and turn on **Check pull requests** for the repository. Once GitHub is connected, a repository SlopCop hasn't checked in the last 90 days gets no such check: leaving it out keeps its pull requests quiet. |
| From outside the repository | A fork by someone who is not an owner, member, or collaborator. |
| A bot opened this pull request | The workspace leaves bots' pull requests unchecked, as a new one does. The workspace owner turns on **Check pull requests opened by bots**; see [Pull requests opened by bots](#pull-requests-opened-by-bots). |
| The change is too large | A check takes at most 4 MiB and 2,000 files, and GitHub must produce the diff. Split the pull request, or run `slopcop check` on part of it. |
| The change cannot be checked | The diff touches a path a check refuses, such as one outside the repository. |
| GitHub did not return the change | Push again or re-run the check. |
| Skipped: this workspace has no checks left | The workspace's plan has used its changes this month and has no change credits it may spend, or is paused. A neutral result on GitHub (skipped on GitLab, stopped on Bitbucket), never a failure; on GitLab a skipped status blocks a merge only if the project does not consider skipped pipelines successful. A workspace owner changes the plan on the Credits page, or buys change credits or raises the spend cap there, whichever the page shows is short (Free moves to a paid plan), then re-runs the check. See [Plans](/account/credits/#when-the-changes-run-out). |
| The repository is turned off | A workspace owner turns it on in **Repositories**. See [Repositories](/account/repositories/). |
| At its limit | Re-run the check later, or raise the workspace's limit. |
| Need turning on again | The person who turned it on no longer manages the workspace. A manager turns **Check pull requests** on again. |
| A rule in .slopcop/policies is invalid | The [repository rules](/checks/repository-rules/) cannot be used: two declare the same id, one declares an id SlopCop reserves, or there are more than 256. Run `slopcop check` locally to see why. |
| The repository is over the size limit | SlopCop checks repositories of at most 50,000 files and 512 MiB, on every plan. Every file counts, not only source; move large generated or data files out of the repository. |

Binary files are left out of the change: their content is not in GitHub's
diff, and a binary file holds no finding's line.

## GitLab merge requests

Turn on merge request checks for a GitLab.com project, and every merge request
opened, reopened, or pushed to is checked as a pull request is on GitHub: the
same change, the same rules, and the same threshold. The result is a commit
status named **SlopCop** on the merge request. Self-managed GitLab is not
supported.

### Turn it on

1. Connect GitLab.com to the workspace from its settings in the web app, as a
   member with the **Maintainer** role on the project. SlopCop reads the
   project, adds its webhook, and sets the status through this connection. See
   [Private repositories](/account/private-repositories/#gitlabcom-and-bitbucket-cloud).
2. Check the project once so that it joins the workspace: run `slopcop check`
   in a checkout of it. A private project needs a login approved with GitLab:
   run `slopcop login` and sign in with GitLab on the approval page.
3. Wait for SlopCop's webhook. Within ten minutes of the project joining the
   workspace, SlopCop adds a webhook to it on GitLab. Until then the
   repository's **Settings** say the webhook isn't on the project yet. If it
   is still missing after that, disconnect GitLab and connect it again as a
   Maintainer of the project.
4. In the web app, open the repository's **Settings** and turn on **Check
   merge requests**. A workspace owner or manager can change it.

![The Merge requests section of a repository's Settings in the web app, with the Check merge requests box ticked.](/images/checks/gitlab-merge-request-setting.png)

The next merge request opened or pushed to is checked. One that was already
open is checked on its next push.

### What a merge request shows

GitLab shows the status in the merge request's pipeline widget, as a pipeline
with one job named **SlopCop** in the stage `external`. Hover over the job to
read the status's one line, such as "2 new findings". Click it to open the
check's page in SlopCop.

![A GitLab merge request's pipeline widget saying the pipeline failed, with the stage external open on one failed job named SlopCop.](/images/checks/gitlab-merge-request-status.png)

| Status | Meaning |
| --- | --- |
| Pending, "SlopCop is checking this change" | The check is running. |
| Passed, "No new findings" | Every rule completed for the files the merge request changes, and it adds no finding. |
| Failed, "N new findings" | The merge request adds findings. The check's page in SlopCop lists them. |
| Skipped, "Incomplete" | Some rule could not finish for the changed files. Not a pass. |
| Skipped, "Not checked: …" | SlopCop did not check this push, and says why. |
| Skipped, "Nothing checked: every changed file is excluded" | Every file the merge request changes is excluded from checks by `.bifrostignore` or `[check] exclude`. |

GitLab records the status as set by the member who connected GitLab, and the
repository's **Settings** name them.

Nothing is written on the merge request itself: no comment and no discussion
on a line. Findings are read on the check's page, which lists each new finding
with its severity, rule, file, and line.

![The check's page in SlopCop for a merge request: it reported 2 new findings, a warning and a note, each with its file and line, above a Check again button.](/images/checks/gitlab-merge-request-check-page.png)

### Check again, and ignore a finding

GitLab has no re-run for a commit status, so the check's page has **Check
again**. It checks the merge request's current commit from the start, and the
status goes back to pending until the check answers. Any member of the
workspace who can read the repository can use it.

[Ignoring a finding](/checks/false-positives/) in SlopCop sets the status
again within seconds, from the check that already ran: nothing is checked or
charged again, and a failed status passes once no new finding is left.

### Block a merge on it

SlopCop never changes a project's settings. To keep a merge request with new
findings from merging, a Maintainer turns on **Pipelines must succeed** in the
project's merge request settings on GitLab. Whether a skipped status then
blocks a merge is GitLab's **Skipped pipelines are considered successful**
setting.

### More than one workspace

As on GitHub, when more than one workspace turns **Check merge requests** on
for the same project, the first to have turned it on checks its merge requests
and pays for those checks. A commit has one status named SlopCop, and only
that workspace sets it.

### What differs from GitHub

- **A fork's merge request gets no status.** It is checked when its author is
  a member of the project, and the result is in SlopCop only. Anyone else's is
  not checked.
- **Setting a status needs the Developer role.** If the member who connected
  GitLab cannot set one on the project, the check still runs and its result is
  in SlopCop only.
- **A project renamed or moved on GitLab** is followed when it is private. A
  public one is not checked until it is added to SlopCop again under its new
  name; its check says so.
- **The setting is changed in the web app.** `slopcop workspace move` moves
  pull request checks for GitHub repositories only.

The reasons a push is [not checked](#when-a-push-is-not-checked) are the same,
with GitLab in place of GitHub and "from outside the project" for a fork.

## Bitbucket pull requests

Turn on pull request checks for a Bitbucket Cloud repository, and every pull
request opened or pushed to is checked as one is on GitHub: the same change,
the same rules, and the same threshold. The result is a build and a report,
both named **SlopCop**, on the pull request. Bitbucket Data Center is not
supported.

### Turn it on

1. Connect Bitbucket Cloud to the workspace from its settings in the web app,
   as a member with admin access to the repository. SlopCop reads the
   repository, adds its webhook, and writes the build and the report through
   this connection. See
   [Private repositories](/account/private-repositories/#gitlabcom-and-bitbucket-cloud).
2. Check the repository once so that it joins the workspace: run
   `slopcop check` in a checkout of it. A private repository needs a login
   approved with Bitbucket: run `slopcop login` and choose **Sign in with
   Bitbucket** on the approval page before you approve.
3. Wait for SlopCop's webhook. Within ten minutes of the repository joining
   the workspace, SlopCop adds a webhook to it on Bitbucket. Until then the
   repository's **Settings** say the webhook isn't on the repository yet. If
   it is still missing after that, disconnect Bitbucket and connect it again
   as an admin of the repository.
4. In the web app, open the repository's **Settings** and turn on **Check
   pull requests**. A workspace owner or manager can change it.

The next pull request opened or pushed to is checked. One that was already
open is checked on its next push.

### What a pull request shows

Bitbucket lists the build among the pull request's builds, with the check's
one line, such as "4 new findings". Click it to open the check's page in
SlopCop.

![The builds panel of a Bitbucket pull request: 1 of 1 build failed, a build named SlopCop with 4 new findings.](/images/checks/bitbucket-pull-request-build.png)

| Build | Meaning |
| --- | --- |
| In progress, "SlopCop is checking this change" | The check is running. |
| Successful, "No new findings" | Every rule completed for the files the pull request changes, and it adds no finding. The report passes. |
| Failed, "N new findings" | The pull request adds findings. The report lists them and marks each on its line. |
| Stopped, "Incomplete" | Some rule could not finish for the changed files. Not a pass, and there is no report. |
| Stopped, "Not checked: …" | SlopCop did not check this push, and says why. |
| Stopped, "Nothing checked: every changed file is excluded" | Every file the pull request changes is excluded from checks by `.bifrostignore` or `[check] exclude`. |

The report is under the pull request's **Reports**. It gives the number of new
findings and one annotation for each, with its severity, its message, and its
file and line, up to 1,000 a report.

![The SlopCop report on a Bitbucket pull request: 4 new findings, listed as one medium and three low annotations with their files and lines.](/images/checks/bitbucket-pull-request-report.png)

Bitbucket also shows each annotation in the pull request's diff, under the
line it is about.

![A Bitbucket pull request's diff with two SlopCop annotations under the lines they are about: a medium one about dynamic evaluation and a low one about a print call.](/images/checks/bitbucket-pull-request-annotations.png)

SlopCop writes no comment on the pull request. The check's page in SlopCop
lists the same findings, as it does for a
[merge request](#what-a-merge-request-shows).

### Check again, and ignore a finding

A Bitbucket build has no re-run, so the check's page has **Check again**. It
checks the pull request's current commit from the start: the earlier report is
removed and the build goes back to in progress until the check answers. Any
member of the workspace who can read the repository can use it.

[Ignoring a finding](/checks/false-positives/) in SlopCop writes the build and
the report again within seconds, from the check that already ran: nothing is
checked or charged again, and a failed build passes once no new finding is
left.

### Block a merge on it

SlopCop never changes a repository's settings. To keep a pull request with new
findings from merging, a repository admin adds a merge check on Bitbucket that
requires the last commit's builds to pass. Whether an unmet merge check blocks
the merge or only warns depends on your Bitbucket plan.

### More than one workspace

As on GitHub, when more than one workspace turns **Check pull requests** on
for the same repository, the first to have turned it on checks its pull
requests and pays for those checks. The others write nothing on the pull
request.

### What differs from GitHub

- **A fork's pull request is not checked.** Nothing is written on it.
- **Findings are annotations, not comments.** They are in the report and the
  diff, and on the check's page in SlopCop.
- **The report needs Bitbucket to accept it.** If Bitbucket refuses the
  report, the build is still written and the findings are on the check's page.
- **A repository renamed on Bitbucket** is followed when it is private. A
  public one is not checked until it is added to SlopCop again under its new
  name.
- **The setting is changed in the web app.** `slopcop workspace move` moves
  pull request checks for GitHub repositories only.

The reasons a push is [not checked](#when-a-push-is-not-checked) are the same,
with Bitbucket in place of GitHub.

## What it costs

A pull request is one change of the workspace's [plan](/account/credits/),
however many times it is pushed and checked: 8 checks are included, and each
further 8 count as one more. A `slopcop check` of its branch, before or after
the pull request opened, counts toward the same change. The repository itself
is free. See [Plans and what they cost](/account/credits/).

## Compared with CI

[Run checks in CI](/checks/ci/) runs the CLI in your own workflow, with
your choice of `--fail-on`, rules, and output formats. Pull request checks need
no workflow, token, or clone, and always use the CLI's defaults: every rule,
and the repository's threshold, else `--fail-on finding`.

## Compared with the push gate

A pull request check fails on any new finding, a `note` included, unless the
repository commits a threshold: `fail_on` in the `[check]` section of
`.slopcop/config.toml`, such as `fail_on = "warning"`. The
[push gate](/checks/exit-codes/#which-results-approve-the-tree) on your
machine blocks only findings at or above `gate.blockOn`, which defaults to
`error`, or to the repository's threshold when that is stricter. So without a
repository threshold, a tree with new notes or warnings is approved for push
and then fails its pull request check. The local check does say so: it exits
`1`, counts them in `advisoryFindings`, and warns on stderr. See
[The push gate and pull request checks](/checks/exit-codes/#the-push-gate-and-pull-request-checks)
for the three thresholds side by side and how to make them agree.
