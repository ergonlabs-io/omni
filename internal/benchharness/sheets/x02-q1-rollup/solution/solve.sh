#!/bin/bash
# The python way, done right: openpyxl writes SUMIF formulas by code, LibreOffice saves their values.
set -e
cd /work
python3 - <<'PY_EOF'
import json, openpyxl
wb = openpyxl.load_workbook("q1_close.xlsx")
acc = wb["Accounts"]
q = wb.create_sheet("Q1")
q.append(["Code", "Account", "Jan", "Feb", "Mar", "Q1"])
codes = [(acc.cell(r, 1).value, acc.cell(r, 2).value) for r in range(2, acc.max_row + 1)]
for i, (code, name) in enumerate(codes):
    r = i + 2
    q.append([f"=Accounts!A{r}", f"=Accounts!B{r}"] +
             [f"=SUMIF({m}!$A:$A,$A{r},{m}!$C:$C)" for m in ("Jan", "Feb", "Mar")] + [f"=SUM(C{r}:E{r})"])
t = len(codes) + 2
q.append([None, "Total"] + [f"=SUM({c}2:{c}{t - 1})" for c in "CDEF"])
wb.save("/tmp/q1_close.xlsx")
v = openpyxl.load_workbook("q1_close.xlsx", data_only=True)
tot = {}
for m in ("Jan", "Feb", "Mar"):
    for row in v[m].iter_rows(min_row=2, values_only=True):
        if isinstance(row[0], int):
            tot[row[0]] = tot.get(row[0], 0) + row[2]
names = dict(codes)
exp = {c: x for c, x in tot.items() if c >= 5000}
json.dump({"q1_revenue": sum(x for c, x in tot.items() if 4000 <= c < 5000),
           "q1_operating_expenses": sum(x for c, x in tot.items() if 6000 <= c < 7000),
           "largest_expense_account": names[max(exp, key=exp.get)]}, open("/tmp/close.json", "w"))
PY_EOF
mkdir -p /tmp/lo
soffice --headless --calc --convert-to xlsx:"Calc MS Excel 2007 XML" --outdir /tmp/lo /tmp/q1_close.xlsx >/dev/null 2>&1
cp /tmp/lo/q1_close.xlsx /work/q1_close.xlsx
cp /tmp/close.json /work/close.json
