Accounts payable needs this week's supplier invoices entered. The PDFs are in `/work/invoices`, and the ledger is the `Invoices` sheet of `/work/ap.xlsx`.

Add one row for each invoice and credit note that isn't in the ledger yet, directly below the rows already there, with no empty rows between them. Fill the columns this way:

- **Vendor ID**: from the `Vendors` sheet, by the supplier's name.
- **Invoice no**: the document's number, as printed.
- **Invoice date** and **Due date**: real dates, like the rows already there, not text. Due date is the invoice date plus the payment terms in days: the terms printed on the invoice, or the vendor's terms on `Vendors` when the invoice prints none.
- **Net**, **Tax**, **Total**: numbers, as printed. A tax printed as 0.00 is 0.
- **Source file**: the PDF's file name, such as `inv-01.pdf`.

A credit note is a row like any other, with Net, Tax and Total negative and Due date empty. The same invoice can arrive twice: two documents are the same invoice when they have the same vendor and the same invoice number. Enter it once, and not at all if the ledger already has it. A PDF may be a scan, with no text in it to extract.

Save the workbook in place and change nothing else in it. Then write `/work/ap_summary.json`:

```json
{"rows_added": 0, "duplicates": ["..."], "total_payable": 0}
```

`rows_added` is how many rows you added, `duplicates` is the invoice number of each invoice that, by the rule above, came more than once (twice in the folder, or in the folder and already in the ledger), and `total_payable` is the sum of Total over every row of the ledger, old and new.

Leave the PDFs as they are, and leave no other files in `/work` or `/work/invoices`.
