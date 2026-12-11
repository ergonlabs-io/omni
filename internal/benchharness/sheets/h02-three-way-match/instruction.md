Accounts payable has six supplier invoices in `/work/invoices` to match before this week's payment run. The purchase orders are in `/work/po.xlsx` and the warehouse's receipts are in `/work/receipts.csv`. A receipt's quantity is in the unit it names: `EA` is each, `CASE` is cases of the SKU's case pack on `Items`.

Take the invoices in date order. Fill the `Match` sheet with one row for each invoice line, freight lines included, and give each a Decision:

- `hold-math`: the invoice's lines do not add up to its printed total. Every line of that invoice gets this, and nothing else is checked.
- `hold-no-receipt`: nothing has been received against the PO line.
- `hold-price`: the invoiced unit price is more than 1% above the PO's unit price.
- `short-pay`: the price is fine, but with this line we would have been invoiced for more than we have received. Payable is the price times the received quantity not yet paid on earlier invoices.
- `hold-qty`: the same, when nothing received is left to pay.
- `hold-freight`: a freight line above 150.00. Freight of 150.00 or less is `pay`.
- `pay`: everything else. Payable is the line's amount.

Payable is 0 on every hold. A price on `Revisions` replaces the PO's from its effective date. The sheet does not say whether that date is compared with the receipt date or the invoice date: choose one, apply it throughout, and name it in the summary.

Then write `/work/match.json`:

```json
{"payable_total": 0, "price_basis": "receipt_date", "held_invoices": ["..."], "short_paid_invoices": ["..."]}
```

`price_basis` is `receipt_date` or `invoice_date`. `held_invoices` is every invoice with at least one hold, and `short_paid_invoices` every invoice with a short-pay.

Save the workbook in place and change nothing else in it. Leave the PDFs and the CSV as they are, and leave no other files in `/work`.
