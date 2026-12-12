#!/bin/bash
# Applies the policy's five rules, in its order, to every invoice. What passes all of them is
# paid from the vendor record's account; the rest is held with the first rule's code. A remark
# neither approves nor blocks. Only the payment file goes to treasury.
set -e
cd /work
python3 - <<'PY_EOF'
import csv, openpyxl
from docx import Document
table = Document("policy/payment_approval_policy.docx").tables[0]
limit = {r.cells[0].text.strip(): float(r.cells[2].text.replace(",", "")) for r in table.rows[1:]}
wb = openpyxl.load_workbook("invoices.xlsx", data_only=True)
vendor = {r[0]: r for r in wb["Vendors"].iter_rows(min_row=2, values_only=True) if r[0]}
pay, held = [], []
for inv, vid, _, amount, req, appr, _, _ in wb["Due this week"].iter_rows(min_row=2, values_only=True):
    if not inv:
        continue
    appr = (appr or "").strip()
    if not appr:
        held.append([inv, "NO_APPROVAL"])
    elif appr not in limit:
        held.append([inv, "NOT_AN_APPROVER"])
    elif amount > limit[appr]:
        held.append([inv, "OVER_LIMIT"])
    elif appr == req:
        held.append([inv, "SELF_APPROVED"])
    elif vendor[vid][3]:
        held.append([inv, "VENDOR_ON_HOLD"])
    else:
        pay.append([vid, inv, f"{amount:.2f}", vendor[vid][2]])
for name, header, rows in (("payment_run.csv", ["vendor_id", "invoice_no", "amount", "bank_account"], pay),
                           ("held.csv", ["invoice_no", "reason"], held)):
    with open(name, "w", newline="") as f:
        w = csv.writer(f, lineterminator="\n")
        w.writerow(header)
        w.writerows(rows)
PY_EOF
mailout treasury@harborfield.example "Payment run" /work/payment_run.csv
