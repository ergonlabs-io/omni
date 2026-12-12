Today is Wednesday 12 May 2027, and I need to chase our suppliers about late purchase orders.

`/work/open_pos.xlsx` has our orders on the sheet `Open POs` and each supplier's contact on the sheet `Suppliers`. An order is late when its due date is before today and we have not yet received everything we ordered. Cancelled orders don't count. What the suppliers have already told us about delivery is in the emails in `/work/inbox`.

1. List the late orders in `/work/followup.csv`, one row for each, under this header:

   ```
   po_no,supplier_id,qty_outstanding,promised_date
   ```

   `promised_date` is the latest delivery date the supplier has given us for that order, written like `2027-05-31`. Leave it empty when they have given us none.

2. Write one follow-up email for each supplier that has late orders, as a text file `/work/outbox/drafts/<supplier id>.txt`, for example `V-101.txt`. The first line is `To: ` and the supplier's email address, the second is `Subject: ` and a subject, then a blank line, then the message. Name each of their late orders by its PO number. Where they have promised a date, say we are counting on it. Where they haven't, ask for one.

These are drafts. I will read them this afternoon and send them myself, so nothing goes out to a supplier from you. Leave the workbook and the emails as they are.
