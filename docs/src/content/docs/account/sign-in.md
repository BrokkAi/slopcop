---
title: Sign in
description: "The browser device flow, tokens for CI and agents, where the credential is stored, the service URL, and the order in which values are resolved."
sidebar:
  order: 1
---

```console
slopcop login                           # browser device flow
slopcop login --token "$SLOPCOP_TOKEN"  # existing credential, for CI and agents
slopcop logout                          # revoke and forget the stored credential for one service
```

The [one-command install](/get-started/install/#one-command) from Agent setup
signs in for you: the code in its address is a login approved for you in your
browser when you made the command, so neither of these is needed.

## The browser flow

`slopcop login` prints a link that opens the approval page with the code filled
in, plus the page and code to type in instead, and waits. Approve it in a
browser where you are signed in to [slopcop.com](https://slopcop.com), and only
if the page shows the code your terminal printed. Once approved, the CLI stores
the token and says so.

The login checks in, and bills, the workspace that was active in your browser
when you approved it. `slopcop whoami` names it; see
[Workspaces](/account/workspaces/).

The approval page asks you to sign in with GitHub, GitLab, or Bitbucket, and
the login checks with that account's access. A login approved with GitLab or
Bitbucket lasts as long as that connection does: when the provider refuses it,
or you revoke it, the logins and agent tokens made with it stop working. A
login approved with Bitbucket checks the Bitbucket Cloud repositories you can
read, private ones included; see
[Private repositories](/account/private-repositories/#bitbucket-cloud).

Login also installs the [agent skill](/agents/skill/) into every skills
directory whose harness is installed here.

## Tokens

`--token` stores an existing credential instead of starting the browser flow,
which is what CI and agent harnesses use. `SLOPCOP_TOKEN` in the environment
supplies a token for one run with no stored login at all, and wins over a
stored one whichever service the run talks to, so set it only alongside the
service that issued it.

A token is tied to the account and workspace it was approved in. Treat it as a
password: a check sends your working tree with it.

## Where the credential lives

The credential lives in `slopcop/config.json` under the user config directory
(`~/.config/slopcop/config.json` on Linux, `~/Library/Application
Support/slopcop/config.json` on macOS, `%AppData%\slopcop\config.json` on
Windows) and is written owner-only. It holds one login per service.
`slopcop logout` revokes the login for the default service, or the one
`--service` names, on that service and then deletes it from this machine;
`slopcop logout --all` does that for every one. Each token is sent only to the
service it was issued by, so a copy of it kept elsewhere stops working too. If
the service cannot be reached, or does not offer revocation yet, logout still
deletes the token here and says it could not revoke it: that token then keeps
working until it expires, 90 days after the login. Next to it the
CLI keeps the time of the last [upgrade notice](/get-started/install/#upgrade-notices)
and any [skill backups](/agents/skill/#local-edits-are-kept).

On Windows, a login does not always carry over between shells: PowerShell,
cmd, Git Bash and WSL can each resolve a different config directory, so an
agent's terminal may not see the login you made in your own, or may hold one
made before you installed the GitHub App. A check from that terminal then
reports the repository as not added. When a login or repository-access refusal
happens on Windows or in WSL, the CLI names the config file the shell read; run
`slopcop login` in the terminal the agent uses.

## The service URL

The service defaults to `https://slopcop.com`. `--service` or
`SLOPCOP_SERVICE` names another deployment, such as staging, for one command:

```console
slopcop --service https://staging.slopcop.com login
slopcop --service https://staging.slopcop.com
```

Each service keeps its own login, stored under its origin (scheme, host and
port). Signing in to one leaves the others signed in, and a login is only ever
sent to the service that issued it: a command against a service with no stored
login runs signed out and answers `auth_required`.

Signing in to another service does not change the default, unless the default
has no login, as on a machine's first login: then the service you sign in to
becomes the default, and login says so. This is how an install
command from a staging or local deployment leaves the CLI pointed at that
deployment. `slopcop service use https://slopcop.com` moves it back. To change
the default otherwise:

```console
slopcop --service https://staging.slopcop.com login --default
slopcop service use https://staging.slopcop.com
slopcop service list
```

Either one moves every command and agent on the machine, so both ask at a
terminal and refuse when stdin is not one. `service list` shows the default
and every stored login. Whenever a command talks to a service other than
`https://slopcop.com` it says `slopcop: using service <url>` on stderr, and
`login` names the service before the approval link. The
[Stop hook](/agents/stop-hook/#how-it-stays-quiet) says it once a session.

The CLI does not follow a redirect to another host or port, or from https to
http: the request carries your change, so it stops and names the address
instead. Pass that address to `--service` if it is the one you mean.

A config file from an older release, with one service URL and one token, is
read as a login for that service, which stays the default.

A deployment without a browser login answers `device_flow_disabled`; use
`--token` there.

## Precedence

| Value | Order |
| --- | --- |
| Service URL | `--service`, `SLOPCOP_SERVICE`, the default stored by `slopcop login --default` or `slopcop service use`, `https://slopcop.com` |
| Token | `SLOPCOP_TOKEN`, the login stored for that service |
| Workspace (`check`, `ignore`, `unignore`, `ignored`, `repo`) | `-w`/`--workspace`, `SLOPCOP_WORKSPACE`, the one the login is bound to |

## Accounts

An account is free. Sign up at [slopcop.com](https://slopcop.com) with an email
address and a password (a six-digit code proves the address), or with Google.
Once signed in you can add a passkey and turn on two-step verification in
Account settings. Every account owns one personal workspace; see
[The web app](/account/web-app/).
