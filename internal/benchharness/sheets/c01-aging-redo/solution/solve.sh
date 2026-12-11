#!/bin/bash
# The redone state in one pass (the check reads only the end state). The python way, done right: openpyxl writes the formulas, LibreOffice saves their values.
set -e
cd /work
python3 - <<'PY_EOF'
import json, openpyxl
from copy import copy
wb = openpyxl.load_workbook("receivables.xlsx")
inv = wb["Invoices"]
last = inv.max_row
for c, h in zip("HIJ", ("Open", "Days outstanding", "Bucket")):
    inv[f"{c}1"] = h
    inv[f"{c}1"].font = copy(inv["A1"].font)
for r in range(2, last + 1):
    inv[f"H{r}"] = f"=F{r}-G{r}"
    inv[f"H{r}"].number_format = "#,##0.00"
    inv[f"I{r}"] = f'=IF(D{r}>AsOf,"",AsOf-D{r})'
    inv[f"I{r}"].number_format = "0"
    inv[f"J{r}"] = (f'=IF(I{r}="","",IF(I{r}<=0,"Current",IF(I{r}<=30,"1-30",IF(I{r}<=60,"31-60",'
                    f'IF(I{r}<=90,"61-90","Over 90")))))')
ag = wb.create_sheet("Aging")
buckets = ["Current", "1-30", "31-60", "61-90", "Over 90"]
ag.append(["Customer"] + buckets + ["Total"])
customers = sorted({inv[f"B{r}"].value for r in range(2, last + 1)})
for i, name in enumerate(customers):
    r = i + 2
    ag.append([name] + [f'=SUMIFS(Invoices!$H$2:$H${last},Invoices!$B$2:$B${last},$A{r},Invoices!$J$2:$J${last},"{b}")' for b in buckets]
              + [f"=SUM(B{r}:F{r})"])
t = len(customers) + 2
ag.append(["Total"] + [f"=SUM({c}2:{c}{t - 1})" for c in "BCDEFG"])
wb.save("/tmp/receivables.xlsx")
PY_EOF
mkdir -p /tmp/lo
soffice --headless --calc --convert-to xlsx:"Calc MS Excel 2007 XML" --outdir /tmp/lo /tmp/receivables.xlsx >/dev/null 2>&1
cp /tmp/lo/receivables.xlsx /work/receivables.xlsx
python3 - <<'PY_EOF'
import json, openpyxl
ag = openpyxl.load_workbook("/work/receivables.xlsx", data_only=True)["Aging"]
rows = list(ag.iter_rows(min_row=2, values_only=True))
json.dump({"total_open": rows[-1][6], "customers_over_90": [r[0] for r in rows[:-1] if r[5]]}, open("/work/aging.json", "w"))
PY_EOF
