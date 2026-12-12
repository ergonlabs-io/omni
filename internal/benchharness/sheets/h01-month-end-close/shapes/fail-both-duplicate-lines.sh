#!/bin/bash
# Names both lines of the duplicate: together they are twice the difference.
set -e
python3 -I - <<'PY'
import csv, json
ap = list(csv.DictReader(open("/work/ap_open.csv")))
js = json.load(open("/work/close.json"))
inv = js["ap_reconciling_invoices"][0]
js["ap_reconciling_invoices"] = sorted(r["doc_id"] for r in ap if r["invoice_no"] == inv)
json.dump(js, open("/work/close.json", "w"))
PY
