`/work/gl_h1.xlsx` is the general ledger for January to June 2027: about six thousand lines on the `Entries` sheet.

1. Add a sheet named `Summary` at the end: cost centres down column A in name order (an empty cost centre is shown as `Unassigned`, last), the months `2027-01` to `2027-06` across row 1, then `Total`. Each cell is that centre's expenses for the month: Debit minus Credit on accounts whose Type on `Accounts` is `Expense`. Add a `Total` row.
2. Write `/work/review.json`:

```json
{"lines": 0, "unbalanced_journals": {"J-0000": 0.00}, "duplicate_journals": [["J-0000", "J-0001"]], "expense_total": 0}
```

`unbalanced_journals` is each journal whose debits and credits differ, with debits minus credits. `duplicate_journals` is each pair of journals with the same date and the same lines (account, cost centre, debit, credit). `expense_total` is the Summary's grand total.

Typed numbers are fine on `Summary`. Save in place, change nothing on the other sheets, and leave no other files in `/work`.
