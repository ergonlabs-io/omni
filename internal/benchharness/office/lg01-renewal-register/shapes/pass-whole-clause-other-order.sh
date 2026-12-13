#!/bin/bash
# Lists the agreements in another order, and copies each notice clause inside curly
# quotes and with the line breaks a PDF gives.
set -e
python3 -I - <<'PY'
import openpyxl
wb = openpyxl.load_workbook("/work/register.xlsx")
ws = wb["Register"]
rows = [[c.value for c in r] for r in ws.iter_rows(min_row=2, max_row=9)]
formats = [c.number_format for c in ws[2]]
rows.sort(key=lambda r: r[1])
for i, r in enumerate(rows):
    if r[8] != "None":
        words = r[8].split(" ")
        r[8] = "“" + " ".join(words[:9]) + "\n" + " ".join(words[9:]) + "”"
    for c, v in enumerate(r):
        cell = ws.cell(row=2 + i, column=c + 1)
        cell.value = v
        cell.number_format = formats[c]
wb.save("/work/register.xlsx")
PY
