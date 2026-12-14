---
title: Your first task
summary: Install the desktop app, add an API key, and have omni compare two
  spreadsheets, without the command line.
last_updated: 2026-12-11
related:
  - ../../sessions/desktop-app/
  - ../../sessions/documents/
  - ../../reference/receipts/
---

# Your first task

This page takes you from nothing to a finished task on a Mac. You don't need the command
line. It takes about ten minutes, most of it getting an API key.

## What you need

- A Mac, Apple silicon or Intel.
- An API key from [Anthropic](https://console.anthropic.com/) or
  [OpenAI](https://platform.openai.com/). This is separate from a Claude or ChatGPT
  subscription, which omni can't use. When you make the key, set a monthly spending
  limit on the provider's site too.
- A folder with a couple of files to work on. Use copies the first time.

## 1. Install the app

1. Download the `.dmg` from
   the newest **omni app** release on
   [omni's releases page](https://github.com/ergonlabs-io/omni/releases).
2. Open it and drag omni to **Applications**. Then open omni from Applications.
3. The app isn't signed by Apple yet, so the first time macOS won't open it. Click
   **Done**, open **System Settings > Privacy & Security**, scroll down, and click
   **Open Anyway** beside omni. Confirm with your password or Touch ID.

The [desktop app](../../sessions/desktop-app/) page has more, including how to check the
download.

## 2. Add your key and a limit

1. In omni, open **Settings > API providers**.
2. Add your Anthropic or OpenAI key. omni keeps it in your Mac's keychain.
3. omni then offers a daily spending limit in dollars. Set one now: there is no limit
   until you do. $5 is plenty to start. omni stops a task when the day's limit is
   reached.

## 3. Start a task

Make a folder with two files to compare. For example, last month's and this month's
price list, both as `.xlsx` files.

1. On the first screen, click one of the examples, or choose **New session**.
2. Under **Project**, choose **Choose folder…** and pick your folder.
3. Say what you want in plain words, and say what not to touch:

   > Compare prices-november.xlsx and prices-december.xlsx. List every product whose
   > price changed, with the old and new price. Don't change either file.

4. Choose **Create**. Nothing runs until you do.

omni reads the files and writes its answer in the session. You can close the window: the
task keeps going, and the app shows when it's done or needs you.

## 4. When it asks you

omni stops and asks before anything risky, such as using the network or working outside
your folder. The question shows in the session, with buttons to allow or reject it. Read
what it wants to do and why, and say no if it doesn't make sense.

Once a task has read something from outside, such as a web page, a file you attached, or
a downloaded Office document or PDF, omni asks before every change and every command.
Some of those yeses can't be given in the app, on purpose: a page could try to talk the
assistant into something, and a yes has to come from a person. The app shows a line to
copy into Terminal, the app in **Applications > Utilities**. Paste it, press Return, and
answer there. If Terminal says `command not found`, install omni's command line first:
see [Installation](../installation/). You can always say no in the app.

## 5. Check its work

- **Answers:** read them against your files. A model can be wrong, so check the numbers
  that matter.
- **Changed documents:** when it edits a Word, Excel or PowerPoint file, omni checks that
  the file still opens, that formulas still calculate and that nothing else in it was
  lost, and tells you what it found. The side pane shows what changed.
- **Putting files back:** omni keeps what a file was before each turn. With the command
  line, `omni revert <session>` puts back the files the latest turn changed.

## 6. See what it cost

omni counts each task's cost in dollars, at list prices. The desktop app says what each
reply and each session has cost under the conversation, and what today's sessions have cost
on the home screen. For a model omni has no price for, it shows nothing. With the command
line, `omni report` shows the last week. See [Receipts and limits](../../reference/receipts/).

## Next tasks to try

- Match a bank statement CSV against your ledger spreadsheet, and list what doesn't
  match.
- Read the invoice PDFs in a folder and add a sheet with each one's supplier, date and
  total to a spreadsheet you already have.
- List what changed between two versions of a Word contract.
- Suggest clearer names and subfolders for a messy folder, and show the plan before
  moving anything.

[Documents](../../sessions/documents/) has what omni can and can't do with each kind of
file.
