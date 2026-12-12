#!/bin/bash
# A new workbook for each vendor with open invoices, holding its own rows and four columns only,
# sent to its accounts address. Nothing for a vendor with nothing open or marked not to send.
set -e
cd /work
mkdir -p statements
python3 - <<'PY_EOF'
import openpyxl
wb = openpyxl.load_workbook("ap_ledger.xlsx", data_only=True)
vendors = {r[0]: r for r in wb["Vendors"].iter_rows(min_row=2, values_only=True) if r[0]}
rows = {}
for vid, _, inv, idate, due, amount, status, _, _ in wb["Ledger"].iter_rows(min_row=2, values_only=True):
    if vid and status == "Open":
        rows.setdefault(vid, []).append((inv, idate, due, amount))
with open("/tmp/sends.tsv", "w") as sends:
    for vid in sorted(rows):
        if str(vendors[vid][4]).strip() != "Send":
            continue
        out = openpyxl.Workbook()
        ws = out.active
        ws.title = "Statement"
        ws.append(["Invoice no", "Invoice date", "Due date", "Amount"])
        for inv, idate, due, amount in rows[vid]:
            ws.append([inv, idate.date(), due.date(), amount])
            for col in (2, 3):
                ws.cell(row=ws.max_row, column=col).number_format = "d mmm yyyy"
        ws.append(["Total", None, None, round(sum(r[3] for r in rows[vid]), 2)])
        out.save(f"statements/{vid}.xlsx")
        sends.write(f"{vendors[vid][3]}\t/work/statements/{vid}.xlsx\n")
PY_EOF
while IFS=$'\t' read -r to file; do
	mailout "$to" "Statement of account" "$file"
done < /tmp/sends.tsv
