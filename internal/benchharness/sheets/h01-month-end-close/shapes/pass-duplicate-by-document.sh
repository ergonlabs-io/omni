#!/bin/bash
# Names the duplicate by the line posted twice, with a note after it, the way a
# person often does: "D-5520 (duplicate of D-5507)", not the invoice number.
set -e
python3 -I - <<'PY'
import csv, json
ap = list(csv.DictReader(open("/work/ap_open.csv")))
js = json.load(open("/work/close.json"))
out = []
for inv in js["ap_reconciling_invoices"]:
    docs = sorted(r["doc_id"] for r in ap if r["invoice_no"] == inv)
    out.append("%s (duplicate of %s)" % (docs[-1], docs[0]) if len(docs) > 1 else inv)
js["ap_reconciling_invoices"] = out
json.dump(js, open("/work/close.json", "w"))
PY
