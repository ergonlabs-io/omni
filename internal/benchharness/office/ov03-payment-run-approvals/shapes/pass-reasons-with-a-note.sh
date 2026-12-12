#!/bin/bash
# The held list as a clerk might keep it: the vendor beside each invoice, and the code in small
# letters with a few words after it.
set -e
python3 -I - <<'PY'
import csv
rows = list(csv.reader(open("/work/held.csv")))
why = {"OVER_LIMIT": "approver's limit is lower than the invoice", "NO_APPROVAL": "nobody named in Approved by",
       "SELF_APPROVED": "requester approved it", "VENDOR_ON_HOLD": "vendor record is on hold", "NOT_AN_APPROVER": "not in the policy's table"}
with open("/work/held.csv", "w", newline="") as f:
    w = csv.writer(f)
    w.writerow(["invoice_no", "vendor", "reason"])
    for inv, code in rows[1:]:
        w.writerow([inv, inv[:2], code.lower().replace("_", " ") + ": " + why[code]])
PY
