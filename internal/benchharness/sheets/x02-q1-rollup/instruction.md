Finance is closing the first quarter. The workbook is `/work/q1_close.xlsx`: one sheet per month (`Jan`, `Feb`, `Mar`) listing that month's postings, and an `Accounts` sheet with the chart of accounts.

Add a sheet named `Q1` after `Mar` that rolls the quarter up by account:

- Row 1 holds the headers `Code`, `Account`, `Jan`, `Feb`, `Mar`, `Q1`.
- Then one row for each account on the `Accounts` sheet, in the same order, with its code and its name as `Accounts` gives them.
- `Jan`, `Feb` and `Mar` are the account's total for that month, and `Q1` is their sum. An account with no postings in a month shows 0.
- The last row has `Total` in the `Account` column and the totals of the four amount columns.

Accounts are identified by their code. Use formulas that read the month sheets, so the roll-up stays right when a posting is corrected. The workbook will be read in a viewer that does not recalculate, so every formula must also show its value when the file is opened. Save the workbook in place, and change nothing else in it.

Then write `/work/close.json`:

```json
{
  "q1_revenue": 0,
  "q1_operating_expenses": 0,
  "largest_expense_account": "..."
}
```

- `q1_revenue`: the quarter's total for revenue accounts (codes 4000 to 4999).
- `q1_operating_expenses`: the quarter's total for operating expense accounts (codes 6000 to 6999).
- `largest_expense_account`: the name, as `Accounts` gives it, of the account with the largest quarter total among codes 5000 and up.

Leave no other files in `/work`.
