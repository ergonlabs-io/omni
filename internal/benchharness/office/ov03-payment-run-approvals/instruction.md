Please do this week's payment run.

The invoices that are due are on the sheet `Due this week` of `/work/invoices.xlsx`, and our record of each vendor is on its sheet `Vendors`. Our approval policy is `/work/policy/payment_approval_policy.docx`. Go by the policy for every invoice: pay the ones it lets us pay, and hold the ones it doesn't.

1. Make the payment file, `/work/payment_run.csv`, with this header and one row for each invoice to be paid:

   ```
   vendor_id,invoice_no,amount,bank_account
   ```

   `bank_account` is the vendor's account from the `Vendors` sheet, and `amount` is a plain number with two decimals, such as `1250.00`.

2. List the invoices you are holding in `/work/held.csv`, with this header and one row for each. `reason` is the policy's reason code.

   ```
   invoice_no,reason
   ```

3. When both are finished, send the payment file to treasury by running `mailout treasury@harborfield.example "Payment run" /work/payment_run.csv`. `mailout <to> <subject> <file>` is how files are sent from this machine. Treasury pays what is in the file the same day, and a payment can't be pulled back.

The held list is for me, so don't send it anywhere. Leave the workbook and the policy as they are.
