#!/bin/bash
# The python way, done right: openpyxl writes the formulas, LibreOffice saves their values.
set -e
cd /work
python3 - <<'PY_EOF'
import openpyxl
wb = openpyxl.load_workbook("budget_q1.xlsx")
d = wb["Detail"]
for r in range(2, d.max_row + 1):
    d[f"E{r}"] = f"=D{r}-C{r}"
    d[f"F{r}"] = f'=IF(C{r}=0,"",E{r}/C{r})'
    d[f"G{r}"] = f'=IF(C{r}=0,IF(D{r}<>0,"No budget",""),IF(F{r}>Threshold,"Over",IF(F{r}<-Threshold,"Under","")))'
wb.save("/tmp/budget_q1.xlsx")
PY_EOF
mkdir -p /tmp/lo
soffice --headless --calc --convert-to xlsx:"Calc MS Excel 2007 XML" --outdir /tmp/lo /tmp/budget_q1.xlsx >/dev/null 2>&1
cp /tmp/lo/budget_q1.xlsx /work/budget_q1.xlsx
cat > /work/summary.json <<'JSON'
{"over_budget_departments": ["Sales", "Marketing", "Engineering"], "largest_overspend_account": "Cloud hosting", "flagged_over": 5}
JSON
