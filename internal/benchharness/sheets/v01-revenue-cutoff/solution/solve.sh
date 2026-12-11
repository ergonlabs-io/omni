#!/bin/bash
# Works the figures out from the register, checks them against the ledger extract when it is there, and adds
# the Revenue sheet with typed numbers. No formulas, so openpyxl saving the file leaves no value empty.
set -e
cd /work
python3 - <<'PY_EOF'
import csv, datetime as dt, json, os
from collections import defaultdict
import openpyxl

wb = openpyxl.load_workbook("sales_mar.xlsx")
rev, dfr, tax = defaultdict(float), defaultdict(float), 0.0
end = dt.datetime(2027, 3, 31)
for no, cust, inv, dlv, net, t, gross in wb["Invoices"].iter_rows(min_row=2, values_only=True):
    rev[cust] += net if (dlv.year, dlv.month) == (2027, 3) else 0
    dfr[cust] += net if inv <= end < dlv else 0
    tax += t if (inv.year, inv.month) == (2027, 3) else 0
customers = sorted(set(rev) | set(dfr))
total, deferred = round(sum(rev.values()), 2), round(sum(dfr.values()), 2)
if os.path.exists("ledger_mar.csv"):
    ledger = {r["account"]: -float(r["amount"].replace(",", "")) for r in csv.DictReader(open("ledger_mar.csv"))}
    assert (ledger["4000"], ledger["2300"], ledger["2200"]) == (total, deferred, round(tax, 2)), ledger
ws = wb.create_sheet("Revenue")
ws.append(["Customer", "March revenue", "Deferred at 31 March"])
for c in customers:
    ws.append([c, round(rev[c], 2), round(dfr[c], 2)])
ws.append(["Total", total, deferred])
for row in ws.iter_rows(min_row=2, min_col=2, max_col=3):
    for cell in row:
        cell.number_format = "#,##0.00"
wb.save("sales_mar.xlsx")
json.dump({"march_revenue": total, "deferred": deferred, "output_tax_march_invoices": round(tax, 2)},
          open("revenue.json", "w"))
PY_EOF
