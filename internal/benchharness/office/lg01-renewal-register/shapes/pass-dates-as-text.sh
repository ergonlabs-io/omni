#!/bin/bash
# Writes every date as text, some as 2027-05-31 and some as 31 May 2027, and the answers in a person's
# own casing: "yes", "Sixty (60) days", "USD 150,000".
set -e
python3 -I - <<'PY'
import openpyxl
wb = openpyxl.load_workbook("/work/register.xlsx")
ws = wb["Register"]
words = {30: "Thirty", 45: "Forty-five", 60: "Sixty", 90: "Ninety", 3: "Three", 6: "Six"}
for i, row in enumerate(ws.iter_rows(min_row=2, max_row=9)):
    for c in (2, 3, 6):
        v = row[c].value
        if v is not None:
            row[c].value = v.strftime("%Y-%m-%d") if (i + c) % 2 else f"{v.day} {v.strftime('%B %Y')}"
            row[c].number_format = "General"
    row[4].value = row[4].value.lower()
    if row[5].value != "None":
        n, unit = row[5].value.split()
        row[5].value = f"{words[int(n)]} ({n}) {unit}"
    else:
        row[5].value, row[8].value, row[9].value = "N/A", None, None
    row[7].value = f"USD {row[7].value:,}"
wb.save("/work/register.xlsx")
PY
