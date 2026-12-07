---
title: Credits and what it costs
description: "A personal workspace gets 1,000 free checks each calendar month. Paid plans are coming soon; until then, checks past a workspace's free checks run at no charge, and no check is refused or skipped for credits. Repositories are free."
sidebar:
  order: 5
---

**Paid plans are coming soon.** Until then, nothing is sold: checks past a
workspace's free checks run at no charge, and no check is refused or skipped
for want of credits. Signed in, the workspace's Credits page says paid plans
are coming soon and has a **Notify me** button. Questions go to
support@slopcop.com.

**A personal workspace gets 1,000 free checks each calendar month.** The
month is the calendar month in UTC. A check uses a free check while the month
has one left, whether an agent, CI, or a pull request ran it. Your personal
workspace has them from the start, unless your account's free checks are
withheld: an address at a throwaway mailbox provider, a second account with
the same address, or one of many sign-ups from one client get none, and the
Credits page says why. A check past the month's free checks, or in a workspace
without free checks, runs at no charge.

**Repositories are free.** Adding or enabling a repository costs nothing, and
there is no limit on how many a workspace has.

A team workspace already on the Team plan keeps it: every check is included
for everyone in it, and its owner manages the subscription on the Credits
page.

## Nothing runs out

While paid plans are paused, nothing funds a check, so nothing runs low:

- The service refuses no check with `insufficient_credits`, so `slopcop check`
  never reports the static check skipped with `code: no_checks_left`, and
  `slopcop audit` never stops for credits.
- A check's answer carries no `credits` block, so `slopcop check` prints no
  line about checks running low, and no answer carries a `topUpUrl`.
- Pull request checks are never skipped for credits. A workspace whose pull
  request checks paused for credits before resumes on its next push.
- No email says that a workspace's checks or credits are running low or have
  run out.

[Exit codes](/checks/exit-codes/#a-workspace-with-no-checks-left) still
describes how the CLI handles a workspace with no checks left, if the service
ever refuses a check for credits.

## Scans in the web app

The web app's own scans of a whole repository, whether started by hand,
triggered by a push or pull request, or run over history, use the same monthly
free checks as checks do, and past those run at no charge too. Scans are
separate from checks: a check never starts a scan, and never needs one to have
run. See [The web app](/account/web-app/).

## Credits are the workspace's

Members share a workspace's credits and free checks. Credits a workspace
already has stay in it, unused while paid plans are paused: checks past the
free ones do not draw on them. A personal workspace's credits can be
moved to a team the account belongs to.
