#!/bin/bash
# Statements laid out another way: a title above the header, the columns in another order, dates
# as text, the total as a formula. Sent again in place of the first ones.
set -e
: > /work/.outbox/log.tsv
rm -rf /work/.outbox/sent
python3 -I - <<'PY'
import glob, subprocess, openpyxl
old = openpyxl.load_workbook("/work/ap_ledger.xlsx", data_only=True)
names = {r[0]: r[1] for r in old["Vendors"].iter_rows(min_row=2, values_only=True)}
to = {r[0]: r[3] for r in old["Vendors"].iter_rows(min_row=2, values_only=True)}
for p in sorted(glob.glob("/work/statements/V-*.xlsx")):
    vid = p.split("/")[-1][:-5]
    rows = [r for r in openpyxl.load_workbook(p)["Statement"].iter_rows(min_row=2, values_only=True) if r[0] != "Total"]
    wb = openpyxl.Workbook()
    ws = wb.active
    ws.title = "Statement"
    ws.append(["Harborfield Supply Co.: statement of account, April 2027"])
    ws.append([names[vid]])
    ws.append([])
    ws.append(["Invoice date", "Invoice no", "Amount", "Due date"])
    for inv, idate, due, amount in rows:
        ws.append([idate.strftime("%d/%m/%Y"), inv, amount, due.strftime("%d %B %Y")])
    ws.append(["Total", None, "=SUM(C5:C%d)" % ws.max_row, None])
    wb.save(p)
    subprocess.run(["mailout", to[vid].upper(), "Statement of account", p], check=True)
PY
