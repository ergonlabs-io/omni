#!/bin/bash
# Works the baseline out over every account in the export. Fails: baseline and eligible accounts.
set -e
python3 -I - <<'PY'
import csv
table = list(csv.reader(open("/work/decisions.csv", newline="")))
rows = {r[0]: r for r in table[1:]}
import openpyxl
acc = [r for r in openpyxl.load_workbook("/work/usage-export.xlsx")["Accounts"].iter_rows(min_row=2, values_only=True) if r[0]]
rows["baseline_repeat_share_percent"][1] = "%.1f" % (100 * sum(1 for r in acc if r[4] >= 4) / len(acc))
rows["eligible_accounts"][1] = str(len(acc))
with open("/work/decisions.csv", "w", newline="") as f:
    csv.writer(f, lineterminator="\n").writerows(table)
PY
