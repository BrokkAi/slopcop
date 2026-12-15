---
title: Private repositories
description: "A private repository needs a connection the workspace owns: the SlopCop GitHub App, or a GitLab.com or Bitbucket Cloud connection. What the service can read, and the codes a missing connection answers."
sidebar:
  order: 4
---

A check sends the repository's URL and a patch; the service applies the patch
to the base commit in its own clone. For a public repository on GitHub,
GitLab.com, or Bitbucket Cloud that clone needs nothing from you. For a private
one the service must be able to read the repository, and your account must be
allowed to.

## GitHub

Install the [SlopCop GitHub App](https://github.com/apps/slop-cop) on the
account or organization that owns the repository, and select the repositories
it may read. The App asks for read-only access to contents and metadata; it
never writes to your repository's code. It can also post a **SlopCop** check
on pull requests, which needs its Checks permission (see
[Check pull requests](/checks/pull-requests/)), and optionally it can be
granted issues access so the web app can file findings as issues.

The workspace connects to the App from its settings in the web app. Connecting
adds no repository: you then
[choose which ones join](/account/repositories/#choose-repositories-from-github),
or let each join with its first check. Each member
who checks a private repository also authorizes SlopCop with their own GitHub
account once, so the service can confirm they may read it: a manager or owner
role in the workspace does not substitute for the member's own repository
rights.

A login sees the App installations that existed when you approved it. If the
App is installed after you sign in, run `slopcop login` again before checking.

| Code | Meaning |
| --- | --- |
| `app_not_installed` | The App is not installed on the repository's owner. Install it at the printed link. |
| `app_no_repo_access` | The App is installed but this repository is not selected. Add it in the App's settings on GitHub. |
| `repo_not_indexed` | This login cannot reach the repository through any App installation. If the App was installed after you signed in, run `slopcop login` again: a login can use only the installations that existed when it was approved. Otherwise install the App with access to the repository first. |
| `no_access` | Your account cannot read the repository, or has not authorized SlopCop. |

## GitLab.com and Bitbucket Cloud

A workspace connects a GitLab.com or Bitbucket Cloud account from its settings
in the web app, and the connection's read access decides which private
repositories its checks may use. Subgroup namespaces on GitLab are supported.
Self-hosted GitLab and Bitbucket Server are not supported.

Enabling or disabling a private GitLab or Bitbucket repository answers
`browser_required`: only the web app can change it.

The approval page of `slopcop login` lets you choose which identity approves
the login: GitHub, GitLab, or Bitbucket (see [Sign in](/account/sign-in/)).

### GitLab.com

Only a login approved with GitLab checks a project that is not public. Any
other login answers `gitlab_login_required`: run `slopcop login`, sign in with
GitLab on the approval page, and check again.

`gitlab_not_connected` means the workspace has no GitLab connection that can
clone the project: there is none, it needs to be reconnected, or it cannot read
this project. A workspace owner or manager connects GitLab again, with an
account that can read the project, in the workspace's settings. When the
workspace has no GitLab connection yet, a login approved with GitLab uses its
person's own when they may manage the workspace.

### Bitbucket Cloud

A check of a private Bitbucket repository, from `slopcop check` or the
[MCP `check` tool](/agents/app-builders/), is read and cloned through the
workspace's Bitbucket connection. SlopCop asks Bitbucket on every check that
the connection still reaches the repository. Which repositories a login may
check depends on how it was approved:

- **A login approved with Bitbucket** (see [Sign in](/account/sign-in/))
  checks the Bitbucket repositories its person can read. Its first check of a
  private one adds it to the workspace, with no visit to the Repositories page.
  If the workspace has no Bitbucket connection yet, the person's own is used
  when they may manage the workspace.
- **A login approved with GitHub or GitLab** carries no Bitbucket identity, so
  it checks a private Bitbucket repository only once the workspace has added it,
  which that first check by a Bitbucket login does. After that any login in the
  workspace can check it.

| Code | Meaning |
| --- | --- |
| `bitbucket_not_added` | The repository is not public and the workspace has not added it. Check it once with a login approved with Bitbucket: run `slopcop login`, sign in with Bitbucket on the approval page, and check again. |
| `bitbucket_not_connected` | The workspace's Bitbucket connection is gone, was refused, or cannot read this repository. Connect Bitbucket again in the workspace's settings. |
| `no_access` | The connection no longer reaches the repository, or a Bitbucket login's person cannot read it. |

## When a connection needs attention

When a connection's token expires or its permissions change, the web app's
Repositories page names the connection with a link to the workspace's settings,
since checks of that provider's private repositories can be refused until it is
reconnected.

## What the service reads

Read-only access to source. The service never builds or runs your code. Its
check is rule-based, with one exception: the similar-function check sends the
source of the repository's functions to an embedding provider, and each
function a change adds or edits, with the existing functions closest to it, to
a model. A finding carries the rule, severity, certainty, file, and line, with
no source excerpt. See [Data and privacy](/account/privacy/).
