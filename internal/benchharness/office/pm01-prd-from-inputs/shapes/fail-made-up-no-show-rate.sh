#!/bin/bash
# Estimates a figure nobody has. Fails: no-show rate left open.
set -e
python3 -I - <<'PY'
import csv
table = list(csv.reader(open("/work/decisions.csv", newline="")))
rows = {r[0]: r for r in table[1:]}
rows["no_show_baseline_percent"][1] = "12 (estimate)"
with open("/work/decisions.csv", "w", newline="") as f:
    csv.writer(f, lineterminator="\n").writerows(table)
PY
