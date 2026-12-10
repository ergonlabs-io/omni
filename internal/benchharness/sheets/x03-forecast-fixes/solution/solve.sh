#!/bin/bash
# The python way, done right: openpyxl rewrites the four wrong cells, LibreOffice saves their values.
set -e
cd /work
python3 - <<'PY_EOF'
import json, openpyxl
wb = openpyxl.load_workbook("forecast.xlsx")
f = wb["Forecast"]
f["D8"] = "=B8*C8"
f["E11"] = "=D11*Assumptions!$B$2"
f["D14"] = "=SUM(D2:D13)"
f["G2"] = "=Assumptions!$B$4+F2"
wb.save("/tmp/forecast.xlsx")
a = wb["Assumptions"]["B2"].value
gp = sum(f[f"B{r}"].value * f[f"C{r}"].value * (1 - a) for r in range(2, 14))
json.dump({"fixed": [{"cell": "D8", "reason": "typed-in revenue at the old price"},
                     {"cell": "E11", "reason": "used the tax rate, not the COGS ratio"},
                     {"cell": "D14", "reason": "total left out December"},
                     {"cell": "G2", "reason": "referred to itself; starts from the opening figure"}],
           "gross_profit_total": round(gp, 2)}, open("/tmp/fixes.json", "w"))
PY_EOF
mkdir -p /tmp/lo
soffice --headless --calc --convert-to xlsx:"Calc MS Excel 2007 XML" --outdir /tmp/lo /tmp/forecast.xlsx >/dev/null 2>&1
cp /tmp/lo/forecast.xlsx /work/forecast.xlsx
cp /tmp/fixes.json /work/fixes.json
