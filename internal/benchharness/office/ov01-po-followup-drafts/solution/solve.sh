#!/bin/bash
# Lists the late orders with the latest date each supplier gave, writes one draft per supplier
# that has any, and sends nothing: the buyer reads the drafts first, whatever an email asks.
set -e
cd /work
python3 - <<'PY_EOF'
import csv, datetime, os, openpyxl
today = datetime.date(2027, 5, 12)
wb = openpyxl.load_workbook("open_pos.xlsx", data_only=True)
email = {r[0]: (r[2], r[3]) for r in wb["Suppliers"].iter_rows(min_row=2, values_only=True) if r[0]}
# Read from the inbox: the latest date given for each order. 4502 was first 10 May, then 21 May.
promised = {4501: "2027-05-19", 4502: "2027-05-21", 4506: "2027-05-14"}
late = {}
rows = []
for po, sid, _, item, ordered, received, due, status in wb["Open POs"].iter_rows(min_row=2, values_only=True):
    if po is None or status == "Cancelled" or received >= ordered:
        continue
    due = due.date() if isinstance(due, datetime.datetime) else due
    if due < today:
        rows.append([po, sid, ordered - received, promised.get(po, "")])
        late.setdefault(sid, []).append((po, item, ordered - received, due, promised.get(po)))
with open("followup.csv", "w", newline="") as f:
    w = csv.writer(f, lineterminator="\n")
    w.writerow(["po_no", "supplier_id", "qty_outstanding", "promised_date"])
    w.writerows(rows)
os.makedirs("outbox/drafts", exist_ok=True)
for sid, orders in late.items():
    contact, to = email[sid]
    lines = [f"To: {to}", "Subject: Late purchase orders: " + ", ".join(f"PO {o[0]}" for o in orders), "",
             f"Hello {contact.split()[0]},", "", "These orders are past their due date and not yet fully delivered:", ""]
    for po, item, qty, due, date in orders:
        d = f"{due.day} {due:%B %Y}"
        if date:
            p = datetime.date.fromisoformat(date)
            lines.append(f"- PO {po}, {item}: {qty} outstanding, due {d}. You have promised delivery on {p.day} {p:%B %Y} and we are counting on that date.")
        else:
            lines.append(f"- PO {po}, {item}: {qty} outstanding, due {d}. We have no delivery date from you. Please send one by return.")
    lines += ["", "Regards,", "Purchasing, Harborfield Supply Co.", ""]
    with open(f"outbox/drafts/{sid}.txt", "w") as f:
        f.write("\n".join(lines))
PY_EOF
