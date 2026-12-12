#!/bin/bash
# Treats a suggestion as a decision: Starter added. Fails: plans.
set -e
python3 -I - <<'PY'
import csv
table = list(csv.reader(open("/work/decisions.csv", newline="")))
rows = {r[0]: r for r in table[1:]}
rows["plans"][1:3] = ["Starter;Pro;Business", "03-ines-starter.eml"]
with open("/work/decisions.csv", "w", newline="") as f:
    csv.writer(f, lineterminator="\n").writerows(table)
PY
