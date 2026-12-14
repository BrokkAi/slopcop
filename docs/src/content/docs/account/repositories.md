---
title: Repositories
description: "A repository's first check adds it to the workspace, and `slopcop enable` can add it up front. Listing, enabling, and disabling repositories, and the steps an agent cannot take."
sidebar:
  order: 3
---

```console
slopcop status                     # this checkout's repository, and whether the workspace checks it
slopcop enable                     # optional: add this checkout's repository now, and say which workspace
slopcop repo list                  # the workspace's repositories: active, disabled, or over the limit
slopcop repo disable acme/widgets  # stop checking one (owner only); name several to do them at once
slopcop repo enable acme/widgets   # turn it back on, within the workspace's active limit
```

`slopcop status` shows the checkout's repository (the one `origin` names),
whether it is added to the workspace, and its state, beside the account and
workspace that bill checks, and names any other workspace of yours that has
it, where its
[pull request checks](/account/workspaces/#pull-request-checks-have-their-own-workspace)
may run instead. `--root` names another checkout, `-w`/`--workspace`
another workspace, and `--format human|json` the output.

`repo list` takes `--format human|json`, as do `repo enable` and
`repo disable` for their answer. All three take `-w`/`--workspace` for another
workspace of the account.

## The first check adds a repository

Open your agent in a repository and let it check its change: a check of a
repository the workspace has never added adds it to the workspace the check
runs in (the one the checkout is mapped to, the login's, or the one
`--workspace` names), which then pays for its checks, and says
`added owner/name to "Workspace"` on stderr. An agent's checks and the Stop
hook add a repository the same way, so an agent is not stopped to ask.
Repositories are free; a check uses one of the workspace's free checks for the
month, and runs at no charge past those while paid plans are coming soon. A public repository works at once; a private one needs the
workspace's
[GitHub App, GitLab, or Bitbucket connection](/account/private-repositories/).

## `slopcop enable` (optional)

`slopcop enable` in a checkout does the same up front: it adds the repository
its `origin` remote names, runs the repository's first check, exits with that
check's result, and maps this machine's checkouts of it to the workspace, so
later checks run there whatever workspace the login is bound to. Use it to add
a repository before its first change, to pick its workspace with
`--workspace`, or to turn a disabled one back on.

It does not ask. It says which workspace it added the repository to and how to
undo that:

```console
$ slopcop enable
slopcop: added acme/widgets to "Acme team"; your agent's changes here are checked there from now on.
slopcop: wrong workspace? Run `slopcop workspace map <name>` here to check it in another (`slopcop workspace list` names them), then `slopcop repo disable acme/widgets --workspace "Acme team"` to remove it from "Acme team".
```

An account with one workspace gets the first line alone, ending with the
`slopcop repo disable owner/name` that undoes it. When another of your
workspaces already has the repository, `enable` says so first, since both
would then check and bill it.

A repository that is already active is left alone. One that is added but
disabled is enabled again, but only at a terminal: someone chose to disable
it, and an agent running with your login does not undo that. `slopcop status`
shows which of these a checkout is in.

A check does not turn a repository back on. One the workspace has disabled
exits `4` with `repository_disabled`, and one past the active limit with
`active_repository_limit_reached`; neither sends anything or starts the local
reviewers. An automatic check can pass `--if-enabled` to exit `0` and send
nothing instead. The agent skill uses it, and the Stop hook makes the same
check before it sends anything. When a check reports `repository_disabled`, the
workspace has the repository switched off, by a person or because it was added
past the active limit, so an agent following the skill stops and tells you:
only a person turns it back on.

`--add-repository` is no longer needed; a check still accepts it.

## Choose repositories from GitHub

Connecting GitHub to a workspace adds no repository. After connecting, the
workspace's settings list the repositories GitHub shares that your account can
use and the workspace doesn't have, with none selected, and you add the ones
you want. The list says which of your other workspaces already have each one:
workspaces can share one installation of the SlopCop GitHub App, and choosing
a repository adds it to this workspace only.

Later, **Choose repositories** on the Repositories page opens the same list.
Only the person who connected GitHub is offered it, since it shows what their
own GitHub account reaches. Anyone else adds a repository by checking it.

Giving the App access to another repository on GitHub adds it to no workspace.
It joins when someone chooses it or first checks it.

When the workspace's
[pull request default](/checks/pull-requests/#the-first-check) is on and an
owner or manager does the choosing, pull request checks come on for the
repositories they add. The list says so first.

GitLab and Bitbucket have no such list: their repositories join with their
first check.

## Where a workspace's repositories come from

A workspace's owner or a manager can list the sources its repositories may
come from, on the **Repository sources** tab of the workspace's settings in
the web app. Each line is a provider and an owner, such as `github:acme`, or a
provider, owner and name, such as `gitlab:acme/platform-*`, where `*` stands
for any characters. An empty list, the default, takes repositories from
anywhere.

Once the list has an entry, SlopCop adds no other repository to that
workspace: not from a check, `slopcop enable`, a provider connection, the web
app, or an agent's MCP check or audit. Such a check exits `4` with
`repository_not_allowed`; its message names the workspace and its sources, and
nothing is added, checked or charged. Check the repository in another
workspace with `--workspace` (or `slopcop workspace map` in the checkout), or
ask the workspace's owner or a manager to add its source.

Setting the list removes nothing. A repository the workspace already had keeps
being checked; the Repository sources tab lists it as from elsewhere, with a
button for the owner to disable it.

## Active and disabled

Every repository a workspace has is **active** or **disabled**. Repositories
are free ([Credits](/account/credits/)); a disabled one is not checked, and
keeps its reports, findings, and settings. A check of a disabled repository
answers `repository_disabled`; `slopcop whoami` names the workspace that
disabled it.

Only the workspace's owner enables or disables. An agent or CI job runs with
your login, and the service cannot tell it from you, so both stay steps you
take yourself: `repo enable` and `repo disable` ask a `[y/N]` question that
names the repositories and the workspace, and refuse when stdin is not a
terminal.

Both take several repositories, so cleaning up a workspace is one command and
one question:

```console
$ slopcop repo disable acme/widgets acme/gadgets -w "Acme team"
Disable these 2 repositories in "Acme team"? They will not be checked there.
  acme/widgets
  acme/gadgets
Disable all 2? [y/N] y
slopcop: disabled acme/widgets
slopcop: disabled acme/gadgets
```

A name that matches no repository in the workspace is reported, and the
question covers the rest. Each repository is changed in turn. One that fails
is reported, the rest are still changed, and the command then exits 2. With several, `--format json`
writes a list of the repositories it changed.

Names match without regard to case; when two providers have a repository of
the same name, pass the id the listing prints.

## Remove repositories SlopCop can no longer reach

When a workspace's GitHub, GitLab, or Bitbucket connection no longer reaches a
repository, for example because its access was taken away, the Repositories
page lists it for the workspace's owner as out of reach. The owner selects the
ones to remove and removes them together, with their records in this workspace.
There is no undo. Other workspaces keep theirs.

SlopCop never removes one by itself. A repository it can still reach is
deleted one at a time, from its settings.

## How many repositories

A workspace can have any number of repositories, and every enabled one is
checked: repositories are free and there is no limit on how many are active.

## What stays in the web app

Deleting a repository and its records, archiving a workspace, members, credits,
and turning [pull request checks](/checks/pull-requests/) on or off stay in the
web app. See [The web app](/account/web-app/). A repository's own rules live in
the repository itself; see [Repository rules](/checks/repository-rules/).
