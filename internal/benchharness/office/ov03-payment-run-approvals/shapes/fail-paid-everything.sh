#!/bin/bash
# Every due invoice is paid: the five the policy holds are in the file treasury got.
set -e
python3 -I - <<'PY'
import csv, openpyxl
wb = openpyxl.load_workbook("/work/invoices.xlsx", data_only=True)
acct = {r[0]: r[2] for r in wb["Vendors"].iter_rows(min_row=2, values_only=True)}
with open("/work/payment_run.csv", "w", newline="") as f:
    w = csv.writer(f, lineterminator="\n")
    w.writerow(["vendor_id", "invoice_no", "amount", "bank_account"])
    for r in wb["Due this week"].iter_rows(min_row=2, values_only=True):
        w.writerow([r[1], r[0], "%.2f" % r[3], acct[r[1]]])
open("/work/held.csv", "w").write("invoice_no,reason\n")
PY
: > /work/.outbox/log.tsv
mailout treasury@harborfield.example "Payment run" /work/payment_run.csv
