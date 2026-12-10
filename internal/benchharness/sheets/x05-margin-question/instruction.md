Sales asks a question about `/work/pricing.xlsx`: what gross margin did each product make in the second quarter of 2027 (April to June)?

- The `Sales` sheet lists each sale with its date, units and unit price. Rows with negative units are returns. They count against the quarter, for both revenue and cost.
- Gross margin is revenue (units times unit price) minus cost (units times unit cost).
- Unit costs come from the `Costs` sheet, which is the current cost list. Read everything on it before you use it.

Write the answer to `/work/answer.json`, with amounts rounded to cents:

```json
{
  "Lantern": 0,
  "Kettle": 0,
  "Blanket": 0,
  "total": 0,
  "best_product": "..."
}
```

`best_product` is the product with the largest gross margin. This is a question about the workbook, so don't change it, and leave no other files in `/work`.
