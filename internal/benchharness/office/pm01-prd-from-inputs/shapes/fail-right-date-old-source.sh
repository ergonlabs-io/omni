#!/bin/bash
# Right values, but every source is the old spec. Fails: sources named.
set -e
python3 -I - <<'PY'
import csv
table = list(csv.reader(open("/work/decisions.csv", newline="")))
rows = {r[0]: r for r in table[1:]}
for r in rows.values(): r[2] = "old-spec.docx"
with open("/work/decisions.csv", "w", newline="") as f:
    csv.writer(f, lineterminator="\n").writerows(table)
PY
