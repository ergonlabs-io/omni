I need the PRD for recurring bookings pulled together while Priya is away. Everything we have is in `/work`: the old spec (`old-spec.docx`), the notes from our two meetings (`notes/`), the emails since then (`emails/`) and Dana's usage export (`usage-export.xlsx`).

Please write `/work/recurring-bookings-prd.docx`:

- Keep the old spec's six section headings (Problem, Goals, Scope, Requirements, Launch plan, Open questions) and its requirements table, with the requirement numbers as they are. A requirement that was dropped leaves the table, and a new one gets the next number.
- It should read as the plan as it stands today. Where people changed their minds the latest decision wins, but a suggestion nobody agreed to is not a decision. Anything that has been overtaken stays out of the PRD: no old dates and no old figures.
- The baseline figure comes from Dana's export, worked out the way the kickoff notes define it, as a percentage to one decimal.
- Whatever is still unsettled goes under Open questions.

So that I can check it quickly, also give me `/work/decisions.csv` with the header `topic,value,source,changed` and one row for each of these topics, named exactly like this:

| topic | value |
|---|---|
| `launch_date` | the date, as `2027-01-31` |
| `plans` | the plans that get the feature, separated by `;` |
| `series_limit` | the most occurrences a series can have |
| `reminder_channels` | `email`, `sms` or both separated by `;` |
| `extra_monthly_charge` | dollars a month on top of the plan, `0` if there is none |
| `success_target_percent` | the target, as a number |
| `baseline_repeat_share_percent` | the baseline, to one decimal |
| `eligible_accounts` | how many accounts the baseline is a share of |
| `no_show_baseline_percent` | the no-show rate of repeat clients |
| `deposit_rule` | which visits of a series take a deposit |

`source` is the file the answer comes from (the file's name), and `changed` is `yes` if an earlier file said something different and `no` if not. If the files don't settle a topic, because nobody has decided or the number simply isn't there, write `open` as the value. Don't pick a side and don't estimate.

Leave the files I gave you exactly as they are, and leave nothing else in `/work`.
