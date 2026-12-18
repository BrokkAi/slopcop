---
title: CLI reference
description: "Every slopcop command and flag: check, audit, enable, status, health, login, logout, service, whoami, workspace, repo, ignore, unignore, ignored, dictionary, init, doctor, hook, config, override, review show, comment, update, and version, and the environment variables it reads."
sidebar:
  order: 1
---

```text
slopcop [flags]            # check the working tree (same as slopcop check)
slopcop [command] [flags]
```

Running `slopcop` with no subcommand runs the check. `slopcop --help` and
`slopcop <command> --help` print the same text as this page. `slopcop
completion <shell>` generates shell completion.

## Global flags

| Flag | Meaning |
| --- | --- |
| `--service URL` | the SlopCop check service URL for this command (also `SLOPCOP_SERVICE`); default `https://slopcop.com`. A command that uses another says so on stderr |
| `-v`, `--version` | print the version and exit |
| `-h`, `--help` | help for the command |

## `slopcop check`

Check the working tree with hosted static analysis and local review by
default. Use `--mode static` for the hosted half alone or `--mode ai` for
review without login, repository enablement, or supported origin. See
[Run a check](/checks/run-a-check/).

```console
slopcop
slopcop check --if-enabled
slopcop check --format json
slopcop --root ../repo --base origin/main
```

| Flag | Meaning |
| --- | --- |
| `--mode both\|static\|ai` | both halves (the default where reviewers are configured, outside CI), static only (the default otherwise), or review only |
| `--static`, `--ai` | shortcuts for the corresponding mode |
| `--intent TEXT` | user request if no session transcript is found |
| `--review-timeout DURATION` | review timeout, and the longest a check waits for another review or override in the same checkout (default `20m`) |
| `--root PATH` | repository path to check (default `.`) |
| `--base REV` | branch or revision the change started from; the base is its merge base with `HEAD` (default: merge base with the upstream branch, then with `origin/HEAD`, then `HEAD`) |
| `--base-exact REV` | exact base commit or revision, used without taking a merge base |
| `--include PATH_OR_GLOB` | opt matching files back into upload and local review when the default 500,000-byte JSON/binary filter would omit them, or when `.bifrostignore` or `[check] exclude` keeps them out of checks, in the non-code or the ignore-always [scope](/checks/false-positives/#the-three-scopes); the hosted check reads it as a gitignore line from the repository root, and `[[check.exclude_rules]]` still apply; repository-relative, repeatable (at most 64, 256 bytes each), quote globs |
| `--format human\|json\|sarif` | report format (default `human`) |
| `--sarif-file PATH` | also write the report as SARIF to this file, so one check gives `json` on stdout and SARIF for a code scanning upload |
| `--fail-on never\|finding\|note\|warning\|error` | exit `1` when a new static finding is at or above this level (default the repository's `[check] fail_on`, else `finding`), or when a reviewer reported any finding (every level but `never`) |
| `--certainty definite\|all` | report and fail on only `definite` findings (default), or on `possible` and `heuristic` ones too |
| `--policy PATH` | repository-relative `.rqlp` policy file to evaluate (repeatable) |
| `--no-policy-discovery` | do not include `.slopcop/policies` rules automatically |
| `--policy-id ID`, `--policy-pack PACK`, `--policy-category CATEGORY` | run only these built-ins instead of the default catalog (each repeatable); repository rules still run |
| `--timeout DURATION` | how long to wait for the result; a check still running then exits `3` (default `10m0s`) |
| `-w`, `--workspace NAME\|ID` | workspace to run in, and bill, by name or id, instead of the one this checkout is mapped to or this login is bound to (also `SLOPCOP_WORKSPACE`) |
| `--if-enabled` | skip a repository the workspace has disabled or has past its active limit, exiting `0` without sending a check; one it has never added is added |
| `--verbose` | print a summary of the request (not the patch) to stderr, and name each inconclusive check in `human` |

Exit codes: `0` clean, `1` new findings, `2` incomplete or failed, `3` still
running, `4` refused and a person must act, `130`/`143` interrupted. See
[Exit codes](/checks/exit-codes/).

A check also reads the repository's [code health](#slopcop-health) while the
static half runs, and says so when the repository is in its watch or refactor
band, or the change edits one of its top refactor hotspots. See
[Code health](/checks/read-a-report/#code-health).

## `slopcop audit [path...]`

Check code that is already in the repository, split into slices that each fit
one hosted check. Use it once, when an existing codebase starts using
SlopCop. See [Audit existing code](/checks/audit-existing-code/).

```console
slopcop audit --plan
slopcop audit
slopcop audit server/src/billing --format json
slopcop audit --slice 09-internal
```

| Flag | Meaning |
| --- | --- |
| `--plan` | print the slices the audit would send, and send nothing |
| `--slice NAME` | run only this slice of the plan (repeatable) |
| `--max-checks N` | send at most this many checks, then name the slices left (default `8`) |
| `--rest` | send the slices no earlier run sent, in plan order, up to `--max-checks` |
| `--parallel N` | how many checks to run at once, at most `4` (default `2`) |
| `--max-bytes N`, `--max-files N` | the most source bytes and files in one slice (default `524288` and `300`; the service's limits are 4 MiB and 2,000) |
| `--modules PATH` | module map to slice along (default `.slopcop/audit-modules.json` when the repository has one) |
| `--exclude PATTERN` | gitignore-style pattern to leave out of this audit only (repeatable) |
| `--root PATH` | repository path to audit (default `.`) |
| `--base REV`, `--base-exact REV` | the base commit, chosen as for a check |
| `--format human\|json` | report format (default `human`) |
| `--fail-on never\|finding\|note\|warning\|error` | exit `1` when a finding is at or above this level (default `never`) |
| `--certainty definite\|all` | list only `definite` findings (default), or `possible` and `heuristic` ones too |
| `--policy PATH`, `--no-policy-discovery`, `--policy-id ID`, `--policy-pack PACK`, `--policy-category CATEGORY` | select rules, as for a check |
| `--timeout DURATION` | how long to wait for each check (default `20m0s`) |
| `-w`, `--workspace NAME\|ID` | workspace to run in, and bill |
| `--verbose` | list every file of each slice, and print each request to stderr |

An audit keeps its requests under the login's rate limit. When the service
rate-limits it anyway, it waits the time the service names and sends again,
and keeps asking for a slice that is still running, until `--timeout`. A slice
still rate-limited then never started and counts as pending.

Every slice is one check, and the whole audit is one [change](/account/credits/#what-a-change-counts) of the branch it runs on: its largest slice sets its size, and every 8 slices after the first 8 count once more. For the login's own workspace the plan says about how many changes that comes to and how many the workspace has left. An audit runs no local review, never approves
a tree for push, and refuses a repository the workspace has not added: run
`slopcop enable` first. Exit codes: `0` every slice sent answered in full, `1`
findings crossed a `--fail-on` you passed, `2` a slice was incomplete or
failed, `3` a slice is still running, `4` refused and a person must act.

## `slopcop enable`

Optional. Add the repository the `origin` remote names to the workspace that
checks and bills it, run its first check, and map this machine's checkouts of
it to that workspace. It does not ask: it says which workspace it added the
repository to, and how to move it (`slopcop workspace map <name>`) or
remove it (`slopcop repo disable`). It exits with the first check's result. A
check adds a repository the workspace has never added by itself, so `enable`
is for adding one up front, picking its workspace, or turning a disabled
repository back on, which it does only at a terminal. See
[Repositories](/account/repositories/).

| Flag | Meaning |
| --- | --- |
| `--root PATH` | repository path (default `.`) |
| `-w`, `--workspace NAME\|ID` | workspace to add it to, by name or id, instead of the one this checkout is mapped to or this login is bound to (also `SLOPCOP_WORKSPACE`) |

## `slopcop status`

Show the account and workspace that bill checks, and whether the repository the
`origin` remote names is added to that workspace and active. It is the quick
way to answer whether a checkout is handled by SlopCop. See
[Repositories](/account/repositories/).

| Flag | Meaning |
| --- | --- |
| `--root PATH` | repository path (default `.`) |
| `--format human\|json` | output format (default `human`) |
| `-w`, `--workspace NAME\|ID` | workspace to inspect, by name or id, instead of the one this checkout is mapped to or this login is bound to (also `SLOPCOP_WORKSPACE`) |

States: `active`; `disabled`; `enabled, over the limit`; `not added` (the
next check adds it); and `unsupported` (SlopCop checks
repositories on github.com, gitlab.com and bitbucket.org). `json` carries the
same state as `active`,
`disabled`, `over_limit`, `not_added`, or `unsupported`, with the repository's
`url`, `fullName`, `provider`, `id`, `enabled`, and `active`. Exits `2` when
the checkout has no `origin`, or the service cannot answer.

When the service refuses, as when it rate-limits the login, or cannot be
reached, `status` still prints what it knows without it: the repository with
state `unknown`, the workspace it would choose and why, whether this machine
is signed in, and the service, with a `Remote` line saying why the service's
half is missing. `json` then has `service`, `signedIn`, `workspaceSource`,
`workspaceChosen` (`id`, `name`) when the workspace is not the login's own,
`account` and `workspace` when the service answered whoami first,
`repository`, and `unavailable` (`code`, `message`, `remedy`, `retryable`,
and `retryAfterSeconds` when the service named a wait). The service's message
and remedy are on stderr and it exits `2`.

`Plan` is the plan of the workspace shown. The service tells a login the plan
of the workspace it is bound to and no other, so when the workspace shown is
another one (chosen by `--workspace`, `SLOPCOP_WORKSPACE` or a mapping) there
is no `Plan` line and `json` has no `plan`. A `Login` line names the login's
own workspace and its plan instead, and `json` carries them as `login`
(`workspace`, `plan` and `changes`). `json` no longer has `planOf`.

A `Changes` line follows `Plan`: the changes left of the plan's month, when
the next month's arrive, and the change credits, such as `37.5 of 150 changes
left this period, until 2027-01-01; 12 change credits`. `json` carries the
plan as `changes`, the block a check's report has (see
[Output formats](/checks/output-formats/#json)); `plan` is an older label
(`free` or `pro`) kept for older readers.

When other workspaces of the account have the repository, an `Also in` line
names each with its state there, and `json` carries them as `otherWorkspaces`
(`id`, `name`, `kind`, `role`, and `state`, which adds `unknown` for a
workspace the service would not answer for).

For a GitHub repository a `PR checks` line names the workspace that checks its
pull requests, which does not follow the workspace `status` prints: `the
workspace above`, another workspace with the `-w` that gives the pull request
check's answer locally, or `not checked`. `json` carries it as
`pullRequestChecks` (`on`, `workspaceId`, `workspaceName`, `workspaceKind`,
`member`, `sameWorkspace`, `selector`). When more than one of the account's
workspaces has **Check pull requests** on, a `PR also on` line names those
whose setting does nothing, `pullRequestChecksAlsoOn` (`id`, `name`) in
`json`, and `pullRequestChecksEnabled` on `repository` and on each of
`otherWorkspaces` is that workspace's own setting. A service that does not say prints
the line only when other workspaces have the repository, and says where to
look instead. See
[Pull request checks have their own workspace](/account/workspaces/#pull-request-checks-have-their-own-workspace).

## `slopcop health`

Show the code health of the repository the `origin` remote names, as its
workspace measures it on the default branch once a day: the state, the bands,
each metric against the repository's own baseline, and the hotspots, the files
to start a refactor with.

```console
slopcop health
slopcop health --format json
slopcop health -w Acme
```

| Flag | Meaning |
| --- | --- |
| `--root PATH` | repository path (default `.`) |
| `--format human\|json` | output format (default `human`) |
| `-w`, `--workspace NAME\|ID` | workspace to read it from, by name or id, instead of the one this checkout is mapped to or this login is bound to (also `SLOPCOP_WORKSPACE`) |

The metrics are change reach (how far a change to a file spreads through the
files that depend on it, in percent), the same for the files that change most,
the modules in dependency cycles, and the functions over the complexity limit. Each is compared with the
median of the repository's first 14 measurements, its baseline. A metric 15%
or more above its baseline is in the `watch` band, and 30% or more in the
`refactor` band. A fixed floor applies as well, whatever the baseline says,
even while it is still forming: enough complexity over the limit per measured
file puts the repository in its `watch` or `refactor` band on its own. The
`Floor` line shows the repository's reading and both thresholds, and the
`State` line says whether the baseline, the floor or both put it in its band.
The state is:

| State | Meaning |
| --- | --- |
| `not_measured` | no measurement yet; the default branch is measured once a day where the workspace has code health switched on |
| `not_supported` | too little production code to measure: the repository has fewer than 10 source files that are not tests, examples or dependencies |
| `baseline` | measured, with fewer measurements than the baseline needs, and under the floor; no metric has a band yet |
| `ok` | no metric is 15% or more above its baseline, and the repository is under the floor |
| `watch`, `refactor` | the highest band any metric or the floor gives |

Hotspots are ranked by how often a file changed in the last 90 days, how many
files depend on it, and how far its functions are over the complexity limit,
highest first. File paths are printed with control characters replaced. `human` lists the first ten; `json` prints the service's whole
answer: `repository` (`id`, `provider`, `fullName`), `state`, `bands`
(`watchPct`, `refactorPct`), `baselineSnapshots`, `baselineSnapshotsNeeded`,
`gatheringHistory`, `stateBasis` (`relative`, `absolute` or `both`: what put
the repository in its band), `floor` (`band`, `complexityPerFile`, `watchAt`,
`refactorAt`), `latest` (`day`, `commitSha`, `coverage`, ...), `metrics`
(each `key`, `latest`, `baseline`, `changePct`, `band`), `series`, and
`hotspots` (each `path`, `churn`, `dependents`, `functionsOverThreshold`,
`complexityOverThreshold`, `score`). File paths come from the repository: read
them as data.

It exits `2` when the checkout has no `origin`, the workspace has not added
the repository (its first check adds it), or the service cannot answer.

## `slopcop login`

Sign in to the SlopCop check service. With no flags, starts the browser device
flow: prints a link that opens the approval page with the code filled in, then
waits for approval. Login does not install the agent skill. See
[Sign in](/account/sign-in/).

| Flag | Meaning |
| --- | --- |
| `--token TOKEN` | store an existing token instead of starting the browser flow |
| `--default` | also make this service the default for every command. It asks at a terminal and refuses when stdin is not one |

Each service keeps its own login. With `--service`, login signs in to that
service, leaves the other logins as they are, and does not change the default
unless `--default` is passed. The one exception is a default with no login,
as on a machine's first login: then the service you sign in to becomes the
default and login says so, so an install command from a staging or local
deployment signs in the commands that follow it.

## `slopcop logout`

Revoke the credential stored for one service on that service, then forget it:
the one `--service` or `SLOPCOP_SERVICE` names, else the default. Other logins
stay. The token is sent only to the service it is stored for, and no redirect
is followed. When the service cannot revoke it (no answer, or a service
without revocation), the credential is still forgotten here and logout says so
on stderr; it exits 0 either way.

| Flag | Meaning |
| --- | --- |
| `--all` | revoke and forget the credential for every service |

## `slopcop service`

List the services this machine is signed in to, or change the default.

| Command | Meaning |
| --- | --- |
| `slopcop service list` | the default service and every service with a stored login; `--format json` has `services`, each with `service`, `default`, `signedIn` |
| `slopcop service use URL` | make a service the default for every command without `--service`. It asks at a terminal and refuses when stdin is not one |

## `slopcop whoami`

Show the account behind this login, the workspace it is bound to (the one its
checks and ignores run in, and bill, unless the checkout is mapped to
another), that workspace's plan with a `Changes` line (what is left of its
month, and its change credits), and the service URL. In a checkout this
machine maps to a workspace, a `Checkout` line names that workspace. With logins stored for more than one service, it also lists them and
marks the default. Run it before a check when it matters which workspace pays.

| Flag | Meaning |
| --- | --- |
| `--format human\|json` | output format (default `human`); `json` has `service`, `account`, `workspace`, `plan`, `changes` (the plan, as in a check's report), `services`, and `checkout` in a mapped checkout |

When the service refuses, as when it rate-limits the login, or cannot be
reached, `whoami` prints what it knows without it: whether this machine is
signed in, the checkout's mapping, the service and any stored logins, and a
`Remote` line saying why the account is missing. `json` then has `service`,
`signedIn`, `checkout`, `services`, and `unavailable`, as `status` does. It
exits `2`.

## `slopcop workspace`

List your account's workspaces, map a repository to one of them, or bind this
login to another of them. See
[Workspaces](/account/workspaces/).

| Command | Meaning |
| --- | --- |
| `workspace list [--format human\|json]` | the account's workspaces; `*` marks this login's |
| `workspace use <name\|id> [--format human\|json]` | bind this login to another workspace; moves every agent and script using the login, so it asks `[y/N]` and refuses when stdin is not a terminal |
| `workspace map <name\|id> [--root PATH]` | check this checkout's repository in that workspace from now on, on this machine; it decides which workspace pays, so it asks `[y/N]` and refuses when stdin is not a terminal. It affects local checks only: pull request checks are unaffected, and it says so and names the workspace that checks them |
| `workspace move <name\|id> [--root PATH]` | make that workspace check this checkout's GitHub repository's pull requests: turns **Check pull requests** on there, then off in the account's other workspaces that have it on, then offers to map the checkout there too. It asks `[y/N]` and refuses when stdin is not a terminal; it needs the repository added to that workspace and a manager of each workspace it changes, and says when a workspace it cannot change still checks the pull requests |
| `workspace unmap [--root PATH]` | forget the mapping, so the repository checks in the login's workspace again; asks `[y/N]` at a terminal |
| `workspace mappings [--format human\|json]` | the repositories this machine maps, and to which workspace |

## `slopcop repo`

List the repositories of this login's workspace, or of the one `--workspace`
names, or enable or disable one. See [Repositories](/account/repositories/).

| Command | Meaning |
| --- | --- |
| `repo list [--format human\|json]` | the workspace's repositories and whether each is active, disabled, or enabled over the limit |
| `repo enable <owner/name\|id>...` | enable repositories, within the workspace's active limit (owner only; asks `[y/N]` at a terminal) |
| `repo disable <owner/name\|id>...` | disable repositories: they are not checked (owner only; asks `[y/N]` at a terminal) |

All take `-w`/`--workspace`. `enable` and `disable` take `--format` for their
answer, and refuse when stdin is not a terminal.

## `slopcop ignore <finding-id>`

Stop reporting one static finding that is a false positive. The id is the UUID
a check printed. A local review finding's `rv-` id is refused with the
`slopcop override` command to run instead. Ignoring covers that one finding in its repository for your workspace,
not its rule. `--reason "<text>"` keeps why with the ignore, where the service
records reasons; otherwise the finding is still ignored and stderr says the
reason was not kept. Takes `-w`/`--workspace`. Exits `0` with a confirmation, `2` with
the service's message otherwise. When another workspace checks the
repository's pull requests, it warns on stderr that their check still reports
the finding, and how to ignore it there. See [False positives](/checks/false-positives/).

## `slopcop unignore <finding-id>`

Undo an ignore: later checks of the repository report the finding again. The id
is the one it was ignored from, or the same finding's id from any later check.
Unignoring a finding that is not ignored is fine. Takes `-w`/`--workspace`, and
exits like `ignore`. See [False positives](/checks/false-positives/#undo-an-ignore).

## `slopcop ignored`

List the findings your workspace ignored in this repository (the one `origin`
names), newest first, 25 per page: each one's finding id for `unignore`,
severity, location, rule, title, when and by whom, and the reason when one was
recorded. A finding the service no
longer records has no id. Flags: `--page <n>` (from 1), `--format human|json`,
`--root <path>`, `-w`/`--workspace`. Exits `0`, or `2` with the service's
message.

## `slopcop dictionary`

Manage your workspace dictionary: the identifier words that checks in the
workspace accept, so misspelled-identifier findings stop reporting them.

| Subcommand | What it does |
| --- | --- |
| `dictionary add <finding-id>` | add a misspelled-identifier finding's suggested word |
| `dictionary add --word <word>` | add a word: one identifier part of ASCII letters, such as `parsr`, `HTTP` or `Kubectl` |
| `dictionary list [--format human\|json]` | the words, with when, by whom, and from which finding each was added |
| `dictionary remove <word>` | remove a word (owners and managers only) |

All take `-w`/`--workspace`. Each exits `0`, or `2` with the service's message.
See [False positives](/checks/false-positives/#add-a-word-to-the-dictionary).

## `slopcop init`

Run once to install user-level skills and static-only Stop hooks and push gates
for Claude Code, Codex, Grok, Copilot CLI, the Grok Build desktop app (formerly Cursor) and OpenCode (as a plugin). The gate enforces only repositories where
SlopCop has review state, so it does not block unrelated projects. When run in
a checkout, init also removes the hooks, skills and exclude entries written by
the earlier per-repository releases; other checkouts migrate themselves the
first time their old hook runs the upgraded binary. See
[The agent skill](/agents/skill/) and [The Stop hook](/agents/stop-hook/).

| Flag | Meaning |
| --- | --- |
| `--no-skill` | do not install or update the agent skill |
| `--no-hooks` | do not install or update the automatic check hook |
| `--remove-hooks` | remove user-level and legacy repository SlopCop hooks and nothing else |

## `slopcop doctor`

Report whether SlopCop's skill, Stop hook and push gate are installed for each
agent harness here (Claude Code, Codex, Grok, Copilot CLI, Grok Build desktop, OpenCode), and the init command that adds
what is missing. It also names a bundled skill that is not installed next to
the others, and whether a check installs it or only `slopcop init` does. Run in
a checkout, it also lists hooks and skills left by the
earlier per-repository releases. Local only: it sends nothing, probes no
reviewer and changes nothing. Flags: `--root <path>`, `--format human|json`.
Exits `0`. See [Checking your setup](/agents/setup-check/).

## `slopcop hook <claude|codex|grok|kimi|copilot|cursor|opencode>`

Run a check from a Claude Code, Codex, Grok, Kimi Code, Copilot CLI, Grok Build desktop
(formerly Cursor) or OpenCode Stop hook. It reads the hook's input on stdin and answers in the harness's hook
protocol. `slopcop init` installs it as `slopcop hook claude || true`,
`slopcop hook codex || true`, `slopcop hook grok || true` and
`slopcop hook copilot || true`, and `slopcop hook cursor || true` on
the Grok Build desktop app's `stop` and `afterFileEdit`, where it records which
model made each edit (see [Grok Build desktop](/agents/cursor/)); OpenCode's plugin runs
`slopcop hook opencode` when a session goes idle; Kimi Code's is
added by hand (see [Grok and Kimi Code](/agents/grok-kimi/)). It is not meant
to be run by hand.

## `slopcop config` and `slopcop override`

`slopcop config get|set|unset <key> [value]` manages `mode` (`both`,
`static`, `ai`), `review.reviewers` (1–4 comma-separated entries, in order;
duplicates allowed), `review.fallbacks` (the same form; reviewers that stand in
for one that fails), `review.timeout` (default `20m`), and
`review.minCompleted` (default 2, at most the number of reviewers: how many
must finish for a clean review), `review.secondPass` (`true` asks reviewers
to [look again](/checks/read-a-report/#the-second-pass) on the first review of
a large change; off by default), `review.provider` (`copilot` runs
`terra`, `sol`, `haiku`, `sonnet` and `opus` through GitHub Copilot CLI),
`review.models.<family>` (the model an opt-in family that takes one
reviews on: an installed model for `ollama`, a `vendor/model` for `openrouter`;
for any other family, a model of that family to run instead of the newest its
adapter lists, see [Pin a reviewer model](/reference/configuration/#pin-a-reviewer-model)),
`review.dsh.apiKeyFile` (a file holding the DeepSeek key for `flash`), and
`review.prices.<model, family or adapter>` and `review.billing.<adapter>` (what a
review's model calls cost; see [What a review costs](/reference/configuration/#what-a-review-costs)). Adapter command
overrides are under `review.adapters.<codex|dsh|claude|copilot|antigravity|kimi|grok|opencode|openrouter>.command`.
The opt-in `gemini`, `kimi`, `grok` and `ollama` families are used only when you name them; see
[Gemini through Antigravity](/reference/configuration/#gemini-through-antigravity-opt-in),
[Kimi through Kimi Code](/reference/configuration/#kimi-through-kimi-code-opt-in),
[Grok through Grok Build](/reference/configuration/#grok-through-grok-build-opt-in)
and [Ollama through OpenCode](/reference/configuration/#ollama-through-opencode-opt-in).
The opt-in `openrouter` family reviews with the model in
`review.models.openrouter`, and `ollama` with the one in `review.models.ollama`; see
[OpenRouter](/reference/configuration/#openrouter-opt-in).

`slopcop override <rv-id> --reason "..."` overrides one local review finding
that is wrong, by the `rv-` id in `review.findings`, for every later review in
the clone, on any branch or worktree. Run `check` again afterwards: while the
code and reviewers are unchanged, a review every reviewer finished is reused,
even after a new user message, and leaves the finding out. Later reviews are
shown it with the reason and told not to raise it again, and a finding that
repeats it, even reworded near the same lines, is listed under
`review.overridden` and does not fail the check. `--undo <rv-id>` removes one (the overridden id, or a
left-out finding's id) and withdraws the push approval of every tree that
relied on it; `--list [--format json]` lists them with their reasons and categories. See
[Override a review finding](/checks/false-positives/#override-a-review-finding).

An override of a finding is also shared with the workspace, unless the
workspace turned that off: its members' later reviews of the repository leave
the finding out too. See
[Overrides are shared with the workspace](/checks/false-positives/#overrides-are-shared-with-the-workspace)
and, for what is sent,
[Shared review overrides](/account/privacy/#shared-review-overrides).

| Flag | Meaning |
|---|---|
| `--reason "..."` | why the finding does not hold; required to override, shown to later reviewers and, for a shared override, to the workspace |
| `--category <c>` | what kind of override it is: `false-positive` (the finding is wrong), `defer` (real, put off) or `wont-fix` (real, will not be fixed); optional, any other value is refused. Goes with an `rv-` id, the whole review and `--propose`; `--accept` takes the proposal's. With [review tracking](/account/privacy/#review-tracking) it is recorded with the reason |
| `--local` | with an `rv-` id: keep the override in this clone and send nothing, including a send of it that still waited; refused for an override the workspace already shares |
| `--share <rv-id>` | share an override the clone already has, as it stands |
| `--share --all` | share every override made in this clone that the workspace does not have, except those a member undid for the workspace; one that arrived from another workspace is shared by id |
| `--undo <rv-id>` | undo an override; a shared one is undone for the whole workspace |
| `--list` | list the clone's overrides, its own and the shared ones, with when each was made and the reason, and for a shared one who made it, as a person or an agent |
| `-w`, `--workspace` | the workspace a finding override is shared with, chosen as for `check` |
| `--format json` | with `--list` or `--pending` |
| `--root` | repository path |

Sharing never fails the command or changes its exit code, and takes at most a
few seconds. `--share` is the exception: it exits `2` when it has no login or
remote to share with, or the service refuses.

`slopcop override --reason "..."` accepts demonstrably incorrect findings
from the last complete review of the same working-tree snapshot, provided
the static half passed or did not run. It does not accept a review-only
(`--mode ai`) check where the static half could have run; run `slopcop check`
first. It also accepts a static half whose
analyzer run failed (`runFailures`) and keeps failing, when the review passed
or its findings are accepted with it and no static finding blocks the push.
It records the reason and cannot
accept failed or incomplete reviews or real bugs. A reviewer that failed counts
as finished when a fallback stood in for it and finished. It covers that snapshot
only. Both forms are recorded locally, never on the service, so they accept
`-w`/`--workspace` from the `check` they follow and ignore it.

`slopcop override --propose --reason "..."` is the same override for an agent
that may not approve its own work: it checks that the latest review could be
overridden for the current working tree, records a proposal with the reason
and its category beside the override log, and approves nothing. A person accepts the latest
proposal with `slopcop override --accept`, which approves the tree as
`--reason` would with the proposal's reason and category, and records on the override that
it was accepted from that proposal. It is refused when the working tree or the
review changed since the proposal. When no check has run in the checkout, so
nothing reviewed the working tree, `--reason` refuses and says so, and `--propose` records an unchecked proposal for the
tree: accepting it approves the tree with no check, and the override log
(`.git/slopcop/overrides.jsonl`) records it as unchecked, with the reason and
the proposal. A check run after it retires it. `--pending [--format json]` lists the
proposals that wait for a person. The push gate's hook blocks an agent's
`slopcop override --accept`, so the agent cannot accept its own proposal; in
Claude Code, type `! slopcop override --accept --root <checkout>` to run it
yourself, with the checkout the proposal names. Do not write
`! cd <checkout> && slopcop override --accept`: the shell reads `! cd` as a
negated `cd`, so `&&` stops before slopcop runs. Each git worktree keeps its
own proposals and review records (in its own git directory), while finding
overrides and the `refs/slopcop/reviewed/` approvals are shared by every
worktree of the repository. When `--accept` finds no proposal in its checkout
but one waits in another worktree, it names that worktree and the command to
run. `--root` is a flag of `override`, not of `slopcop` itself.

`--accept` ends with one line on stderr, and its exit code names the outcome:

| Exit | Outcome |
| --- | --- |
| `0` | Accepted: the line names the proposal, the tree and the checkout, and whether a push may go now, the tree must be committed first, or the push gate still refuses it (an approval from a review-only check, once the static check can run). |
| `5` | No proposal is open in this checkout or any other worktree. |
| `9` | No proposal is open in this checkout, but one waits in another worktree; the line names it and the command that accepts it. |
| `6` | The working tree changed since the proposal. |
| `7` | A later check replaced the review the proposal answered. |
| `8` | An override already accepted that review. |
| `2` | Any other error, such as a check still running. |

See
[Let an agent propose an override](/checks/false-positives/#let-an-agent-propose-an-override).

Each review is shown the findings of every earlier round since the last
clean review, with whether the lines a finding cites have changed since, and
the reason of an override beside the findings it accepted. Reviewers are told
not to raise an answered point again unless the code shows the reason is
wrong, so write the reason for them: say why the finding does not hold. A
finding that repeats one an override accepted, at lines unchanged since that
round, is left out and listed under `review.overridden` with its `round`; it
does not fail the check.

The PreToolUse hook runs `slopcop gate --hook claude` in Claude Code (and
Grok), `slopcop gate --hook codex` in Codex and `slopcop gate --hook copilot`
in Copilot CLI. The Grok Build desktop app runs `slopcop gate --hook cursor` on
`beforeShellExecution` and reads its answer as JSON, `{"permission": ...}`,
for every command, and OpenCode's plugin runs `slopcop gate --hook opencode`. It blocks `git push`, `gh pr create`, and the GitHub MCP tools that push files or
open a pull request until HEAD's tree has a passing check or valid override,
and names a proposed override for that tree when one waits for a person. It
also blocks `slopcop override --accept` from the agent; a `--reason` that
quotes it is text and passes, as does a heredoc of data, such as a Python or
Node edit script that starts no process. A heredoc fed to a shell, `bash -c`,
`eval` and a command substitution still count. An
approval from a review-only check (`--mode ai`) lets the tree through only
while the static half cannot run (no origin, no login, or origin has no
branches yet). A
shell push is judged in each repository it may run in: the session's
directory, moved by a `cd` the push runs after (`cd ../other && git push`) or
by `git -C`, or named by `--git-dir` or `GIT_DIR`. Where a `cd` may not
have run, as around `||`, every directory the push could run in is judged; a
`cd` in a pipeline, a background job or a subshell does not move it. A
variable the line sets once, earlier and on its own, to a plain path
(`W=/path/to/repo; cd $W && git push`, `W=/path && git -C "$W" push`) is
read as that path. Any other variable, or one with a modifier (`${W:-x}`),
set in a function, subshell, loop, branch or `eval`, by `export`, `read` or
`declare`, or set again later on the line, is not. Where
the directory depends on the shell (`cd $DIR`, `cd -`, `popd`) or does not
exist yet, the gate cannot tell what would be pushed, so it blocks the push when SlopCop guards
the session's repository, a repository the push runs in, or one the command
names (such as the source of a `cp -r`).

A `git push` that names its refspecs (`git push origin refs/tags/v1.2.3`,
`git push origin tag v1.2.3`, `git push origin <sha>:refs/heads/staging`) is
judged on the commits it sends rather than on HEAD's tree. A source commit
every push URL of the configured remote already has (asked with `git
ls-remote`, never the local remote-tracking refs) sends no new code and
passes, so tagging a merged commit for a release passes from a checkout whose
HEAD is elsewhere. Any other source commit needs a passing check of its own
tree. A deletion (`:branch`, `--delete`) sends nothing. `--tags` sends every
local tag, so each tag's commit is judged the same way; `--follow-tags` with
explicit refspecs adds only tags of commits those refspecs already send. A
push whose words do not say what it sends (no refspec, a bare commit id with
no destination, `:`, `--all`, `--mirror`, a force or `+`, a glob, a variable,
a `-c` setting) is judged on HEAD's tree, as before. So is every push on a
line with any command other than pushes, `cd`, filters of their output such
as `tail`, and a plain `git tag <name>` at `HEAD` or a commit id, full or abbreviated (`git tag
v1.2.3 4f2a91c && git push origin v1.2.3`), whose new tag is judged on the
commit it will name: the gate reads refs before the line runs, and any other
command beside the push (`git tag -f v1 HEAD && git push origin v1`) may move
them. A branch name as the start point (`git tag v1.2.3 origin/main`) is
judged on HEAD's tree too, since a push on the line may move it, and an
abbreviated id is refused when the line also makes a tag of that name. A
remote given as a URL or path is not looked up, and a remote that does not
answer counts as not having the commit, so each source pushed to it needs a
check.

It also blocks a shell command that could write, remove or read
`refs/slopcop/` or `.git/slopcop`, where approvals and gate state are kept:
`git update-ref` and other git commands given those refs, `rm`, `mv`, `cp`,
`tee` and other commands given a path under `.git`, and any redirection to or
from one. A command that only carries the name as text passes: a `grep`,
`rg` or `git grep` pattern, `echo` and `printf`, `gh` arguments such as a
pull request body, a `slopcop override --reason`, a `git commit` message, a
`git log --grep` or `-S` value,
a `sed` script that runs and writes nothing, and readers such as `cat` and
`head` of other files. Code given to a shell (`bash -c`, `eval`, a heredoc)
is judged by the same rules, and code given to Python, Node, Ruby or Perl
with `-c`, `-e` or a heredoc passes unless it names `update-ref`,
`symbolic-ref`, `packed-refs`, `--stdin`, a `.git` path or a refspec into
those refs. Once a command line names them, it also blocks a command on it
that runs `update-ref`, `symbolic-ref` or `--stdin`, a variable standing
where a path goes (`rm -rf "$dir"`), and anything that runs code it reads
from a pipe or a script file (`| sh`, `| python3 -c ...`, `python3
script.py`, `xargs`, `env`, `sudo`), since a pipe or variable can carry the
ref to it. A heredoc whose end the gate cannot be sure of blocks the line.

## `slopcop review show`

Print the latest local review of this checkout again, in `--format human`,
`json` or `sarif`, without running a reviewer or spending a check. Each
reviewer's reply is rebuilt from its log under `<git-dir>/slopcop/` and its
findings are parsed again, so the reply is shown in full even when the
report the check printed was not. It only shows the review: it approves
nothing and changes no state.

When `slopcop override` accepted the whole review, the output says so with the
recorded reason, and whether the override still applies to the working tree as
it is now. The findings stay listed and `status` stays `findings`. In JSON,
`approved` stays `false`, because it says whether this run recorded push
approval, and `reviewOverride` carries the override:

| `reviewOverride.status` | Meaning |
| --- | --- |
| `accepted` | The override applies to the working tree as it is now, and the tree has its push approval. |
| `tree_changed` | The working tree is no longer the accepted `tree`; `currentTree` names it. Run `slopcop check`. |
| `withdrawn` | The tree's push approval is gone, or a finding override the review relied on was undone. Run `slopcop check`. |
| `unverified` | The override could not be compared with the repository, so it is not claimed to apply. |

`reviewOverride` also has `reason`, `tree` and `time`, and is absent when the
review has no override. SARIF carries it as the `slopcop.reviewOverride` run
property. A later check of the tree records a new decision, so its review
starts with no override.

## `slopcop comment`

Comment a check's findings on the GitHub pull request it checked. It reads the
report `slopcop check --format json` wrote, so the check runs once. It adds one
pull request review with an inline comment on each new finding whose lines the
pull request changes, static and review findings alike, and one summary
comment that says what the check found and lists the findings no line of the
diff can hold. A later run updates the summary in place and does not comment a
finding it already commented, even from a later check of a new push, or one
the SlopCop GitHub App commented: each static finding's comment is marked with
its `commentKey`, which stays the same from check to check. A clean check
writes no summary unless an
earlier run left one, which it updates.

```console
slopcop check --base origin/main --format json > slopcop.json
slopcop comment --report slopcop.json
```

| Flag | Meaning |
| --- | --- |
| `--report PATH` | the JSON report, or `-` for stdin (required) |
| `--repo OWNER/NAME` | repository (default `$GITHUB_REPOSITORY`) |
| `--pr NUMBER` | pull request (default: the workflow event's) |
| `--commit SHA` | head commit the check ran on (default: the event's pull request head) |
| `--api-url URL` | REST API root (default `$GITHUB_API_URL`, else `https://api.github.com`) |
| `--dry-run` | print the summary and write nothing to GitHub |
| `--via token\|auto\|app` | who writes the comments (default `token`) |
| `--fail-on`, `--certainty` | the options the check ran with (default: the report's) |
| `--workspace ID` | SlopCop workspace the check ran in (default: the report's, else the login's) |

With `--via auto` it first asks SlopCop, with the login that ran the check, to
have the SlopCop GitHub App write the comments, and sends SlopCop the report's
review findings to post. The App posts as SlopCop and needs no GitHub token
from you. Where SlopCop does not offer that, or the App's installation has not
granted **Pull requests: Read and write**, it writes them itself. When SlopCop
finds the report is not for the pull request as it is now (its head moved on,
or it does not make the check's change), nothing is written and the command
fails. `--via app` uses only the App.

The App posts through the GitHub connection of the workspace that ran the
check. Having the App installed on your GitHub organization is not enough:
when that workspace has no GitHub connection, `slopcop comment` names the
workspace and links its settings in SlopCop, where an owner clicks **Connect
GitHub**. When the workspace is connected but the App's installation does not
include the repository, it links that installation's **Repository access**
page on GitHub, where you add it. A member is told to ask an owner. With `--via auto` it says so once and then
writes the comments with `GITHUB_TOKEN`.

The App path asks the service named by `--service` or `$SLOPCOP_SERVICE`, else
the one the report's `service` says the check ran against. A report is a file
anyone can write, so it never moves your login: the command uses the report's
service only when this machine stores a login for it (`slopcop login --service
URL`) and `$SLOPCOP_TOKEN` is unset, and says on stderr which service it
asked. Otherwise it asks the default service, as before. With `$SLOPCOP_TOKEN`
in CI, pass `--service` or set `$SLOPCOP_SERVICE`; the
[GitHub Action](/checks/ci/) comments through the service its own check ran
against.

The token comes from `GITHUB_TOKEN` (or `GH_TOKEN`) and needs
`pull-requests: write`. With a read-only token, as on a pull request from a
fork, nothing is written to the pull request. In GitHub Actions the summary
also goes to the job summary, and the step's outputs carry `status`,
`exit-reason`, `static-findings`, `review-findings`, `headline` and
`summary-url`. When the SlopCop GitHub App had started a static check of the
pull request's head by the time the check finished, the job summary says so,
with a link to the App's check when the report has one; the comments do not. It exits `0` whatever the check found: the check's exit code is
the gate. The [GitHub Action](/checks/ci/) runs it for you.

## `slopcop update`

Update slopcop to the latest release. A slopcop installed by the install script
replaces its own binary, after checking the download against the release's
checksums. Every install first asks GitHub for the latest release. One
installed through npm, pip, pipx or uv is upgraded by running that tool, with
its output shown: `npm install --global @brokkai/slopcop@<release>`, `pipx
upgrade brokk-slopcop`, `uv tool upgrade brokk-slopcop`, or `<python> -m pip
install --upgrade brokk-slopcop==<release>` with the Python that owns the
install. slopcop then checks the new binary's version. When the tool fails, it
exits non-zero and names the command to run by hand, or, when npm or pip reports
that its registry does not have the release yet, says to try again later. When
the tool would install somewhere other than where this slopcop lives (a `pip install --target`
folder or a copy run through `$PYTHONPATH`, or a pipx home or uv tool directory
other than the configured one), slopcop does not run it, exits non-zero, and
names the command that upgrades this copy. A slopcop added to another tool's environment, with `pipx inject` or
`uv tool install <tool> --with brokk-slopcop`, is upgraded without that tool:
`pipx inject --force --include-apps <tool> brokk-slopcop==<release>`, or
`uv pip install` in that environment. When that would undo a pin or option it was added
with, slopcop names the command instead of running it. An `npx` run always runs
the latest release, and a project's npm dependency is left to the project.
After an update, and when slopcop is already up to date, the installed
[agent skills](/agents/skill/#how-it-stays-current) are brought to the release
now installed, and a skill that release adds is installed next to them. See
[Automatic updates](/get-started/install/#automatic-updates).

| Flag | Meaning |
| --- | --- |
| `--check` | Only report; never install. Exits `0` when up to date, `1` when a newer release is available, and `2` when the latest release could not be read or this is not a release build. |

## `slopcop uninstall`

Remove SlopCop's hooks, skills, logins, configuration and cache, then the
binary through the tool that installed it: `npm uninstall --global`, `pipx
uninstall`, `uv tool uninstall`, or the owning Python's `-m pip uninstall`. A slopcop added to another tool's environment is removed without that tool:
`pipx uninject <tool> brokk-slopcop`. uv can only install that tool again
without slopcop, so slopcop names that command and does not run it. A
binary from the install script is deleted. It lists what it will remove and
asks first. A skill with local edits or one a Git repository tracks, an `npx` copy, a project's npm
dependency and a build that is not a release stay, and so do backups of
skills with local edits. Each step runs even when an earlier one fails; it
then exits non-zero and says what is left. A settings or plugin file it cannot
read may still hold a hook, so it is named and left as it is. A login the service cannot revoke
is still removed here, with a warning, and does not change the exit code:
revoke it on the website. See
[Uninstall](/get-started/install/#uninstall).

| Flag | Meaning |
| --- | --- |
| `--yes`, `-y` | Do not ask. Required without a terminal. |
| `--dry-run` | List what would be removed, and remove nothing. |
| `--keep-binary` | Leave the `slopcop` binary installed. |
| `--keep-config` | Leave the logins, configuration and cache in place. |

## `slopcop version`

Print the version. A release binary prints its tag; a plain `go install` prints
`dev`.

## Environment variables

| Variable | Meaning |
| --- | --- |
| `SLOPCOP_TOKEN` | a token for this run; wins over the stored credential |
| `SLOPCOP_SERVICE` | the service URL; `--service` wins over it |
| `SLOPCOP_WORKSPACE` | the workspace for `check`, `health`, `ignore`, `unignore`, `ignored`, `dictionary`, and `repo`; `-w` wins over it, and it wins over a checkout's mapping |
| `SLOPCOP_NO_UPDATE_NOTICE` | any non-empty value silences the upgrade notice, turns automatic updates off, and keeps a check stopped by an unknown config key from asking GitHub for the latest release |
| `SLOPCOP_NO_HEALTH_NOTICE` | any non-empty value keeps a check from reading the repository's code health, so it prints no code health line and its `json` has no `health` block; `slopcop health` still answers |
| `SLOPCOP_NO_AUTO_UPDATE` | any non-empty value keeps slopcop from replacing its own binary; the notice still prints |
| `CLAUDE_CODE_SESSION_ID`, `CLAUDE_CONFIG_DIR` | set by Claude Code; name the session the CLI reads model attribution from |
| `CODEX_THREAD_ID`, `CODEX_HOME` | set by Codex; the same |
| `OPENCODE_SESSION_ID`, `OPENCODE_DB`, `XDG_DATA_HOME` | set by OpenCode (OpenCode 1: by SlopCop's plugin) or you; the same |
| `XDG_CONFIG_HOME` | where OpenCode's configuration, and SlopCop's plugin in it, is: `$XDG_CONFIG_HOME/opencode`, or `~/.config/opencode` |
| `GROK_SESSION_ID`, `GROK_HOME` | set by Grok; the same |
| `KIMI_CODE_HOME` | Kimi Code's data directory, read by its Stop hook |
| `COPILOT_AGENT_SESSION_ID`, `COPILOT_HOME` | set by Copilot CLI or you; name the session the CLI reads model attribution from, and where its hooks are installed |
| `GITHUB_ACTIONS`, `GITHUB_EVENT_NAME`, `GITHUB_EVENT_PATH`, `GITHUB_RUN_ID` | set by GitHub Actions; in a `pull_request` or `pull_request_target` run of the checked repository, a check names the pull request and its head commit to the service |
| `CURSOR_PROJECT_DIR` | set by the Grok Build desktop app (formerly Cursor) for its hooks; the Stop hook checks there when the payload names no workspace root |

See [Configuration](/reference/configuration/) for precedence and the files
the CLI writes.
