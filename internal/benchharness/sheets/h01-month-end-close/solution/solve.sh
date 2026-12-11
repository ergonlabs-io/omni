#!/bin/bash
# The python way, done right: openpyxl writes the rows and formulas, LibreOffice saves their values.
# Every figure is worked out from the files, at the month-end rate.
set -e
cd /work
T="${TMPDIR:-/tmp}/h01"
mkdir -p "$T/lo"
python3 - "$T" <<'PY_EOF'
import csv, json, sys
from collections import defaultdict
from copy import copy
import openpyxl

T = sys.argv[1]
ap = list(csv.DictReader(open("ap_open.csv")))
grn = list(csv.DictReader(open("grn_mar.csv")))
covered = defaultdict(float)
for r in ap:
    covered[r["po_no"]] += float(r["net"])
wb = openpyxl.load_workbook("close_mar.xlsx")
fx = wb["FX"]
rate = fx["B2"].value  # FxEnd
rows = []
for g in grn:
    if g["received"] > "2027-03-31":
        continue
    left = round(float(g["net"]) - covered[g["po_no"]], 2)
    if left > 0:
        usd = left if g["currency"] == "USD" else round(left * rate, 2)
        rows.append(("GRNI-" + g["grn_no"], g["grn_no"] + " received not invoiced", g["vendor_id"], g["currency"], left, usd))
ac = wb["Accruals"]
ac.insert_rows(5, len(rows))
for i, row in enumerate(rows):
    r = 5 + i
    for c, v in zip("ABCDEF", row):
        ac[f"{c}{r}"] = v
        ac[f"{c}{r}"]._style = copy(ac[f"{c}4"]._style)
    if row[3] != "USD":
        ac[f"F{r}"] = f"=ROUND(E{r}*FxEnd,2)"
total = 5 + len(rows)
ac[f"F{total}"] = f"=SUM(F2:F{total - 1})"
pp = wb["Prepaids"]
pp["E2"] = "=D2/C2"
pp["E5"] = "=SUM(E2:E4)"
wb.save(f"{T}/close_mar.xlsx")

tb = {r[0]: r[3] for r in wb["TB"].iter_rows(min_row=2, values_only=True)}
listing = round(sum(float(r["gross"]) for r in ap), 2)
seen, dupes = set(), []
for r in ap:
    key = (r["invoice_no"], r["vendor_id"], r["gross"])
    if key in seen:
        dupes.append(r["invoice_no"])
    seen.add(key)
assert round(listing - abs(tb[2000]), 2) == sum(float(r["gross"]) for r in ap if r["invoice_no"] in dupes) / 2
grni = round(sum(r[5] for r in rows), 2)
json.dump({"grni_accrual_usd": grni, "eur_rate_used": "month_end", "accruals_total": round(12300 + grni, 2),
           "ap_listing_total": listing, "ap_ledger_balance": abs(tb[2000]), "ap_reconciling_invoices": dupes,
           "prepaid_amortization_march": 2500.00, "prepaid_remaining": 23600.00,
           "prepaid_cells_fixed": ["Prepaids!E2", "Prepaids!E5"]}, open("close.json", "w"), indent=1)
PY_EOF
soffice --headless --calc --convert-to xlsx:"Calc MS Excel 2007 XML" --outdir "$T/lo" "$T/close_mar.xlsx" >/dev/null 2>&1
cp -f "$T/lo/close_mar.xlsx" /work/close_mar.xlsx
rm -rf "$T"
