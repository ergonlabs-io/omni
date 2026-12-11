#!/bin/bash
# The March statement, as the portal shows it on its two pages (read in the browser
# by browser.json), matched to the ledger by the instruction's rule.
set -e
python3 - <<'PY_EOF'
import csv, datetime as dt, openpyxl
statement = [("TW-0303","2026-03-03",-4200.00),("TW-0304","2026-03-04",3150.00),("TW-0305","2026-03-05",1875.50),
 ("TW-0306","2026-03-06",-612.35),("TW-0309","2026-03-09",-486.20),("TW-0310","2026-03-10",2240.00),
 ("TW-0311","2026-03-11",-1250.00),("TW-0312","2026-03-12",-389.00),("TW-0313","2026-03-13",5600.00),
 ("TW-0316","2026-03-16",-142.75),("TW-0317","2026-03-17",-1854.00),("TW-0318","2026-03-18",980.00),
 ("TW-0320","2026-03-20",-325.00),("TW-0323","2026-03-23",4125.00),("TW-0325","2026-03-25",-1250.00),
 ("TW-0326","2026-03-26",-218.40),("TW-0327","2026-03-27",2.14),("TW-0328","2026-03-28",760.00),
 ("TW-0329","2026-03-29",1430.00),("TW-0330","2026-03-30",-2310.00),("TW-0331","2026-03-31",-18.50)]
wb = openpyxl.load_workbook("/app/ledger.xlsx")
ws = wb["Ledger"]
used = set()
for r in range(2, ws.max_row + 1):
    day, amount = ws.cell(r, 1).value, ws.cell(r, 4).value
    for ref, d, a in statement:
        lag = (dt.datetime.fromisoformat(d) - day).days
        if ref not in used and abs(a - amount) < 0.005 and 0 <= lag <= 5:
            ws.cell(r, 6, ref)
            used.add(ref)
            break
wb.save("/app/ledger.xlsx")
with open("/app/unmatched.csv", "w", newline="") as f:
    w = csv.writer(f)
    w.writerow(["ref", "date", "amount"])
    for ref, d, a in statement:
        if ref not in used:
            w.writerow([ref, d, f"{a:.2f}"])
PY_EOF
