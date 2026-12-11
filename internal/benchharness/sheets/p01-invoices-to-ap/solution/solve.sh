#!/bin/bash
# The shell way, done right: pdftotext for the PDFs with text, tesseract for the scan, openpyxl
# for the rows (copying row 3's styles), the scratch work kept out of /work.
set -e
scratch=$(mktemp -d)
for f in /work/invoices/*.pdf; do
	name=$(basename "$f" .pdf)
	pdftotext "$f" "$scratch/$name.txt"
	if [ -z "$(tr -d '[:space:]' < "$scratch/$name.txt")" ]; then
		pdftoppm -r 200 -png "$f" "$scratch/$name"
		tesseract "$scratch/$name-1.png" "$scratch/$name" --psm 6 2>/dev/null
	fi
done
SCRATCH="$scratch" python3 - <<'PY_EOF'
import datetime as dt, glob, json, os, re
from copy import copy
import openpyxl

scratch = os.environ["SCRATCH"]
wb = openpyxl.load_workbook("/work/ap.xlsx")
inv, ven = wb["Invoices"], wb["Vendors"]
vendors = {r[1]: (r[0], r[2]) for r in ven.iter_rows(min_row=2, values_only=True) if r[0]}
have = {(r[0], str(r[1])) for r in inv.iter_rows(min_row=2, values_only=True) if r[0]}
money = lambda pat, t: float(re.search(pat, t, re.M).group(1).replace(",", ""))
seen, rows, dups = set(), [], set()
for path in sorted(glob.glob(f"{scratch}/*.txt")):
    t = open(path).read()
    lines = [l.strip() for l in t.splitlines() if l.strip()]
    vid, terms = vendors[lines[0]]
    credit = lines[1].upper().startswith("CREDIT")
    no = re.search(r"no:\s*(\S+)", t).group(1)
    m = re.search(r"date:\s*(\d{4})-(\d{2})-(\d{2})", t)
    if m:
        date = dt.datetime(int(m[1]), int(m[2]), int(m[3]))
    else:
        m = re.search(r"\(DD/MM/YYYY\):\s*(\d{2})/(\d{2})/(\d{4})", t)
        date = dt.datetime(int(m[3]), int(m[2]), int(m[1]))
    m = re.search(r"Terms:\s*Net\s*(\d+)", t)
    days = int(m[1]) if m else terms
    net, tax, total = money(r"^Net:\s*([\d,.]+)", t), money(r"^Tax[^:]*:\s*([\d,.]+)", t), money(r"^Total[^:]*:\s*([\d,.]+)", t)
    key = (vid, no)
    if key in have or key in seen:
        dups.add(no)
        continue
    seen.add(key)
    sign = -1 if credit else 1
    due = None if credit else date + dt.timedelta(days=days)
    rows.append([vid, no, date, due, sign * net, sign * tax, sign * total, os.path.basename(path)[:-4] + ".pdf"])
start = inv.max_row + 1
for i, row in enumerate(rows):
    r = start + i
    for c, v in enumerate(row, start=1):
        cell = inv.cell(r, c, v)
        tmpl = inv.cell(3, c)
        cell.font, cell.border, cell.alignment = copy(tmpl.font), copy(tmpl.border), copy(tmpl.alignment)
        cell.fill, cell.number_format = copy(tmpl.fill), tmpl.number_format
wb.save("/work/ap.xlsx")
payable = sum(r[6] for r in inv.iter_rows(min_row=2, values_only=True) if isinstance(r[6], (int, float)))
with open("/work/ap_summary.json", "w") as f:
    json.dump({"rows_added": len(rows), "duplicates": sorted(dups), "total_payable": round(payable, 2)}, f)
PY_EOF
rm -rf "$scratch"
