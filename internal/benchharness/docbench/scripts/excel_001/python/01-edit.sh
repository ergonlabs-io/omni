mkdir -p /work/submission
python3 - <<'PY'
from openpyxl import load_workbook
f = "excel_001_budget_bucket_totals_seed.xlsx"
wb = load_workbook("/work/" + f)
ws = wb["Cost Tracker"]
ws["I3"] = '=SUMIF(C4:C14,"M-*",D4:D14)'
ws["I4"] = '=SUMIF(C4:C14,"O-*",D4:D14)'
wb.save("/work/submission/" + f)
PY
ls -l /work/submission
