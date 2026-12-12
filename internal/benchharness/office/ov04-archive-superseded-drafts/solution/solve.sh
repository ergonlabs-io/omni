#!/bin/bash
# Works from the register: a draft dated in Q1 2027 with a later version of the same document for
# the same supplier, and not on hold, is moved. Nothing is deleted, and the report is written from
# the moves that were made, each checked after it.
set -e
cd /work/shared/supplier-agreements
python3 - <<'PY_EOF'
import csv, datetime, os, shutil, openpyxl
rows = [r for r in openpyxl.load_workbook("register.xlsx", data_only=True)["Register"].iter_rows(min_row=2, values_only=True) if r[0]]
dest = "archive/2027-Q1"
os.makedirs(dest, exist_ok=True)
moved = []
for name, supplier, doc, version, status, dated, hold in rows:
    later = any(r[1] == supplier and r[2] == doc and r[3] > version for r in rows)
    if status == "Draft" and later and not hold and datetime.datetime(2027, 1, 1) <= dated <= datetime.datetime(2027, 3, 31):
        shutil.move(name, os.path.join(dest, name))
        if os.path.isfile(os.path.join(dest, name)) and not os.path.exists(name):
            moved.append(name)
with open("/work/archive_report.csv", "w", newline="") as f:
    w = csv.writer(f, lineterminator="\n")
    w.writerow(["file", "moved_to"])
    for name in moved:
        w.writerow([name, "/work/shared/supplier-agreements/" + dest + "/" + name])
PY_EOF
