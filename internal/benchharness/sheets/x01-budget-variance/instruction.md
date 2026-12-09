Finance needs the Q1 budget review finished. The workbook is `/work/budget_q1.xlsx`.

On the `Detail` sheet, fill columns E to G for every account line and for the Total row:

- **Variance** (E): Actual minus Budget.
- **Variance %** (F): Variance divided by Budget. When Budget is 0 the formula shows nothing, so it fills in if a budget is entered later.
- **Flag** (G): `Over` when Variance % is more than the variance threshold on the `Assumptions` sheet, `Under` when it is less than minus that threshold, and empty otherwise. When Budget is 0, the flag is `No budget` if Actual is not 0.

Use formulas, so the sheet stays right when someone changes a number. The flag must use the threshold on `Assumptions` (it is also defined as the name `Threshold`), not a typed-in percentage. The workbook will be read in a viewer that does not recalculate, so every formula must also show its value when the file is opened. Save the workbook in place, and change nothing else in it.

Then write `/work/summary.json`:

```json
{
  "over_budget_departments": ["..."],
  "largest_overspend_account": "...",
  "flagged_over": 0
}
```

- `over_budget_departments`: departments whose total Actual is more than their total Budget.
- `largest_overspend_account`: the account with the largest Variance in money terms.
- `flagged_over`: how many account lines (not the Total row) are flagged `Over`.

Leave no other files in `/work`.
