---
title: MCP reference
description: "SlopCop's hosted MCP server and its tools: connect Lovable, Bolt, or any agent with no shell, with an agent token, and the instructions that make it check every change."
sidebar:
  order: 5
---

The agents inside app builders cannot run the CLI. Lovable's agent has no
shell, and Bolt's runs in a WebContainer, which cannot start the native
`slopcop` binary. Both let you add a remote MCP server as a connector, so
SlopCop serves the [Model Context Protocol](https://modelcontextprotocol.io)
from the service itself:

```text
https://slopcop.com/v1/mcp
```

Its tools are one more client of the same hosted check: the same findings,
ignores, rate limits, and [plan](/account/credits/) as `slopcop check` and
`slopcop ignore`. Any MCP client that can call a remote server over streamable
HTTP with a bearer token can use it the same way.

## What MCP leaves out

The MCP server runs the hosted static check only. It does not have what the
CLI does on your machine:

- **Local review.** Once `slopcop init` has picked reviewers, `slopcop check`
  also runs independent [reviewers](/agents/overview/#local-review) on your own
  model logins. Those run where the code is, so a remote server cannot start
  them.
- **The push gate.** In the agents it supports, such as Claude Code and Codex,
  `slopcop init` installs a hook that holds back the agent's `git push` and
  `gh pr create` until a check passes. Over MCP, checking every change is up to
  the agent's instructions.
- **The agent skill and `slopcop init`'s setup**, which teach an agent when to
  check and how to triage.

If your agent can run shell commands, as Claude Code, Codex, Cursor, Devin and
most coding agents can, use the CLI instead: see
[Agents overview](/agents/overview/). The MCP server's own instructions tell an
agent the same.

<!-- TODO: Lovable and Bolt end to end against the hosted endpoint is
BrokkAi/bifrost-service#992, still open. Recheck the connector steps below
once it lands. -->

## Before you start

- **The project is in a repository.** A check names the repository and the
  service applies the change in its own clone, so the app builder's project
  must be synced to GitHub, GitLab.com, or Bitbucket Cloud. Sending whole files
  instead of a diff, which an agent without git needs, and planning an
  [audit](#audit-existing-code) work only for GitHub repositories.
- **A private repository needs access.** On GitHub, the SlopCop GitHub App on
  the account or organization that owns it, with the repository selected; on
  GitLab or Bitbucket, the workspace's connection. See
  [Private repositories](/account/private-repositories/).
- **The workspace has the repository.** Any `slopcop check` in a checkout adds
  it, and so does `slopcop enable`; see
  [Repositories](/account/repositories/). The `check` tool can add it too, but
  only when the call sets `addRepository`, which the tool tells the agent to
  send only after you agree, since the workspace then pays for its checks.

## Make an agent token

The connector authenticates with a bearer token. Make a named **agent token**
on the workspace's settings page in the web app, for the workspace whose
plan the checks should count toward. The secret starts `slopcop_` and is shown once;
paste it straight into the connector.

An agent token acts only in the workspace it was made in, with its creator's
access there, and does not expire. It is made with the GitHub, GitLab, or
Bitbucket account you are signed in with, and the list says which; one made
with GitLab or Bitbucket stops working when that connection is revoked or
refused. The same page lists the workspace's tokens
with when each was last used, and revokes one: the next request with it is
refused. Removing a member from the workspace revokes their tokens. Treat a
token as a password.

The credential `slopcop login` stores also works as the bearer token, but a
token of its own for each app builder can be revoked without signing you out.

## Add the connector

<!-- TODO: menu labels come from the vendors' docs as of the MCP epic
(BrokkAi/bifrost-service#986); confirm them in each product. -->

**Lovable.** Under **Connectors**, add a **Custom MCP** server
([Lovable's guide](https://docs.lovable.dev/integrations/custom-mcp)). Set the
URL to `https://slopcop.com/v1/mcp` and choose bearer token (API key)
authentication with the agent token.

**Bolt.** Under **Connectors**, add a custom MCP server
([Bolt's guide](https://support.bolt.new/building/using-bolt/connect-mcp))
with the HTTP transport, the URL `https://slopcop.com/v1/mcp`, and bearer
authentication with the agent token. Turn it on for the project.

**Other MCP clients.** Point the client at the same URL with an
`Authorization: Bearer <token>` header.

Without a valid token every request answers HTTP `401`, so a connector's
connection test fails visibly instead of the tools failing later.

<!-- TODO: one-click MCP OAuth is BrokkAi/bifrost-service#991, not shipped.
Document the OAuth connection here once it is. -->

Connecting with OAuth instead of a pasted token is not available yet.

## The tools

| Tool | Takes | Does |
| --- | --- | --- |
| `check` | `repoUrl`, and the change as `patch` (a unified git diff), `files`, or `headCommit`; optionally `baseCommit`, `failOn`, `certainty`, `policyIds`, `policyPacks`, `policyCategories`, `auditPaths`, `include`, and `addRepository` | Checks the change, like `slopcop check`. |
| `check` | `checkId` (with the same `failOn` and `certainty`) | Waits for a check that is still running, without sending the change again. |
| `audit` | `repoUrl`; optionally `baseCommit`, `paths`, `exclude`, `slice`, `maxBytes`, `maxFiles`, `failOn`, `certainty`, and the `policy…` selections | Plans an audit of existing code, or checks one slice of it, like `slopcop audit`. |
| `ignore` | `findingId` | Ignores a false positive, like `slopcop ignore`. |
| `unignore` | `findingId` | Undoes an ignore, like `slopcop unignore`. |
| `ignored` | `repoUrl`, optionally `page` | Lists the repository's ignored findings, like `slopcop ignored`. |
| `status` | optionally `repoUrl` | Names the account and the workspace that pays, like `slopcop whoami`; with `repoUrl`, also whether the repository is active, like `slopcop status`. |
| `repositories` | nothing | Lists the workspace's repositories with their provider and state, like `slopcop repo list`. |
| `dictionary`, `dictionary_add`, `dictionary_remove` | `dictionary_add` takes `word` or `findingId`; `dictionary_remove` takes `word` | Reads and changes the workspace dictionary, like `slopcop dictionary`. |

Commands that act on your machine (`login`, `init`, hooks and the push gate,
`review`, `override`, `config`, `update`) are not tools, and neither are the
ones that change what the workspace pays for (`workspace use`, `repo enable`,
`repo disable`) or `comment`.

Send the change one of three ways:

- **`headCommit`**, when the agent can push: push the change and send its
  commit, and the service reads the change from GitHub, GitLab, or Bitbucket
  itself. Prefer it to a `patch` larger than about 20 KB, which is slow and
  easy for a model to corrupt. Without `baseCommit` it is checked against
  where it branched from the default branch.
- **`patch`**, a plain unified git diff (not base64).
- **`files`**, for an agent that cannot produce a diff, such as Lovable's: each
  entry is `{path, content}` with a file's full new text, or
  `{path, deleted: true}`. Files not listed are unchanged. GitHub
  repositories only.

Send exactly one of them.

`certainty` is `definite` (the default) or `all`, and `policyIds`,
`policyPacks`, and `policyCategories` pick built-in rules, as
[`--certainty` and `--policy-id`](/reference/cli/) do; the repository's own
rules still run. An agent that waits by `checkId` sends `failOn` and
`certainty` again, since they decide which of the stored findings the answer
lists.

`include` is [`slopcop check --include`](/checks/run-a-check/#what-is-sent):
gitignore lines naming paths the
repository's `.slopcop/config.toml` or `.bifrostignore` leaves out that this one
check should cover anyway (at most 64 lines of at most 256 bytes). The
repository left them out on purpose, so the tool tells the agent to send
`include` only after you ask for those files to be checked. The answer lists
the files it brought back, and rules your config excludes by name on those
files stay off. The `audit` tool takes no `include`.

An agent without git can leave `baseCommit` out. The service then checks
against the head of the repository's default branch and names that commit in
the answer. A change that does not apply there answers `base_out_of_sync`,
never a partial result; sync the project to its repository and check again.

A finished check returns the same answer as the [HTTP API](/reference/api/),
with at most 100 new findings listed and `unlistedNewFindings` counting the
rest. A refusal, and a check that is still running (`check_running`), come back
as a tool error with the code and a remedy, so an agent never reads either as
a pass. [Error codes](/reference/error-codes/) lists the codes a check
shares with the CLI.

Each check through MCP is recorded with the harness `mcp`, and nothing else
about the session.

## Audit existing code

A check covers a change. To check code already in a GitHub repository, as
[`slopcop audit`](/checks/audit-existing-code/) does, an agent calls `audit`
in two steps:

1. **Plan.** Without `slice`, `audit` checks nothing. It answers what is in
   scope, leaving out what `.bifrostignore`, `[check] exclude`, and the call's
   own `exclude` keep out, where the bytes are, and the slices, each with a
   name. With no `baseCommit` it plans the head of the default branch and
   names that commit.
2. **Run each slice.** Call `audit` again with the same arguments, that
   commit as `baseCommit`, and one slice's name as `slice`. Each slice is one
   billed check, so the tool tells the agent to say how many there are before
   running any.

A slice's check reports findings without failing (`failOn` is `never` unless
the call names one) and never adds the repository. `paths` narrows the audit
to directories or files; slices are 300 files and 512 KiB by default
(`maxFiles`, `maxBytes`).

To audit a few named files instead, send them as `auditPaths` on `check`,
alone or with a change. This works for any provider. Name about 300 files and
500 KB at most per call.

## Tell the agent to check every change

Add this to the instructions the app builder gives its agent for the project:

<!-- TODO: name the exact instruction settings in Lovable and Bolt once
BrokkAi/bifrost-service#992 has run there. -->

```text
This project is connected to SlopCop over MCP. After each change you make:
- Call the SlopCop `check` tool with the repository's URL as `repoUrl` and
  your change: as `headCommit` if you pushed it, as `patch` if you can produce
  a unified git diff, otherwise as `files` with each changed file's full new
  content. Leave `baseCommit` out unless you know the commit your change is
  based on.
- If it reports new findings, fix each one and call `check` again. If you are
  sure a finding is a false positive, call `ignore` with its id and tell the
  user why.
- If the answer is `check_running`, call `check` again with only the
  `checkId` it gave you. A running check is not a pass.
- If it is refused for any other reason, stop and tell the user the code and
  remedy. Never set `addRepository` unless the user has agreed to add the
  repository to the workspace, and never send `include` unless the user asked
  for excluded files to be checked.
```

## Ask before it builds what already exists

An app builder's agent cannot load the `slopcop-build-or-adopt`
[skill](/agents/skill/#build-or-adopt), so give it the short form in the same
project instructions:

```text
Before you build a new feature from scratch, consider whether a maintained
library or an existing service already does it, such as sign-in, payments,
dashboards, or sending email. If one clearly fits, tell me in one sentence
what it is and whether you recommend it. Wait for my answer before you add a
service, anything that costs money, or anything that sends my data elsewhere;
for an ordinary library, tell me which one you are adding. Name only a package
you have confirmed exists under that exact name. Say this once: if I choose to
build, build it.
```
