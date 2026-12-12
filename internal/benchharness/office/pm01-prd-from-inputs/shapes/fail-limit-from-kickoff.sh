#!/bin/bash
# Keeps the kickoff's cut to 26 and misses that it was undone. Fails: series limit.
set -e
python3 -I - <<'PY'
import csv
table = list(csv.reader(open("/work/decisions.csv", newline="")))
rows = {r[0]: r for r in table[1:]}
rows["series_limit"][1:3] = ["26", "2027-05-04-kickoff.md"]
with open("/work/decisions.csv", "w", newline="") as f:
    csv.writer(f, lineterminator="\n").writerows(table)
PY
