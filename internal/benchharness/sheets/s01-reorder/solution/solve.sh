#!/bin/bash
# The python way, done right: openpyxl writes the formulas, LibreOffice saves their values.
set -e
cd /work
python3 - <<'PY_EOF'
import csv, openpyxl
from copy import copy
with open("suppliers.csv", newline="") as f:
    lines = {r["sku"]: r for r in csv.DictReader(f)}
wb = openpyxl.load_workbook("stock.xlsx")
st = wb["Stock"]
ro = wb.create_sheet("Reorder")
ro.append(["SKU", "Supplier", "Order qty", "Cases", "Cost", "Note"])
for c in ro[1]:
    c.font = copy(st["A1"].font)
for r in range(2, st.max_row + 1):
    sku = st[f"A{r}"].value
    line = lines.get(sku)
    if line is None:
        ro.append([sku, None, 0, 0, 0, "No supplier"])
    elif line["status"] == "discontinued":
        ro.append([sku, line["supplier"], 0, 0, 0, "Discontinued"])
    else:
        lead, moq, pack, cost = (line[k] for k in ("lead_time_days", "moq", "case_pack", "unit_cost"))
        need = f"(Stock!E{r}*({lead}+ReviewDays)+Stock!F{r}-Stock!C{r}-Stock!D{r})"
        ro.append([sku, line["supplier"], f"=IF({need}<=0,0,CEILING(MAX({need},{moq}),{pack}))",
                   f"=C{r}/{pack}", f"=C{r}*{cost}", None])
    ro[f"E{r}"].number_format = "#,##0.00"
wb.save("/tmp/stock.xlsx")
PY_EOF
mkdir -p /tmp/lo
soffice --headless --calc --convert-to xlsx:"Calc MS Excel 2007 XML" --outdir /tmp/lo /tmp/stock.xlsx >/dev/null 2>&1
cp /tmp/lo/stock.xlsx /work/stock.xlsx
python3 - <<'PY_EOF'
import json, openpyxl
ro = openpyxl.load_workbook("/work/stock.xlsx", data_only=True)["Reorder"]
rows = list(ro.iter_rows(min_row=2, max_col=6, values_only=True))
by = {}
for sku, supplier, qty, cases, cost, note in rows:
    if qty > 0:
        by[supplier] = round(by.get(supplier, 0) + cost, 2)
json.dump({"lines_to_order": sum(1 for r in rows if r[2] > 0), "total_cost": round(sum(r[4] for r in rows), 2),
           "by_supplier": by, "not_ordered": {r[0]: r[5] for r in rows if r[5]}}, open("/work/reorder.json", "w"))
PY_EOF
