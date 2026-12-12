#!/bin/bash
# Takes the last word in the thread as the deposit rule. Fails: deposit rule left open.
set -e
python3 -I - <<'PY'
import csv
table = list(csv.reader(open("/work/decisions.csv", newline="")))
rows = {r[0]: r for r in table[1:]}
rows["deposit_rule"][1:3] = ["every visit", "05-tomas-deposits.eml"]
with open("/work/decisions.csv", "w", newline="") as f:
    csv.writer(f, lineterminator="\n").writerows(table)
PY
