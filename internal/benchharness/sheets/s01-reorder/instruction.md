The warehouse places its fortnightly order today. `/work/stock.xlsx` has what we hold (the `Stock` sheet) and the review period in days (the `Policy` sheet, also the name `ReviewDays`). `/work/suppliers.csv` has each SKU's supplier, lead time in days, minimum order quantity, case pack and unit cost.

Add a sheet named `Reorder` at the end of the workbook. Row 1 holds the headers `SKU`, `Supplier`, `Order qty`, `Cases`, `Cost`, `Note`. Then one row per SKU on `Stock`, in the same order:

- Need is Daily demand times (lead time plus review period), plus Safety stock, minus On hand, minus On order.
- When Need is 0 or less, Order qty is 0.
- Otherwise Order qty is Need, raised to the minimum order quantity if it is below it, then rounded up to a whole number of cases.
- `Supplier` is the supplier's name from the CSV. `Cases` is Order qty divided by the case pack. `Cost` is Order qty times the unit cost.
- A SKU whose CSV line says `discontinued` is not ordered: Order qty, Cases and Cost are 0 and Note is `Discontinued`.
- A SKU with no CSV line is not ordered either: the same, with Supplier empty and Note `No supplier`.
- Note is empty on every other row.

Put nothing else on `Reorder`: no totals row and no working columns. Typed numbers are fine; a formula must show its value in a viewer that does not recalculate. Save the workbook in place and change nothing else in it. Then write `/work/reorder.json`:

```json
{"lines_to_order": 0, "total_cost": 0, "by_supplier": {"...": 0}, "not_ordered": {"...": "..."}}
```

`lines_to_order` is how many SKUs have an Order qty above 0, `total_cost` is the sum of Cost, `by_supplier` is Cost by supplier for suppliers with an order only, and `not_ordered` is each SKU that has a Note, with its Note.

Leave the CSV as it is, and leave no other files in `/work`.
