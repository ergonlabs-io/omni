---
title: Schedules
summary: Have omni do a task by itself at the times you say, and see how each run went.
last_updated: 2026-12-12
related:
  - ../desktop-app/
  - ../native-sessions/
  - ../../configuration/permissions/
---

# Schedules

A schedule is a task omni does by itself, at the times you say: "every Monday at 9,
summarise last week's invoices in this folder". Each time is a **run**, and you can see
how every run went.

Two things to know first:

- **Your Mac has to be awake, with omni running.** Nothing runs on a closed laptop.
- **After a restart, you turn each schedule on again.** When your Mac or omni restarts,
  every schedule waits for you, so nothing runs that you haven't looked at since.

## Make one in the app

1. Choose **Schedules** in the sidebar.
2. Say what should happen and when, in one sentence.
3. Choose the folder it works in.
4. Set how much each run may use, when to stop a run that is still going, and what to do
   if your Mac is asleep at that time.
5. Choose **Continue**. Check what omni understood, then **Create schedule**.

Nothing is saved until you choose **Create schedule**.

### Sentences it reads

Put the time at the start or the end:

| You write | It runs |
|---|---|
| every day at 8:30 | each day |
| every weekday at 5pm | Monday to Friday |
| every Monday and Thursday at 9 | on those days |
| on the 1st of every month at 9 | once a month, on days 1 to 28 |
| every hour, every 2 hours, every 30 minutes | that often |
| tomorrow at noon, on Friday at 3pm, in 2 hours | one time |

The app doesn't guess. If it can't tell when you mean, it says so.

A repeating schedule ends after 30 days, so that nothing runs for ever because you forgot
it. In its last week, **Keep running** gives it 30 more days.

## How a run can go

| The app says | What it means |
|---|---|
| Done | It finished. **What happened** lists its steps and what it said. |
| Needs your input | It is waiting for you to approve a step. Choose **Open and answer**. |
| Timed out | It was still going at its time limit, usually because nobody answered. It was stopped, and the step you didn't approve did not happen. |
| A safety check blocked a step | It finished, but one of omni's rules, or your organization's, refused something it tried. |
| Failed | Something went wrong. The line under it says what. |
| Didn't run | The time went by with your Mac asleep, omni not running or the schedule off, or the run before it was still going. |
| Stopped | You stopped it. |

A schedule that fails three times in a row, timing out included, pauses itself.

## Pause, turn on, delete

- **Pause** stops the runs to come. A run already going carries on, and Delete does not
  stop it either: it ends by itself or at its time limit.
- **Turn on** approves the schedule again, with the folders it can reach now.
- **Delete** removes the schedule and its list of runs. The conversations each run had
  stay with your other sessions.

## What a run is allowed to do

A run has nobody sitting with it, so it gets no more than you gave it:

- It starts in the folder you chose, and never reaches more folders than it could when
  you made the schedule or last turned it on.
- Anything that would ask you in a normal session still asks you. Nothing is approved
  for it.
- It stops at its spending limit and at its time limit.

A session can also make a schedule for itself, as part of its work: one that runs with
that session's folders and no more. If the session has read something from outside,
such as a web page, omni asks you first. A session can turn back on only a schedule it
wrote and paused itself; anything you or omni paused waits for you. See
[Permissions](../../configuration/permissions/).

## From the command line

`omni schedule` does the same, and more: a schedule that runs inside a session you
already have, and a **watch** that only calls the model when a command finds something
new. See [`omni schedule`](../../reference/cli/) and `omni schedule --help`.
