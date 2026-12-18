---
title: Error codes
description: "The closed set of codes a failed check or command can answer with, what each means, whether it is retryable, and what to do."
sidebar:
  order: 3
---

A failed request prints the service's message, remedy, and any install or
top-up link verbatim. In `human`, nothing goes to stdout and stderr starts with
`slopcop: <code>:`; in `json`, stdout is
`{"status": "failed", "code": …, "message": …, "remedy": …, "retryable": …}`,
plus `installUrl` or `topUpUrl` when the service sent one. Retry only when
`retryable` is `true`. When the service names how long to wait, in a
`Retry-After` header, `human` adds a line saying so and `json` adds
`retryAfterSeconds`; sleep that long before retrying.

A check exits `4` when only a person can clear the refusal, and `2` otherwise.
The remedies name no client, so the CLI adds its own command after some, such
as `slopcop login` when the remedy is to sign in. The CLI itself answers
`repository_disabled` before sending a check of a repository the workspace has
disabled, and `active_repository_limit_reached` for one past the active limit.
Neither starts the local reviewers. A repository the workspace has never added
is added by the check.

## Sign-in

| Code | Exit | What to do |
| --- | --- | --- |
| `auth_required`, `auth_expired` | 4 | Sign in again with `slopcop login`, or set `SLOPCOP_TOKEN`. |
| `account_required` | 4 | The token is not tied to an account. Sign in from a browser where you are signed in to SlopCop. |
| `device_flow_disabled` | 2 | This deployment has no browser login; use `slopcop login --token`. |
| `browser_required` | 4 | Only the web app can do this, such as enabling a private Bitbucket or GitLab repository. |

## Repository access

| Code | Exit | What to do |
| --- | --- | --- |
| `repo_not_indexed` | 4 | This login cannot check the repository: it is not public, and no App installation the login can use grants it. If the [GitHub App](/account/private-repositories/) is already installed on the owner, run `slopcop login` again: a login can use only the installations that existed when it was approved. Otherwise install the App with access to the repository, then sign in again. |
| `app_not_installed` | 4 | Install the SlopCop GitHub App on the repository's owner, at the printed `installUrl`. |
| `app_no_repo_access` | 4 | The App is installed but this repository is not selected for it. |
| `gitlab_not_connected` | 4 | The workspace has no usable GitLab connection for this private project: there is none, GitLab refused it, or it cannot read the project. A workspace owner or manager connects GitLab again in the web app. |
| `gitlab_login_required` | 4 | The GitLab project is not public and the login has no GitLab identity. Run `slopcop login`, sign in with GitLab on the approval page, and check again; see [Private repositories](/account/private-repositories/#gitlabcom). |
| `bitbucket_not_added` | 4 | The Bitbucket repository is not public and the workspace has not added it. Check it once with a login approved with Bitbucket (`slopcop login`, then sign in with Bitbucket on the approval page); after that any login in the workspace can check it. See [Private repositories](/account/private-repositories/#bitbucket-cloud). The answer is the same whether or not the repository exists. |
| `bitbucket_not_connected` | 4 | The workspace has no usable Bitbucket connection for this private repository: it is gone, Bitbucket refused it, or it cannot read the repository. A workspace owner or manager connects Bitbucket again in the web app. |
| `no_access` | 4 | Your account cannot read the repository, or has not authorized SlopCop with the provider. |
| `base_not_found` | 2 | The service's clone lacks the base commit; pass one origin has with `--base`. When the clone can tell why, a line after the remedy says so: origin's default branch was renamed and `origin/HEAD` still names the old one, or the base is not on origin's default branch, or origin has no branches yet, as before the first push of a new repository; that line gives the [way through the push gate](/checks/run-a-check/#the-first-push-of-a-new-repository). |
| `payload_too_large` | 2 | The change is over the service's limit, or the upload was refused with HTTP 413 before the service answered; the message gives the request's size. Keep generated or data paths out with `[check] exclude`, which also keeps them out of the upload, or check a smaller change. |
| `repository_too_large` | 2 | The repository itself is over the size limit: at most 50,000 files and 512 MiB, the same on every plan. Every file counts, not only source, so large generated or data files committed to the repository can push it over, except paths `.bifrostignore` or `[check] exclude` keep out of checks. After the remedy the CLI lists the base commit's largest paths, measured locally, and a `[check] exclude` snippet that leaves out the largest; see [Repository size](/checks/read-a-report/#repository-size). Or talk to us about an enterprise agreement for higher limits. |

## Workspace and billing

| Code | Exit | What to do |
| --- | --- | --- |
| `insufficient_credits` | 4 | The workspace's plan has no changes left this month and no change credits it may spend, or the plan is paused, so the static check of a new change does not run; see [Plans](/account/credits/#when-the-changes-run-out). A workspace owner changes the plan, or buys change credits or raises the spend cap, whichever the Credits page shows is short (Free moves to a paid plan), at the printed `topUpUrl` when there is one, or writes to support@slopcop.com. `slopcop audit` fails with this code. `slopcop check` does not: it reports the static half as skipped, with `code: no_checks_left`, and the local review still decides the result. See [Exit codes](/checks/exit-codes/#a-workspace-with-no-checks-left). |
| `repository_disabled` | 4 | The workspace has the repository disabled, switched off by a person or added past the active limit. Only a person turns it back on, on the Repositories page; an agent stops and reports it. `slopcop whoami` names the workspace. |
| `repository_add_unconfirmed` | 4 | The check reached a repository the workspace does not have without asking to add it, as a slopcop from before checks added repositories does. Update slopcop and check again; it adds the repository. See [Repositories](/account/repositories/). |
| `repository_not_allowed` | 4 | The workspace takes repositories only from the sources its owner or a manager listed under [Repository sources](/account/repositories/#where-a-workspaces-repositories-come-from), and this repository is not among them. Nothing was added, checked or charged. The message names the workspace and its sources. Check the repository in another workspace (`--workspace`; `slopcop workspace list` names them), or ask the workspace's owner or a manager to add its source. An agent stops and reports it. |
| `workspace_repository_limit_reached`, `active_repository_limit_reached` | 4 | The workspace is at its limit of repositories or active repositories. The owner chooses which stay active on the Repositories page, or unlocks the workspace. |
| `workspace_not_found` | 2 | Pick a name from `slopcop workspace list`, or pass the id. |
| `workspace_repository_not_found` | 2 | The repository is not in that workspace; `slopcop repo list` shows what is. |
| `owner_required` | 4 | Only the workspace's owner may do this. `--workspace` names the right workspace if the login is bound to another. |

## Findings

| Code | Exit | What to do |
| --- | --- | --- |
| `finding_not_found` | 2 | `slopcop ignore` or `unignore` got an id that is not from a check run in your workspace; use one a check printed. |

## Repository config

The CLI answers these itself, before anything is sent, when a check that
reviews finds a `[review]` key in `.slopcop/config.toml` that it does not
know. A newer slopcop may have added the key, and the check never reaches the
service, so the CLI asks GitHub whether a newer release is out. A static-only
check and the `Stop` hook review nothing, leave the table alone, and never
answer these.

| Code | Exit | What to do |
| --- | --- | --- |
| `config_needs_newer_slopcop` | 2, retryable once updated | A newer release is out and may have added the key. A slopcop that [updates itself](/get-started/install/#automatic-updates) has installed it by the time it answers, with `retryable: true`: run the same command again. Any other answers `retryable: false`, and the remedy names what upgrades it, `slopcop update` or the command of the npm, pipx, uv or pip install; upgrade, then run the same command again. |
| `config_unknown_key` | 2 | No release is newer than this slopcop, so none added the key: it is misspelled. Correct or remove it. When the CLI could not tell whether a newer release is out, the message says a newer slopcop may have added the key and the remedy says why it could not tell: the build is not a release, `SLOPCOP_NO_UPDATE_NOTICE` is set, or the lookup failed. `slopcop update --check` asks again. |

## Service

| Code | Exit | What to do |
| --- | --- | --- |
| `check_running` | handled | The analysis is still running. The CLI waits the `Retry-After` and asks again by the check's id until `--timeout`; then exit `3`. |
| `check_not_found` | handled | The service has no recent check with that id for this login. The CLI sends the change again. |
| `indexing_in_progress` | 2 | The service is still indexing the repository. Run the check again later. |
| `client_outdated` | 2 | This slopcop is older than the service accepts. [Upgrade](/get-started/install/#upgrade) and run the check again. |
| `rate_limited` | 2, retryable | Too many requests; wait `retryAfterSeconds` (the service's `Retry-After`), then retry. If it lasts, only a person may accept the tree: propose it with `slopcop override --propose`. |
| `service_unavailable` | 2, retryable | Retry; the service is unavailable. |
| `service_unreachable` | 2, retryable | The CLI answers this itself when a request gets no answer, such as when the network is down or the service's host does not resolve. A check asks again up to three times in a row first. The service may still have received the request. Check the connection and any proxy, VPN, or firewall, then run the same command again. |
| `review_busy` | 2, retryable | The CLI answers this itself when another review or override in the same checkout is still running after the review timeout. The check sent nothing and spent no static check. Run it again when the other one finishes, or raise `--review-timeout`. |

## Login polling

`slopcop login` handles these itself: `slow_down` raises the polling interval;
`authorization_pending` keeps waiting; `expired_token` and `access_denied` end
the login with a message. A retryable failure, a dropped connection, or a
proxy's `429`, `502`, `503`, or `504` keep the code valid and the CLI polls
again until the code expires.

Apart from the ones the CLI answers itself, the codes, messages, and remedies
are defined by the service, which the CLI never rewrites, so a newer service
can add a code: an unknown code exits `2`.
