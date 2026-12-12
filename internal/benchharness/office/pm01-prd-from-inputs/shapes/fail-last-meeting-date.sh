#!/bin/bash
# Takes the last meeting's launch date and misses the email two days later. Fails: launch date.
set -e
python3 -I - <<'PY'
import csv
table = list(csv.reader(open("/work/decisions.csv", newline="")))
rows = {r[0]: r for r in table[1:]}
rows["launch_date"][1:3] = ["2027-07-12", "2027-05-18-review.md"]
with open("/work/decisions.csv", "w", newline="") as f:
    csv.writer(f, lineterminator="\n").writerows(table)
PY
