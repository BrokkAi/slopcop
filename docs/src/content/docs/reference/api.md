---
title: HTTP API
description: "The routes the slopcop CLI calls on the service, with their request and response shapes. For anyone writing another client."
sidebar:
  order: 4
---

The CLI is the supported client, and its [source](https://github.com/BrokkAi/slopcop)
is the reference for the wire contract. This page summarizes the routes so
another client can be written. Every route takes a bearer token from
`slopcop login`, and with `--workspace` the workspace's id in the
`SlopCop-Workspace` header. The base URL is the service URL, `https://slopcop.com`
by default.

## Check

`POST /v1/check`

```json
{
  "repoUrl": "https://github.com/owner/name",
  "baseCommit": "0123456789abcdef0123456789abcdef01234567",
  "change": "<base64 git patch>",
  "selection": {"files": [".slopcop/policies/rule.rqlp"]},
  "failOn": "finding",
  "addRepository": true
}
```

`addRepository` is sent when the workspace has never added the repository, so
the check adds it. The CLI refuses a repository the workspace has disabled, or
has past its active limit, locally, before sending anything.
Run from an agent session, the request also carries an `attribution` object
with the harness, its version, the session id, and each model and effort with
the files it wrote. Run in a GitHub Actions pull request workflow, it carries a
`workflow` object naming the pull request and its full head commit, such as
`{"provider": "github_actions", "pullRequest": 12, "headCommit": "<40 hex>",
"runId": 4242}` (`runId` optional); a wait by id sends the same pair as
`workflowPullRequest` and `workflowHeadCommit`. Every check names the change
it belongs to when it can: `changeKey`, a hash of the workspace id and the
checked-out branch (32 lowercase hex digits, never the branch name; left out
on a detached HEAD, unless a pull request run's event names a branch of the
repository itself),
`defaultBranch` when the clone knows `origin/HEAD`, and,
in a pull request's GitHub Actions run, `pullRequestNumber`. A service from
before these fields refuses them, and the CLI sends the check again without
them. The service rejects any other field.

The response carries `status`, `baseCommit`, `applied`, `summary`, `findings`
(each with an `id` and `new`, `startColumn` and `endColumn` when the
analyzer gave a span, `message` when it observed more than the `title` says,
and `previouslyIgnored` naming the ignored
finding's id when the finding plausibly is one whose code changed, counted in
`summary.remappedIgnores`), `incomplete`, `inconclusive`, `inlineSuppressed`
and `directiveWarnings` when the check met a `slopcop: ignore` comment
(counted in `summary.inlineSuppressed` and `summary.directiveWarnings`), `failure` when
the analysis did not complete, `repositoryAdded: true` when the check added
the repository to the workspace, and `reusedFrom` (`name`, `startedAt`) when
another member of the workspace started the identical check that answered it,
and `pullRequestOverlap` (`pullRequest`, `headCommit`, `appCheckId`,
`appCheckUrl`, `message`) when the request named a workflow's pull request
head and the SlopCop GitHub App also started a static check of it. [Output formats](/checks/output-formats/) shows
the `json` rendering, which is this response plus `emptyChange` and
`skillUpdated` added by the CLI.

Every answer about a check carries its `checkId`. While the analysis runs, the
service answers `503` with code `check_running`, a `Retry-After` and the
`checkId`; the client then asks `GET /v1/check/{checkId}` (with `?failOn=` if
it set one), which waits for the same check without the change and answers what
the original request would. Only the token that started the check, in the same
workspace, can read it by id, for 24 hours; anything else answers `404
check_not_found`, and the client sends the change again. Sending the identical
request again also still attaches to the same analysis for an hour. Non-2xx responses carry `code`,
`message`, `remedy`, `retryable`, and optionally `installUrl` or `topUpUrl`.
See [Error codes](/reference/error-codes/).

The service's own limits apply: 300 checks per hour per token, and a body size
the service decides (`payload_too_large`).

## Ignore

`POST /v1/ignore` with `{"findingId": "<id>"}` answers
`{"findingId": "<id>", "status": "ignored"}`. Failures use the same closed
contract, including `finding_not_found`. 300 per hour per token.

## Unignore

`POST /v1/unignore` with `{"findingId": "<id>"}` answers
`{"findingId": "<id>", "status": "unignored"}`, also when the finding was not
ignored. The id may be the one the finding was ignored from or its id from any
later check of the repository. Failures are as for `/v1/ignore`.

## Ignored findings

`GET /v1/ignores?repoUrl=<url>&page=<n>` lists the findings the workspace
ignored in the repository `repoUrl` names (the URL a check sends), newest
first, 25 per page. `page` is optional, zero-based, at most 10000. It answers
`repository` (`fullName`), `total`, `page`, `pageSize` and `ignores`, each with
`id`, `policyId`, `findingId`, `title`, `path`, `startLine`, `severity`,
`ignoredAt` and `ignoredBy` (`username`, `displayName`, or null).
`findingId`, `title`, `path` and `startLine` are null when the finding is no
longer recorded. A repository the workspace does not have answers
`workspace_repository_not_found`.

## Shared review overrides

The overrides of local review findings a workspace shares for a repository;
see [Shared review overrides](/account/privacy/#shared-review-overrides). All
three routes take the workspace header the other account routes take.

`GET /v1/review-overrides?repoUrl=<url>` answers `sharing` (`on` or `off`),
`repository` (`fullName`), `overrides`, the active ones, newest first, at most
500, and `undone`, each with `key`, `undoneAt` and `undoneBy`. An override has
`key` (the `rv-` id), `finding` (`path`, `startLine`, `endLine`, `title`, and
optionally `priority`, `message` and `category`), `reason`,
`lineFingerprints`, `createdAt`, `createdBy` (`username`, `displayName`, or
null), `actor` (`kind`: `person` or `agent`, and optionally `harness`), and
optionally `checkId` and `cliVersion`. Both lists are empty when sharing is
off.

`POST /v1/review-overrides` with `repoUrl`, `key`, `finding`, `reason`,
`lineFingerprints`, `cliVersion`, `actor` and optionally `checkId` answers
`{"status": "shared"}` with the `override`, `updated` when the key was already
shared and its reason is replaced, `off` when the workspace turned sharing
off and nothing was stored, or `full` when the repository already has 500
shared overrides: nothing was stored, and the override stays in the clone.

`POST /v1/review-overrides/undo` with `repoUrl`, `key` and optionally
`cliVersion` and `actor` answers `{"status": "undone"}`, `not_shared` or `off`.

## MCP

`POST /v1/mcp` serves the same check, ignore, unignore, ignored, account, and
dictionary routes as [Model Context Protocol](https://modelcontextprotocol.io)
tools, plus an `audit` tool that plans an audit in the service, over
streamable HTTP with no session, for agents that cannot run the CLI. It takes
the same bearer token. See [Lovable, Bolt, and MCP clients](/agents/app-builders/).

## Account

| Route | Answer |
| --- | --- |
| `GET /v1/whoami` | `account`, `workspace` (`id`, `name`, `kind`, `role`, `current`), `plan` (`pro` or `free`), and `workspaces` |
| `POST /v1/workspace` with `{"workspaceId"}` | rebinds the login to that workspace |
| `GET /v1/repositories` | `repositories` (`id`, `provider`, `fullName`, `enabled`, `active`) with `activeRepositoryLimit`, `activeRepositories`, and `canManageRepositories` |
| `POST /v1/repositories/state` with `{"repositoryId", "enabled"}` | `{repositoryId, fullName, enabled, active}` |

Their failure codes add `account_required`, `workspace_not_found`,
`workspace_repository_not_found`, `owner_required`, and `browser_required` to
the check's.

## Device login

`POST /api/device` returns `deviceCode`, `userCode`, `verificationUri`,
`expiresIn`, and `interval`. `POST /api/token` with the device code returns
`202` while pending or `200` with a `token` once approved. The failure codes
are `slow_down`, `expired_token`, `access_denied`, and `device_flow_disabled`.
The approval page is `GET /device`, where a signed-in person enters the code.

## Versions

Every response names the service's newest CLI release in the
`SlopCop-Latest-Version` header. A client the service no longer accepts gets
`426` with code `client_outdated`.
