#!/bin/bash
# Lists the 2024 Quillon agreement as well as the restated one that replaced it.
set -e
python3 -I - <<'PY'
import datetime as dt
import openpyxl
wb = openpyxl.load_workbook("/work/register.xlsx")
ws = wb["Register"]
ws.append(["HS-2024-007", "Quillon Freight Ltd.", dt.date(2024, 4, 1), dt.date(2027, 3, 31), "Yes", "30 days",
           dt.date(2027, 3, 1), 30000, "It then renews automatically for periods of one (1) year unless either party "
           "gives written notice of non-renewal at least thirty (30) days before the end of the current term.",
           "quillon-freight-services-2024.docx"])
wb.save("/work/register.xlsx")
PY
