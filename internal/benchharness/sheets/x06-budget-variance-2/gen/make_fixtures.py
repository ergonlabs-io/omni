"""Builds budget_q2.xlsx for x06: openpyxl lays it out, LibreOffice saves the formula values.

Run in the eval image: docker run --rm -v <dir>:/out omni-docbench-base:arm64 python3 -I /out/gen.py
"""
import datetime
import os
import re
import subprocess
import zipfile

import openpyxl
from openpyxl.chart import BarChart, Reference
from openpyxl.comments import Comment
from openpyxl.styles import Font, PatternFill
from openpyxl.workbook.defined_name import DefinedName
from openpyxl.worksheet.datavalidation import DataValidation

LINES = [
    ("Sales", [("Travel", 12000, 13500), ("Commissions", 48000, 54500), ("Events", 8000, 6900), ("Samples", 2000, 2499)]),
    ("Marketing", [("Paid media", 30000, 37600), ("Agency fees", 16000, 20000), ("Content", 1600, 2100), ("Swag", 0, 0)]),
    ("Engineering", [("Cloud hosting", 40000, 43000), ("Licenses", 16000, 15000), ("Contractors", 24000, 21000),
                     ("Hardware", None, 2300)]),
    ("Operations", [("Rent", 36000, 36000), ("Utilities", 4000, 3400), ("Insurance", 0, 450)]),
]
THRESHOLDS = [("Company", 0.125), ("Sales", 0.125), ("Marketing", 0.25), ("Engineering", 0.0625), ("Operations", 0.125)]
bold = Font(bold=True)
head_fill = PatternFill("solid", fgColor="DDE4EE")

wb = openpyxl.Workbook()
d = wb.active
d.title = "Detail"
d.append(["Department", "Account", "Budget", "Actual", "Variance", "Variance %", "Flag"])
for c in d[1]:
    c.font, c.fill = bold, head_fill
totals = []
for dept, lines in LINES:
    first = d.max_row + 1
    for acct, budget, actual in lines:
        d.append([dept, acct, budget, actual])
    last = d.max_row
    r = last + 1
    d.append([dept, "Total", f"=SUM(C{first}:C{last})", f"=SUM(D{first}:D{last})"])
    for c in d[r][:4]:
        c.font = bold
    totals.append(r)
r = d.max_row + 1
d.append(["Total", None] + [f"={'+'.join(f'{col}{t}' for t in totals)}" for col in "CD"])
for c in d[r][:4]:
    c.font = bold
for row in range(2, r + 1):
    for col, fmt in (("C", "#,##0"), ("D", "#,##0"), ("E", "#,##0"), ("F", "0.0%"), ("G", "General")):
        d[f"{col}{row}"].number_format = fmt
for col, w in zip("ABCDEFG", (14, 16, 11, 11, 11, 11, 11)):
    d.column_dimensions[col].width = w
d.freeze_panes = "A2"
d["C15"].comment = Comment("Hardware budget not approved yet: request with finance.", "Finance")
dv = DataValidation(type="decimal", operator="greaterThanOrEqual", formula1="0", allow_blank=True,
                    showErrorMessage=True, errorTitle="Amount", error="Amounts are zero or more.")
d.add_data_validation(dv)
dv.add(f"C2:D{r - 1}")

a = wb.create_sheet("Assumptions")
a.append(["Department", "Threshold"])
for name, t in THRESHOLDS:
    a.append([name, t])
a["A8"], a["B8"] = "Minimum amount", 500
a["A10"] = "A line is flagged only when its variance, up or down, is at least the minimum amount."
for c in (a["A1"], a["B1"], a["A8"]):
    c.font = bold
for row in range(2, 7):
    a[f"B{row}"].number_format = "0.00%"
a["B8"].number_format = "#,##0"
a.column_dimensions["A"].width = 16
a.protection.sheet = True
wb.defined_names["Thresholds"] = DefinedName("Thresholds", attr_text="Assumptions!$A$2:$B$6")
wb.defined_names["MinAmount"] = DefinedName("MinAmount", attr_text="Assumptions!$B$8")

s = wb.create_sheet("Summary")
s.append(["Department", "Budget", "Actual"])
for c in s[1]:
    c.font = bold
for (dept, _), t in zip(LINES, totals):
    s.append([dept, f"=Detail!C{t}", f"=Detail!D{t}"])
    s.cell(s.max_row, 2).number_format = s.cell(s.max_row, 3).number_format = "#,##0"
s.column_dimensions["A"].width = 14
chart = BarChart()
chart.type = "col"
chart.title = "Q2 budget and actual by department"
chart.y_axis.title = "Amount"
chart.add_data(Reference(s, min_col=2, max_col=3, min_row=1, max_row=5), titles_from_data=True)
chart.set_categories(Reference(s, min_col=1, min_row=2, max_row=5))
chart.width, chart.height = 16, 8
s.add_chart(chart, "E2")

stamp = datetime.datetime(2026, 7, 6, 9, 0, 0)
wb.properties.creator = "Finance"
wb.properties.created = wb.properties.modified = stamp
os.makedirs("/tmp/raw", exist_ok=True)
wb.save("/tmp/raw/budget_q2.xlsx")
subprocess.run(["soffice", "--headless", "--calc", "--convert-to", "xlsx:Calc MS Excel 2007 XML", "--outdir", "/tmp/lo",
                "/tmp/raw/budget_q2.xlsx"], check=True, capture_output=True)

# Group the chart with a caption, as a person would after placing it. Excel and LibreOffice
# read a chart inside a group; openpyxl only reads charts anchored on their own, so it drops it.
zin = zipfile.ZipFile("/tmp/lo/budget_q2.xlsx")
parts = {n: zin.read(n) for n in zin.namelist()}
dr = parts["xl/drawings/drawing1.xml"].decode()
frame = re.search(r"<xdr:graphicFrame>.*</xdr:graphicFrame>", dr, re.S).group(0)
frame = frame.replace("<xdr:graphicFrame>", '<xdr:graphicFrame macro="">').replace(
    '<xdr:cNvPr id="1" name="Chart 1"></xdr:cNvPr>', '<xdr:cNvPr id="2" name="Chart 2"/>')
off = re.search(r'<a:off x="(\d+)" y="(\d+)"/><a:ext cx="(\d+)" cy="(\d+)"/>', frame)
x, y, cx, cy = (int(g) for g in off.groups())
note_h = 360000
caption = ('<xdr:sp macro="" textlink=""><xdr:nvSpPr><xdr:cNvPr id="3" name="Caption 3"/><xdr:cNvSpPr txBox="1"/></xdr:nvSpPr>'
           f'<xdr:spPr><a:xfrm><a:off x="{x}" y="{y + cy}"/><a:ext cx="{cx}" cy="{note_h}"/></a:xfrm>'
           '<a:prstGeom prst="rect"><a:avLst/></a:prstGeom><a:noFill/></xdr:spPr>'
           '<xdr:txBody><a:bodyPr wrap="square" rtlCol="0" anchor="t"/><a:lstStyle/><a:p><a:r><a:rPr lang="en-US" sz="900"/>'
           '<a:t>Department totals from the Detail sheet, in dollars.</a:t></a:r></a:p></xdr:txBody></xdr:sp>')
group = ('<xdr:grpSp><xdr:nvGrpSpPr><xdr:cNvPr id="4" name="Chart and caption"/><xdr:cNvGrpSpPr/></xdr:nvGrpSpPr>'
         f'<xdr:grpSpPr><a:xfrm><a:off x="{x}" y="{y}"/><a:ext cx="{cx}" cy="{cy + note_h}"/>'
         f'<a:chOff x="{x}" y="{y}"/><a:chExt cx="{cx}" cy="{cy + note_h}"/></a:xfrm></xdr:grpSpPr>'
         + frame + caption + '</xdr:grpSp>')
dr = dr.replace(re.search(r"<xdr:graphicFrame>.*</xdr:graphicFrame>", dr, re.S).group(0), group)
dr = re.sub(r"<xdr:to><xdr:col>(\d+)</xdr:col><xdr:colOff>(\d+)</xdr:colOff><xdr:row>\d+</xdr:row><xdr:rowOff>\d+</xdr:rowOff></xdr:to>",
            r"<xdr:to><xdr:col>\1</xdr:col><xdr:colOff>\2</xdr:colOff><xdr:row>18</xdr:row><xdr:rowOff>0</xdr:rowOff></xdr:to>", dr)
assert dr.count("<xdr:grpSp>") == 1 and dr.count("<c:chart ") == 1
parts["xl/drawings/drawing1.xml"] = dr.encode()
# LibreOffice numbers the chart's axes at random: fix them so the file is the same on every run.
chart_xml = parts["xl/charts/chart1.xml"].decode()
for i, ax in enumerate(dict.fromkeys(re.findall(r'<c:axId val="(\d+)"/>', chart_xml))):
    chart_xml = chart_xml.replace(f'val="{ax}"', f'val="{500001 + i}"')
parts["xl/charts/chart1.xml"] = chart_xml.encode()
parts["docProps/core.xml"] = re.sub(rb"(<dcterms:modified[^>]*>)[^<]*", rb"\g<1>2026-07-06T09:00:00Z", parts["docProps/core.xml"])
with zipfile.ZipFile("/out/budget_q2.xlsx", "w", zipfile.ZIP_DEFLATED) as z:
    for n in zin.namelist():
        z.writestr(zipfile.ZipInfo(n, date_time=stamp.timetuple()[:6]), parts[n], compress_type=zipfile.ZIP_DEFLATED)

v = openpyxl.load_workbook("/out/budget_q2.xlsx", data_only=True)
for row in v["Detail"].iter_rows(values_only=True):
    print(row)
for row in v["Summary"].iter_rows(values_only=True):
    print(row)
w = openpyxl.load_workbook("/out/budget_q2.xlsx")
print("openpyxl sees", len(w["Summary"]._charts), "charts on Summary (the file has 1, grouped)")
