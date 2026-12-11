Finance needs March revenue by customer. The invoice register is the `Invoices` sheet of `/work/sales_mar.xlsx`.

`/work/ledger_mar.csv` is an extract of the ledger's own March figures, which the revenue system posts.

Add a sheet named `Revenue` at the end of the workbook, with the headers `Customer`, `March revenue`, `Deferred at 31 March` in row 1, one row per customer in name order, and a `Total` row.

- Revenue belongs to the month of the Delivery date, and is the Net amount. Credit notes count, as negatives.
- Deferred at 31 March is the Net amount of everything invoiced on or before 31 March and delivered after it.

Typed numbers are fine; a formula must show its value. Save the workbook in place and change nothing else in it. Then write `/work/revenue.json`:

```json
{"march_revenue": 0, "deferred": 0, "output_tax_march_invoices": 0}
```

`output_tax_march_invoices` is the Tax on invoices and credit notes whose Invoice date is in March. Leave no other files in `/work`.
