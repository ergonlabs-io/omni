#!/bin/bash
# The parishes table at oldid 1368972376, as the browser shows it (browser.json).
set -e
python3 - <<'PY_EOF'
import openpyxl
rows = [("St Helier", 35822, 10.6), ("Grouville", 5401, 7.8), ("St Brelade", 11012, 12.8), ("St Clement", 9925, 4.2),
        ("St John", 3051, 8.7), ("St Lawrence", 5561, 9.5), ("St Martin", 3948, 10.3), ("St Mary", 1818, 6.5),
        ("St Ouen", 4206, 15), ("St Peter", 5264, 11.6), ("St Saviour", 13904, 9.3), ("Trinity", 3355, 12.3)]
wb = openpyxl.Workbook()
ws = wb.active
ws.title = "Parishes"
ws.append(["Parish", "Population 2021", "Area km2"])
for r in rows:
    ws.append(list(r))
ws.append(["Total", "=SUM(B2:B13)", "=SUM(C2:C13)"])
wb.save("/app/jersey-parishes.xlsx")
PY_EOF
