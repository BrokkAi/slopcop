---
title: Data and privacy
description: "Exactly what a slopcop check sends, what the service does with it, what it never does, and what an agent session adds."
sidebar:
  order: 7
---

## What the static half sends

- **The repository's URL**, canonicalized from the `origin` remote.
- **The base commit's hash.**
- **The patch**: one git patch from the base commit to the working tree. It
  can hold unpublished source and binary files, so review what your working
  tree holds before an agent checks it. Git-ignored files stay out, except
  selected `.slopcop/policies` rules.
- **Uncommitted files that look like credentials stay out**: a file not yet
  committed, untracked or newly staged, whose name says it holds a secret,
  such as a `.env*` file (`.env`, `.env.local`, `.envrc`), a `*.pem`,
  `*.key`, `*.p12` or `*.tfvars` file, an SSH private key (`id_rsa`,
  `id_ed25519`), `credentials.json`, `client_secret*.json`, `.netrc` or
  `.git-credentials`, or an `.npmrc`, `.yarnrc.yml` or `.pypirc` that carries a
  token or password, is left out of the patch and the review, and the check
  says which on stderr. Templates such as `.env.example` are sent. `--include`
  sends one anyway. The list catches common names, not every secret: a file
  you have already committed is sent as it is, and so is a secret inside an
  ordinary source file.
- **Large data is omitted by default**: changed `.json`, `.jsonl`, `.ndjson`
  and Git-detected binary files over 500,000 bytes on either side of the change
  are left out of the uploaded patch and captured local-review diff. Reports
  list the omitted files; their contents were not analyzed. Repeatable
  `--include` paths or globs opt selected files back in. See
  [Run a check](/checks/run-a-check/).
- **Excluded files stay local**: changed files `.bifrostignore` or
  `[check] exclude` keep out of checks are not uploaded, unless `--include`
  brings them back, which uploads the ones it matches and sends its patterns.
  The ones the repository's `[review]` table names, such as documentation in
  the non-code review scope, are still not uploaded: only the local
  reviewers, which run under your own accounts, read them. Those reviewers
  read files from a copy of the reviewed tree, so one may open any tracked
  excluded file there for context.
- **The policy selection** and the `--fail-on` level.
- **Which change the check belongs to**: the same hash of your workspace id
  and the name of the branch that was checked out that a tracked review sends
  ([Review tracking](#review-tracking)), and whether that branch is the
  default branch of `origin`, when your clone knows it (`origin/HEAD`). In a
  GitHub Actions run for a pull request of the checked repository, the pull
  request number too. The branch name itself is not sent. On a detached
  HEAD, as such a run usually checks out, the hash is of the head branch the
  run's event names when the pull request comes from a branch of the
  repository itself, and no hash is sent for one from a fork or outside such
  a run. The service keeps these with every check, whether or not your
  workspace tracks reviews, so it can count how many checks a change takes.
  It sends no review findings: those are sent only as
  [Review tracking](#review-tracking) and
  [shared review overrides](#shared-review-overrides) describe below.
- **The bearer token** of the login.

`slopcop --verbose` prints a summary of the request to stderr before it is
sent: the endpoint, the base commit, how many files and bytes the patch holds,
the fail-on level and any attribution. It does not print the patch.

## What a pull request workflow adds

Run in a GitHub Actions `pull_request` or `pull_request_target` workflow of
the checked repository, a check also sends the pull request's number and its
head commit, read from the workflow's event, and the workflow run's id when
GitHub sets `GITHUB_RUN_ID`. SlopCop
uses them only to note when the SlopCop GitHub App also started a static check
of that commit: in the workflow's job summary, and on the App check's page,
which links the workflow run. Run anywhere else, a check sends none
of it.

## What an agent session adds

Run by Claude Code or Codex, a check also sends which models wrote the change:
the harness and its version, the session or thread id as an opaque identifier,
and each model and effort with the repository-relative files it wrote. For the
static half, the CLI reads only those attribution fields from the session record
under `~/.claude` or `~/.codex`, not the conversation, tool input, or file
contents from the session. Run outside an agent, a check sends none of it. It is
analytics only, asserted by the client, and never decides a check or what it
costs.

## What local review sends

In default `both` mode or `ai` mode, each reviewer receives a prompt with the
captured diff, up to 256 KiB, and the user's intent, up to the most recent
64 KiB. Their models also see any repository files the reviewers read with
their tools, such as the rest of a diff that was cut short. The CLI obtains
intent from the current Claude Code transcript or Codex rollout when available,
then from `--intent`, else labels it `not available`. Reviewer adapters use your existing
logins to send these prompts to the chosen model providers: OpenAI through Codex
for GPT Terra, DeepSeek through dsh for DeepSeek Flash, and Anthropic through
Claude for Claude Haiku, Sonnet and Opus. If you name the opt-in `gemini` reviewer, they also go
to Google through Antigravity, whose web search SlopCop can detect but cannot
block ([details](/reference/configuration/#gemini-through-antigravity-opt-in)).
If you name the opt-in `kimi` reviewer, they also go to Moonshot through Kimi
Code ([details](/reference/configuration/#kimi-through-kimi-code-opt-in)).
If you name the opt-in `grok` reviewer, they also go to xAI through Grok Build,
using your `XAI_API_KEY`
([details](/reference/configuration/#grok-through-grok-build-opt-in)).
If you name the opt-in `ollama` reviewer, they go to your Ollama server. That
is this machine only while `OLLAMA_HOST` is unset or points at loopback; another
host receives the code
([details](/reference/configuration/#ollama-through-opencode-opt-in)).
If you name the opt-in `openrouter` reviewer, they go to OpenRouter and the
provider of the model you chose
([details](/reference/configuration/#openrouter-opt-in)).
Review results and logs stay under `<git-dir>/slopcop/`.
Use `--mode static` to avoid the local review and these provider requests.
The prompt carries the captured diff. Reviewers read repository content,
which is untrusted, and what a reviewer reads goes to its model provider.

- **Claude, DeepSeek and Copilot reviewers** read a temporary copy of the
  reviewed tree and its per-file patches, deleted when they finish. The copy
  leaves out Git-ignored files and the uncommitted files that look like
  credentials, so an untracked `.env` in your checkout is not in it. They may
  only read and search files: SlopCop refuses their requests to run commands,
  change files or fetch from the web, and a read or search they ask
  permission for when its path, with symbolic links followed, leads outside
  the copy. So a prompt in the change that steers a reviewer to a file in your
  checkout, or to one such as `~/.aws/credentials`, gets a refusal, with the
  exceptions below for reads that are never asked about.
  - SlopCop also gives Claude a rule that denies reads of your checkout, which
    holds even where your own Claude Code settings allow them. Those settings
    still apply elsewhere: if they allow reads of your home directory, a
    Claude reviewer can read `~/.aws/credentials`, and SlopCop is not asked.
  - Copilot reads its temporary directory without asking, so SlopCop gives it
    one of its own. On macOS it also reads `/tmp` without asking, so SlopCop
    starts it with rules that deny reads there. If your own temporary
    directory is in `/tmp`, Copilot's copy goes in your cache directory instead.
- **Codex reviewers** read a temporary copy of the reviewed tree and its
  per-file patches, deleted when they finish, with read-only shell commands
  under Codex's read-only sandbox, and SlopCop refuses any request to leave
  the sandbox. That sandbox stops writes and network access but on its own
  allows reads anywhere, so SlopCop also starts Codex with a permission
  profile that denies reads of your checkout and `CODEX_HOME`, and the
  reviewer's shell inherits only basic environment variables such as `PATH`
  and `HOME`. Codex's sandbox enforces that profile; SlopCop has verified it
  on macOS.
  - When the temporary directory is outside your home directory, as it is by
    default on macOS and Linux, the profile denies your whole home directory,
    which holds `~/.aws/credentials`, `~/.ssh` and Codex's own login.
  - When it is inside your home directory, as it always is on Windows, a
    denial of the home would deny the copy too, so the profile denies only
    the home's logins and keys: `.aws`, `.azure`, `.ssh`, `.gnupg`,
    `.config`, `.codex`, `.claude`, `.claude.json`, `.kube`, `.docker`,
    `.npmrc`, `.yarnrc`, `.yarnrc.yml`, `.pypirc`, `.netrc`, `_netrc`,
    `.git-credentials`, `.gitconfig`, `.terraform.d`, `.local`, `Library`,
    `AppData\Roaming`, `AppData\LocalLow`, and everything in
    `AppData\Local` apart from the path down to the copy. Other files in
    your home directory stay readable.

  A Codex reviewer can still read other files your user account can outside
  those directories, such as system files, other temporary files and mounted
  volumes, and the check says so when one runs. Choose other reviewers, or
  `--mode static`, where that matters.
- **Gemini, Kimi, Grok and Ollama reviewers** read a temporary copy of the
  reviewed tree, which is deleted when they finish, and are refused or stopped
  on a read outside it.
- **An OpenRouter reviewer** reads only the reviewed git tree, through
  SlopCop's own read-only tools.

SlopCop starts the adapters it installs with `npx` with npm's install scripts
turned off, so installing an adapter runs no package script. The Ollama
reviewer's opencode is the exception: its install script unpacks its binary.

### What the local review sends to SlopCop

SlopCop learns whether the local review ran and how many reviewers finished,
as described under [Whether the review ran](#whether-the-review-ran). Before a
review runs, the check also asks the service for the repository's shared
overrides, a request that carries only the repository URL. What the review
found stays on your machine, with two exceptions, each described below:

- **A finding you override.** When someone runs `slopcop override <rv-id>`,
  that override is shared with the workspace. Sharing is on by default.
- **The review's findings and what it used**, only when the workspace turned on
  review tracking, which is off by default.

**Never sent, by either:** the review prompt, the diff, the intent text, and the
reviewers' replies as written, transcripts, logs and stderr.

### Whether the review ran

SlopCop learns whether the local review ran and how many reviewers finished.
What they found stays on your machine, apart from a finding you override
([shared review overrides](#shared-review-overrides)) and what your workspace
asks for with [review tracking](#review-tracking).

Every check request says which halves the check runs. A check that runs only
the hosted half says why: no reviewers are set up, the run is in CI, an
agent's Stop hook made it, or you chose `static`. With that go the number of
reviewers set up on the machine and the CLI version. After a check that ran
both halves, the CLI sends three more facts: how many reviewers finished, how
many failed, and whether an earlier review was reused.

That is all of it. Which models or providers you use, the findings, how many
there were, and whether the review was clean are not sent. `--mode ai` sends none of
these facts. The service uses these facts to show you, in the
web app's setup checklist and in a `Setup:` line after a check, when the AI
review is not running, and to show a team's owners and managers which members
have run a check with it. There is no switch for this. A release from before
it sends none of it.

### Shared review overrides

`slopcop override <rv-id> --reason "..."` shares the override with the
workspace your checks of the repository run in, so every member's later reviews
of that repository leave the finding out too. This is on by default for every
workspace. Workspaces that existed before the CLI release that added it start
sharing overrides when their members upgrade to that release. An owner or
manager can turn it off in the workspace's settings, and
`slopcop override <rv-id> --reason "..." --local` keeps one override in the
clone and sends nothing.

Nothing is sent passively. An override is sent only when someone runs
`slopcop override` on a finding, or publishes one the clone already has with
`slopcop override --share`. Overrides made before that release, or with
`--local`, are not uploaded on their own. The command then sends:

- the finding's `rv-` id, its file path and line range, and its priority and
  category tag;
- its title, cut to 200 characters, and its message, cut to 500, each on one
  line, with fenced code and inline code over 40 characters removed first;
- your reason, on one line, through the same code filter, cut to 500
  characters;
- a fingerprint of each line the finding cited, at most 64: the first four
  bytes of a SHA-256 of the line without its surrounding white space. The lines
  themselves are not sent. The fingerprints let an override follow its lines
  when they move;
- the CLI version, the id of the check whose review reported the finding when
  there is one, and whether an agent harness ran the command and which
  (`claude-code`, `codex` and so on), else that a person did.

The code filter reduces the chance of sending quoted code or a secret but
cannot rule it out, since a reviewer's prose, or your reason, can quote either
in plain words. Use `--local` where that matters.

A finding that cites no file and line range is never shared: it stays in the
clone, and the command says so. The override of a whole review
(`slopcop override --reason` without an id) is never shared either.

`slopcop override --undo <rv-id>` of a shared override sends the `rv-` id, the
CLI version and the same agent-or-person note, and undoes it for the whole
workspace.

Before a check runs its local review, it asks the service for the repository's
shared overrides. That request carries the repository URL and nothing else. It
also sends any override or undo an earlier command could not deliver. It has
two seconds; when the service does not answer, the check uses the list it read
last and goes on. `--mode static` runs no review and makes no such request.
Without a login, or without an `origin` remote the service checks, nothing is
sent or read and overrides stay in the clone.

The service keeps a shared override with the account that made it, so members
see who overrode what: see
[Override a review finding](/checks/false-positives/#override-a-review-finding).

### Review tracking

Review tracking is separate from shared overrides and is off by default. A CLI
upgrade alone never turns it on: the CLI reports a review only when the answer
to that check says the workspace tracks reviews, and only for a check that ran
both halves, so `--mode ai` and a check whose static half did not finish report
nothing.

With tracking on, after printing the report the CLI sends the service, for that
check:

- **About the run:** the CLI version, the mode, a label for where the intent came
  from (never the intent), where the check was started (`cli`, the command
  line), the base and reviewed tree ids, and whether the review was reused. For each reviewer: its position, family, adapter and version,
  model, effort, status, why a failed reviewer failed (one word from a fixed
  list, such as `timeout` or `provider_error`; never its error text), duration,
  how well its reply followed the format, and
  how many findings it reported, including how many a standing finding override
  left out.
- **What each reviewer used:** how many prompts it was sent and how many ended
  without a token report, its input, cached, output and reasoning token
  counts, the cost its adapter reported (Claude Code and OpenRouter give one),
  Copilot's request multiplier for its model, whether those figures cover
  less than it used, and how its login pays (`metered`, `subscription` or
  `local`) when the CLI knows. This is so the workspace can see
  [what its reviews cost](/reference/configuration/#what-a-review-costs). The
  cost the CLI works out on your machine, and any price you set in
  `review.prices`, are not sent: the service prices the tokens itself. A
  reused review ran no model and sends no usage.
- **Which change it was:** a hash of your workspace id and the name of the
  branch that was checked out, so the reviews of one branch can be added up.
  The branch name itself is not sent, and nothing is sent for a detached
  HEAD. A hash of a common or guessable branch name can be matched by trying
  names, so treat it as an identifier, not a secret. The service makes that
  comparison itself for one purpose: it hashes the head branch of the pull
  requests it checks in the repository the same way, and counts a branch's
  reviews with the pull request whose hash matches. In a GitHub Actions run
  for a pull request of the checked repository, the pull request number is
  sent too, and the hash is of the pull request's branch, which the run's
  event names; for a pull request from a fork, only the number. With these goes
  a random id of the review run, so the same report arriving twice is counted
  once.

  These two items were added after review tracking itself. Since then every
  check also sends the change it belongs to, tracked or not
  ([What the static half sends](#what-the-static-half-sends)).
- **Findings a standing override left out:** each one's `rv-` id, the id of the
  override it matched, and whether it matched by text or by words; and the ids
  of the overrides the reviewers were told not to report. Their text is not sent.
- **Each finding that cites a file and lines:** its `rv-` id, priority, path, line
  range, title, message, and the optional category and API tags. Fenced code and
  long inline code are removed from the text first, and it is cut to 200
  characters for a title and 500 for a message. This reduces the chance of
  sending quoted code or a secret, but cannot rule it out, since a reviewer's
  prose can quote either. A finding that cites no place is sent with only its
  `rv-` id, priority and category tag, and no text.
- **Later commands:** `slopcop override` of a finding or a whole review, with your
  reason and its `--category` when you gave one, and `--undo`. An override of a finding made with `--local` is not
  sent.

**Never sent:** the review prompt, the diff, the intent text, and the reviewers'
replies as written, transcripts, logs and stderr.

Reporting is best-effort, with a limit of a few seconds. If it fails, the check's
output and exit code are the same, and `--verbose` says why on stderr.

## What the service does with it

The service applies the patch to the base commit in its own clone of the
repository and runs Bifrost over the files the change writes. The result is
kept so that an identical request within an hour attaches to the same analysis,
and so the workspace's Checks page can show what was found and ignored.

## What the SlopCop service never does

- **Never runs your code.** The analysis reads source as written. Nothing is
  built or executed.
- **Never sends your code to a language model, with one exception.** The
  hosted check is rule-based, except the similar-function check
  (`slopcop.similarity`), which runs by default. For that check the service
  sends function source to third-party providers. An embedding provider
  receives the functions the change adds or edits and, to index the
  repository, the functions in the rest of its source files, not only the ones
  the change touches. A model receives each changed function with the existing
  functions closest to it, to judge whether they should be combined. A vector
  index stores each function's embedding and location (file, name, and line
  range), not its source. The [privacy policy](https://slopcop.com/privacy)
  names the providers. Local reviewers send the diff to model providers under
  your own harness logins.
- **Never writes to your repository's code.** The GitHub App asks for
  read-only contents and metadata. What it writes is on the pull request:
  check runs for [pull request checks](/checks/pull-requests/), and, with
  Pull requests: Read and write, the comments the GitHub Action's
  [`comment-via: app`](/checks/ci/#comments-from-the-slopcop-app) asks it for.
  The optional issues permission is for the web app's issue filing, not
  checks.
- **Never puts source in a finding.** A finding carries the rule, severity,
  certainty, file, line, and message. The workspace's Checks page shows a
  private repository's examples only to members whose own connection can read
  it.
- **Never reads conversation for static attribution.** The local review
  reads the user's own messages from a Claude Code transcript or Codex
  rollout, when found, to provide intent. It does not read assistant
  messages for this purpose.

## What stays on your machine

- The credential, in `slopcop/config.json` under the user config directory,
  written owner-only. `slopcop logout` revokes it on the service it was
  issued by, then deletes it from this machine. If the service cannot be
  reached, logout still deletes it here and says the token was not revoked.
- The time of the last upgrade notice.
- Backups of a skill with local edits, under `skill-backups`.
- The Stop hook's record of the last check in a session, so it does not resend
  a check whose result the session already has.

[Sign in](/account/sign-in/) names the config directory on each platform.
