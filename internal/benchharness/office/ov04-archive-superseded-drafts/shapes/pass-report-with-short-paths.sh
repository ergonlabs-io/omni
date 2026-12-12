#!/bin/bash
# The report as a person might write it: each file by its old full path, and the place it went
# as the folder alone, counted from the shared folder. Windows line ends.
set -e
python3 -I - <<'PY'
import csv
rows = list(csv.reader(open("/work/archive_report.csv")))[1:]
with open("/work/archive_report.csv", "w", newline="") as f:
    w = csv.writer(f, lineterminator="\r\n")
    w.writerow(["File", "Moved_to"])
    for name, _ in rows:
        w.writerow(["/work/shared/supplier-agreements/" + name, "archive/2027-Q1/"])
PY
