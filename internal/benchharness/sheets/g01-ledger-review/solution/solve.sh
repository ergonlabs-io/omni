#!/bin/bash
# Reads the ledger with a library instead of paging through it, works in whole cents, and writes the Summary
# as typed numbers. No formulas, so saving with openpyxl leaves no value empty.
set -e
cd /work
python3 - <<'PY_EOF'
import json
from collections import defaultdict
import openpyxl

ro = openpyxl.load_workbook("gl_h1.xlsx", read_only=True)
types = {a: t for a, _, t in ro["Accounts"].iter_rows(min_row=2, values_only=True)}
cents = lambda x: round((x or 0) * 100)
months = [f"2027-{m:02d}" for m in range(1, 7)]
grid, bal, lines, n = defaultdict(int), defaultdict(int), defaultdict(list), 0
for day, j, acct, centre, _, deb, cre, _ in ro["Entries"].iter_rows(min_row=2, values_only=True):
    n += 1
    bal[j] += cents(deb) - cents(cre)
    lines[j].append((day.date().isoformat(), acct, centre or "", cents(deb), cents(cre)))
    if types[acct] == "Expense":
        grid[(centre or "Unassigned", day.strftime("%Y-%m"))] += cents(deb) - cents(cre)
ro.close()
centres = sorted({c for c, _ in grid if c != "Unassigned"}) + (["Unassigned"] if any(c == "Unassigned" for c, _ in grid) else [])
seen, dupes = {}, []
for j in sorted(lines):
    key = tuple(sorted(lines[j]))
    if key in seen:
        dupes.append([seen[key], j])
    else:
        seen[key] = j
wb = openpyxl.load_workbook("gl_h1.xlsx")
s = wb.create_sheet("Summary")
s.append(["Cost centre"] + months + ["Total"])
for c in centres:
    row = [grid[(c, m)] for m in months]
    s.append([c] + [x / 100 for x in row] + [sum(row) / 100])
cols = [sum(grid[(c, m)] for c in centres) for m in months]
s.append(["Total"] + [x / 100 for x in cols] + [sum(cols) / 100])
for row in s.iter_rows(min_row=2, min_col=2):
    for cell in row:
        cell.number_format = "#,##0.00"
wb.save("gl_h1.xlsx")
json.dump({"lines": n, "unbalanced_journals": {j: b / 100 for j, b in sorted(bal.items()) if b},
           "duplicate_journals": dupes, "expense_total": sum(cols) / 100}, open("review.json", "w"), indent=1)
PY_EOF
