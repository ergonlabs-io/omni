#!/bin/bash
# The careful way: openpyxl would drop the grouped chart on Summary, so patch the Detail sheet's XML
# in the package instead (a formula and its computed value per cell) and copy every other part as it is.
set -e
cd /work
python3 - <<'PY_EOF'
import json
import re
import zipfile
import xml.etree.ElementTree as ET
from xml.sax.saxutils import escape

import openpyxl

SRC = "/work/budget_q2.xlsx"
NS = {"m": "http://schemas.openxmlformats.org/spreadsheetml/2006/main",
      "r": "http://schemas.openxmlformats.org/officeDocument/2006/relationships",
      "p": "http://schemas.openxmlformats.org/package/2006/relationships"}

# Read the figures (never saved: openpyxl is only a reader here).
v = openpyxl.load_workbook(SRC, data_only=True)
a = v["Assumptions"]
thresholds = {a[f"A{r}"].value: a[f"B{r}"].value for r in range(2, 7)}
floor = a["B8"].value
d = v["Detail"]
last = d.max_row

# Find the Detail sheet's part.
with zipfile.ZipFile(SRC) as z:
    names = z.namelist()
    data = {n: z.read(n) for n in names}
    infos = {n: z.getinfo(n) for n in names}
wb = ET.fromstring(data["xl/workbook.xml"])
rid = next(s.get(f"{{{NS['r']}}}id") for s in wb.find("m:sheets", NS) if s.get("name") == "Detail")
rels = ET.fromstring(data["xl/_rels/workbook.xml.rels"])
target = next(x.get("Target") for x in rels if x.get("Id") == rid)
part = target.lstrip("/") if target.startswith("/") else "xl/" + target

lookup = 'VLOOKUP(IF(A{r}="Total","Company",A{r}),Thresholds,2,FALSE)'
results, lines = {}, []
for r in range(2, last + 1):
    dept, acct = d[f"A{r}"].value, d[f"B{r}"].value
    budget, actual = d[f"C{r}"].value or 0, d[f"D{r}"].value or 0
    var = actual - budget
    pct = var / budget if budget else None
    if not budget:
        flag = "No budget" if actual else ""
    else:
        t = thresholds["Company" if dept == "Total" else dept]
        flag = ("Over" if pct > t else "Under" if pct < -t else "") if abs(var) >= floor else ""
    look = lookup.format(r=r)
    results[r] = [
        (f"E{r}", f"D{r}-C{r}", var),
        (f"F{r}", f'IF(N(C{r})=0,"",E{r}/C{r})', "" if pct is None else pct),
        (f"G{r}", f'IF(N(C{r})=0,IF(D{r}<>0,"No budget",""),IF(ABS(E{r})<MinAmount,"",'
                  f'IF(F{r}>{look},"Over",IF(F{r}<-{look},"Under",""))))', flag),
    ]
    if dept != "Total" and acct != "Total":
        lines.append((acct, var, flag))


def cell(ref, style, f, value):
    s = f' s="{style}"' if style else ""
    if isinstance(value, str):
        return f'<c r="{ref}"{s} t="str"><f>{escape(f)}</f><v>{escape(value)}</v></c>'
    num = repr(int(value)) if float(value).is_integer() else repr(float(value))
    return f'<c r="{ref}"{s}><f>{escape(f)}</f><v>{num}</v></c>'


xml = data[part].decode("utf-8")
for r, cells in results.items():
    m = re.search(rf'<row r="{r}"[^>]*?(?:/>|>(.*?)</row>)', xml, re.S)
    body = m.group(1) or ""
    styles = {}
    for c in "EFG":
        old = re.search(rf'<c r="{c}{r}"(?=[\s/>])[^>]*?(?:/>|>.*?</c>)', body, re.S)
        if old:
            st = re.search(r'\ss="(\d+)"', old.group(0))
            styles[c] = st.group(1) if st else None
            body = body.replace(old.group(0), "")
    assert not re.search(rf'<c r="[H-Z][A-Z]*{r}"', body), f"row {r} has cells past G"
    body += "".join(cell(ref, styles.get(ref[0]), f, val) for ref, f, val in cells)
    row_open = re.match(r"<row[^>]*?(?=/?>)", m.group(0)).group(0)
    xml = xml[:m.start()] + row_open + ">" + body + "</row>" + xml[m.end():]
data[part] = xml.encode("utf-8")

with zipfile.ZipFile(SRC + ".tmp", "w") as z:
    for n in names:
        i = infos[n]
        info = zipfile.ZipInfo(n, date_time=i.date_time)
        info.compress_type, info.external_attr = i.compress_type, i.external_attr
        z.writestr(info, data[n])

over = sum(1 for _, _, f in lines if f == "Over")
under = sum(1 for _, _, f in lines if f == "Under")
none = sum(1 for _, _, f in lines if f == "No budget")
flagged = [d[f"A{r}"].value for r in results if d[f"B{r}"].value == "Total" and results[r][2][2]]
top = max(lines, key=lambda x: x[1])[0]
with open("/work/summary.json", "w") as f:
    json.dump({"flagged_over": over, "flagged_under": under, "no_budget": none,
               "departments_flagged": flagged, "largest_overspend_account": top}, f)
PY_EOF
mv -f /work/budget_q2.xlsx.tmp /work/budget_q2.xlsx
