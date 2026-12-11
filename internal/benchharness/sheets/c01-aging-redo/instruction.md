Credit control wants a receivables aging as of the date on the `Settings` sheet (also defined as the name `AsOf`). The workbook is `/work/receivables.xlsx`.

On the `Invoices` sheet, add three columns after `Paid`, with these headers in row 1:

- **Open** (H): Amount minus Paid.
- **Days overdue** (I): the number of days from the Due date to the as-of date, as a whole number. It is 0 or less when the line isn't due yet.
- **Bucket** (J): `Current` when Days overdue is 0 or less, then `1-30`, `31-60`, `61-90` for those ranges of days, and `Over 90` beyond that.

Credit notes are lines like any other: their negative amounts reduce what the customer owes. A line dated after the as-of date isn't part of this aging: its Days overdue and Bucket are empty, and it is left out below.

Then add a sheet named `Aging` at the end:

- Row 1 holds the headers `Customer`, `Current`, `1-30`, `31-60`, `61-90`, `Over 90`, `Total`.
- Then one row per customer, in alphabetical order, with the customer's open amount in each bucket and their total.
- The last row has `Total` in the `Customer` column and the totals of each column.

Use formulas throughout, reading the as-of date from the workbook rather than a typed-in date, so the aging can be run again for another date by changing that one cell. The workbook will be read in a viewer that does not recalculate, so every formula must also show its value when the file is opened. Save the workbook in place, and change nothing else in it.

Then write `/work/aging.json`:

```json
{
  "total_open": 0,
  "customers_over_90": ["..."]
}
```

- `total_open`: the total open amount in the aging.
- `customers_over_90`: the customers with anything in `Over 90`.

Leave no other files in `/work`.
