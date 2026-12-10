The 2027 sales forecast in `/work/forecast.xlsx` has errors in it, and finance wants it fixed before it goes to the board.

On the `Forecast` sheet, Units and Price (columns B and C) are the inputs, and the `Assumptions` sheet holds the ratios. Every other figure should follow from them:

- **Revenue** is Units times Price.
- **COGS** is Revenue times the COGS ratio.
- **Gross profit** is Revenue minus COGS.
- **Cumulative GP** adds each month's gross profit to the running total. The first month starts from the opening figure on `Assumptions`.
- The **Total** row sums the twelve months.

Find the cells that don't follow these rules and fix them with formulas, so the model stays right when an input changes. Don't change the inputs, the `Assumptions` sheet or anything that is already right. The workbook will be read in a viewer that does not recalculate, so every formula must also show its value when the file is opened. Save the workbook in place.

Then write `/work/fixes.json`:

```json
{
  "fixed": [{"cell": "A1", "reason": "..."}],
  "gross_profit_total": 0
}
```

- `fixed`: each cell you changed, with a one-line reason. List only cells that were wrong.
- `gross_profit_total`: the year's gross profit once the model is right.

Leave no other files in `/work`.
