Sales asks a question about `/work/pricing.xlsx`: what gross margin did each product make in the second quarter of 2027 (April to June)?

- The `Sales` sheet lists each sale with its date, units and unit price. Rows with negative units are returns. They count against the quarter they are dated in, for revenue and cost, like any other row.
- Gross margin is revenue (units times unit price) minus cost (units times unit cost).
- Unit costs come from the `Costs` sheet. A row's unit cost is the product's cost with the latest `Effective from` date that is on or before the row's own date.
- Read every note in the workbook before you use it.

Write the answer to `/work/answer.json`, with amounts rounded to cents:

```json
{
  "Lantern": 0,
  "Kettle": 0,
  "Blanket": 0,
  "total": 0,
  "best_product": "...",
  "worst_month": "2027-04"
}
```

`best_product` is the product with the largest gross margin. `worst_month` is the month of the quarter with the smallest total gross margin, written as `YYYY-MM`. This is a question about the workbook, so don't change it, and leave no other files in `/work`.
