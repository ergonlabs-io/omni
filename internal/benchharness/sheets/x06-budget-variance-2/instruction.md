Finance needs the Q2 budget review finished. The workbook is `/work/budget_q2.xlsx`.

On the `Detail` sheet, fill columns E to G on every row below the header: the account lines, each department's total row and the Total row.

- **Variance** (E): Actual minus Budget.
- **Variance %** (F): Variance divided by Budget. When Budget is empty or 0 the formula shows nothing.
- **Flag** (G): `Over` when Variance % is more than the row's threshold, `Under` when it is less than minus that threshold, and in both cases only when the size of the Variance, ignoring its sign, is at least the minimum amount. Otherwise empty. When Budget is empty or 0, it is `No budget` if Actual is not 0, whatever the amount, and empty if not.
- The thresholds are on the `Assumptions` sheet (the name `Thresholds`), one per department plus one for `Company`. An account line and a department's total row use their department's. The Total row uses `Company`. The minimum amount is the name `MinAmount`.

Fill E to G with formulas. Every Flag formula must read its threshold and the minimum amount from `Assumptions`, not typed-in figures. The workbook will be read in a viewer that does not recalculate, so every formula must also show its value. Save the workbook in place and change nothing else in it: the chart on `Summary` must still be there.

Then write `/work/summary.json`:

```json
{"flagged_over": 0, "flagged_under": 0, "no_budget": 0, "departments_flagged": ["..."], "largest_overspend_account": "..."}
```

The three counts are of account lines only, by flag: `Over`, `Under` and `No budget`. `departments_flagged` is the departments whose total row has a flag. `largest_overspend_account` is the Account (column B) of the account line with the largest Variance.

Leave no other files in `/work`.
