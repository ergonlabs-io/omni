#!/bin/bash
# The same answer as a person might leave it: themes in their own order and other capitals, '&' for 'and', a count one off between two neighbouring themes, counts typed as text, quotes in curly marks with a trailing ellipsis and cut to part of the sentence, item ids in lower case and an email named with its .eml.
set -e
python3 -I - <<'PY'
import openpyxl
wb = openpyxl.load_workbook("/work/feedback-summary.xlsx")
ts, qs = wb["Themes"], wb["Quotes"]
src = openpyxl.load_workbook("/work/feedback.xlsx", data_only=True)
fb = [r for r in src["Feedback"].iter_rows(min_row=2, values_only=True) if r[0]]
row = lambda ws, name: next(r for r in range(2, ws.max_row + 1) if ws.cell(r, 1).value == name)

rows = [[c.value for c in r] for r in ts.iter_rows(min_row=2)]
ts.delete_rows(2, ts.max_row)
for name, n, b in sorted(rows, key=lambda r: r[0]):
    n = n - 1 if name == "Mobile app" else n + 1 if name == "Other" else n
    ts.append([name.upper().replace(" AND ", " & "), str(n), b])
for r in range(2, qs.max_row + 1):
    qs.cell(r, 1).value = qs.cell(r, 1).value.lower()
    item, quote = qs.cell(r, 2).value, qs.cell(r, 4).value
    qs.cell(r, 2).value = item.lower() + (".eml" if item.startswith("E-") else "")
    words = quote.rstrip(".").split(" ")
    qs.cell(r, 4).value = "“" + " ".join(words[: max(5, len(words) - 3)]) + "…”"
    qs.cell(r, 3).value = "  " + qs.cell(r, 3).value.upper()
wb._sheets.reverse()
wb.save("/work/feedback-summary.xlsx")
PY
