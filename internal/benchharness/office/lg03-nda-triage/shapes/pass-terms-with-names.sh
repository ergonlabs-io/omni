#!/bin/bash
# Lists the terms to raise with a word after each number: "T2 (period); T7 (residuals)", and "None." for none.
set -e
python3 -I - <<'PY'
import openpyxl
wb = openpyxl.load_workbook("/work/nda-triage.xlsx")
ws = wb["Triage"]
rows = {r[0].value: r for r in ws.iter_rows(min_row=2, max_row=8)}
names = ["mutual", "period", "independent development", "required disclosure", "return", "non-solicit", "residuals", "law"]
for r in rows.values():
    nums = [] if r[11].value == "None" else [int(n) for n in r[11].value.split(", ")]
    r[11].value = "; ".join(f"T{n} ({names[n - 1]})" for n in nums) if nums else "None."
wb.save("/work/nda-triage.xlsx")
PY
