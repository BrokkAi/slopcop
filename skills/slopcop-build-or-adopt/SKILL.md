---
name: slopcop-build-or-adopt
description: Before building something new, consider whether a maintained library, open-source project or hosted service already does it, and say so once, briefly, when one clearly fits. Use when planning or about to start a new feature, subsystem, integration or internal tool, or when the user asks whether something already exists, whether to build or adopt, or for the trade-offs of a library or tool. Not for bug fixes, refactors or small changes.
---

# Build or adopt

People who build software with an agent, and are not developers by trade,
rely on the agent to know what already exists. An agent's habit runs the other
way: it writes the code, because writing is cheap for it. Owning that code is
not cheap for the user. This skill is a background check at planning time.
Most of the time it ends in saying nothing.

It runs no `slopcop` command and needs no login or enabled repository.

## When the user asks

When the user asks whether something already exists, whether to build or
adopt, or how a library or tool compares, answer. The limits in the next two
sections are for raising it unprompted; they do not apply to a question. That
includes a question about code that is already written, such as whether a
tool could replace a subsystem the project has. Check each candidate first
(see below), then give the comparison.

## When to say something unasked

Raise an existing option on your own only when all three hold:

1. **The work is new.** A feature, a subsystem, an integration or an internal
   tool, before the code is written.
2. **It is a solved problem, or it is large.** It falls in a category below,
   or it will be more than a few hundred lines, or it is something the user
   will then have to run, watch and keep up to date.
3. **You can name a specific candidate that fits what the user asked for**,
   not only the category, and it passes the checks below.

| The user asks for | What usually exists already |
| --- | --- |
| Sign-in, sessions, password reset, single sign-on | An authentication library or an identity provider |
| Encryption, password hashing, signing tokens | The platform's cryptography library. Never write this by hand. |
| Payments, subscriptions, invoices | The payment provider's SDK and hosted checkout |
| Insights, usage charts, dashboards, alerts | A dashboard tool, such as Grafana or Metabase, over the data already stored |
| Background jobs, queues, retries, schedules | A job-queue library or a managed queue |
| Search | The database's full-text search, or a search engine |
| Parsing dates, CSV, Markdown, URLs, email addresses | The standard library or an established parser |
| Sending email or text messages | A delivery provider |
| An admin panel or back-office screens | The framework's admin, or an internal-tool builder |
| Feature flags, rate limits, caching | A library, or what the hosting platform provides |

The table is where to look, not a list of answers. The products it names are
examples of a category.

## When to say nothing

These also apply only when the user has not asked.

- **It is already decided.** The user said how to build it, or told you to
  build it yourself. Do not reopen it.
- **The repository already has it.** When a dependency or a service the
  project already uses does the job, use it. That needs no question.
- **It is small.** A few dozen lines with no security or correctness trap is
  cheaper to own than a dependency. Cryptography, authentication and parsing
  are the traps: size does not excuse those.
- **It is the product.** What the user is building is the thing that sets
  them apart, so an existing tool is a competitor, not a shortcut.
- **You raised it before.** Once per piece of work. If the user declined, or
  the project's instructions record the choice, do not bring it up again.
- **It is the wrong moment.** You are fixing a bug, working through check
  findings, or halfway through the build.
- **You considered it and building is clearly right.** Then build. Do not
  report that you thought about it.

## Look in this order

1. The language's standard library and the platform the project runs on.
2. What the repository already depends on (its manifests and lockfiles) and
   the services it already uses.
3. A new library.
4. A separate tool or hosted service.

Stop at the first that fits. The first two cost the user nothing new.

## Check the candidate before you name it

Never name a library or tool from memory alone. Models get package names
wrong, and attackers register the plausible names models make up. Before you
name one:

- **It exists under that exact name.** Look it up in its registry or source
  repository with a read-only lookup. Do not install or run anything to find
  out.
- **It is maintained.** It had a release in about the last year, and its
  issues get answers.
- **Its licence allows this use.** Say so when it is copyleft or
  source-available and the user is building a commercial product.
- **For a hosted service:** what it costs at the user's size, and that the
  user's data would leave their systems.

If you cannot check, say that: "I believe X does this, but I could not verify
it." Never present an unverified candidate as a recommendation.

## How to say it

Keep it short, give your recommendation, and use plain words: say what the
thing is, since the user may not know its name.

- **In a plan**, one line at the step it replaces: "Dashboards: use Grafana
  (an open-source dashboard tool) over the existing database instead of
  building charts. About a day to set up instead of a week to build."
- **Where the harness has a multiple-choice question**, or you are asking the
  user something anyway, make it an option with your pick first: "Use
  Grafana", "Build it", "Compare them".
- **Otherwise**, one sentence before you start.

Recommending the build is a fine answer: "Metabase does this, but for two
charts I would build them."

## What needs a yes

Whether to wait for an answer depends on what the user takes on:

| Adopting | Do |
| --- | --- |
| The standard library, or something the project already depends on | Use it. Say nothing. |
| A library the user named or asked for | Use it. They already agreed. |
| A new library that you checked, with a permissive licence | Name it in one line and carry on. The user can still redirect you. |
| A hosted service, a separate tool to run, anything that costs money or sends the user's data elsewhere, or a copyleft or source-available licence | Ask, and wait for a yes. |
| Anything that replaces most of the work | Ask, and wait. Building first makes the question pointless. |

Where the project's instructions ask for approval of every new dependency,
they win: ask for a library too. Never add a dependency without naming it.

When no user is there to ask, as in an unattended run, adopt nothing from the
last two rows. Do the task as asked and name the option once in your final
report.

## When the user asks for the comparison

Give a short table: building, and at most two candidates. Cover:

| Row | What to say |
| --- | --- |
| Fit | What the user asked for that it does not do, and what it does that they did not ask for |
| Effort now | To build, against to set up and connect |
| Cost to own | Who fixes bugs and applies security updates; hosting and upkeep for a self-hosted tool; the price of a hosted one, and at what usage it starts |
| Risk | Lock-in and what leaving costs, licence, data leaving the user's systems, the project being abandoned; for building, bugs in a solved problem, most of all in security |

End with your recommendation and what would change it. Use only what you
checked, and mark anything you did not. Do not quote a price or a figure from
memory: look it up or say you do not know it.

## After the decision

- **Adopt.** It is an ordinary change. Add the dependency with the project's
  package manager so the lockfile records the exact version, follow the
  repository's conventions, and check the change with the `slopcop` skill as
  usual.
- **Build.** Build it, and do not return to the question.
- **Either way**, when the choice will come up again and the project keeps an
  instructions file such as `AGENTS.md` or `CLAUDE.md`, offer to record it
  there in one line, so a later session does not ask again.
