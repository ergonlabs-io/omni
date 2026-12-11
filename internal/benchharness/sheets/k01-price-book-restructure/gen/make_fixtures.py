"""Makes k01's pricebook.xlsx: a price list someone dressed carefully. All content is made up.

Run in the eval's base image so the bytes repeat:
    docker run --rm -v <task dir>:/task omni-docbench-base:arm64 python3 -I /task/gen/make_fixtures.py /task/environment
openpyxl lays it out and LibreOffice saves the formula values, as x06's does. The comments sit on a row above
the insertion (E7), one between it and the removed row (F12) and one below both (D19), so each moves by a
different amount.
"""
import datetime as dt
import io
import os
import re
import subprocess
import sys
import zipfile

import openpyxl
from openpyxl.chart import BarChart, LineChart, Reference
from openpyxl.comments import Comment
from openpyxl.formatting.rule import CellIsRule
from openpyxl.styles import Alignment, Font, PatternFill
from openpyxl.workbook.defined_name import DefinedName
from openpyxl.worksheet.datavalidation import DataValidation

OUT = sys.argv[1]
STAMP = (2027, 4, 10, 9, 0, 0)
NF, PP, QF, RT, SP = "Northgate Fasteners", "Pellam Packaging", "Quillon Freight", "Rasko Tools", "Sable Paper"
PRODUCTS = [  # SKU, description, supplier, status, unit cost, list price, updated
    ("A-100", "Hex bolt M6x20, box of 100", NF, "Active", 2.40, 3.95, "2027-01-15"),
    ("A-110", "Flange nut M6, box of 100", NF, "Active", 0.88, 1.60, "2027-01-15"),
    ("A-120", "Washer M6, box of 200", NF, "Active", 0.50, 0.95, "2027-01-15"),
    ("A-130", "Wood screw 4x40, box of 200", NF, "Active", 1.25, 2.30, "2027-02-01"),
    ("A-140", "Anchor plug 8 mm, box of 50", NF, "Hold", 0.75, 1.10, "2027-02-01"),
    ("B-200", "Carton 30x20x15", PP, "Active", 0.85, 1.45, "2027-03-01"),
    ("B-210", "Carton 40x30x30", PP, "Active", 1.40, 2.20, "2027-03-01"),
    ("B-220", "Carton 60x40x40", PP, "Active", 2.10, 3.10, "2027-03-01"),
    ("B-230", "Mailer bag, A4", PP, "Active", 0.64, 1.20, "2027-03-01"),
    ("B-240", "Bubble roll 50 m", PP, "Active", 1.95, 3.40, "2027-03-01"),
    ("C-300", "Copy paper A4, box", SP, "Active", 9.00, 14.50, "2027-02-10"),
    ("C-305", "Copy paper A3, box", SP, "Active", 15.20, 23.00, "2027-02-10"),
    ("C-310", "Thermal rolls 80 mm, pack of 20", SP, "Retired", 3.10, 4.90, "2026-11-02"),
    ("C-320", "Kraft paper roll", SP, "Active", 12.40, 18.90, "2027-02-10"),
    ("D-400", "Torque wrench 3/8 in", RT, "Active", 18.00, 29.50, "2027-01-20"),
    ("D-410", "Socket set 1/2 in", RT, "Active", 42.00, 68.00, "2027-01-20"),
    ("D-420", "Hex key set", RT, "Active", 6.20, 11.50, "2027-01-20"),
    ("D-430", "Utility knife", RT, "Hold", 3.10, 5.95, "2027-01-20"),
    ("D-440", "Tape measure 5 m", RT, "Active", 4.40, 7.90, "2027-01-20"),
    ("E-500", "Pallet slot, per week", QF, "Active", 22.00, 30.00, "2027-03-05"),
    ("E-510", "Courier parcel, next day", QF, "Active", 6.50, 9.00, "2027-03-05"),
    ("A-150", "Cable tie 200 mm, bag of 100", NF, "Active", 3.15, 5.40, "2027-02-01"),
    ("A-160", "Nylon nut M8, box of 100", NF, "Active", 1.10, 2.05, "2027-02-01"),
    ("F-600", "Gift card holder, pack of 50", SP, "Active", 4.80, 8.75, "2027-02-10"),
]
COMMENTS = {"E7": "Contract price to June.", "F12": "List price agreed with key accounts.",
            "D19": "On hold: supplier recall of the 2026 batch."}
bold, head = Font(bold=True), PatternFill("solid", fgColor="DDE4EE")


def pin(data, stamp=STAMP):
    src, buf = zipfile.ZipFile(io.BytesIO(data)), io.BytesIO()
    with zipfile.ZipFile(buf, "w", zipfile.ZIP_DEFLATED) as out:
        for info in src.infolist():
            body = src.read(info.filename)
            if info.filename == "docProps/core.xml":
                when = "%04d-%02d-%02dT%02d:%02d:%02dZ" % stamp
                body = re.sub(rb"(<dcterms:(?:created|modified)[^>]*>)[^<]*", rb"\g<1>" + when.encode(), body)
            if info.filename.startswith("xl/charts/chart"):  # LibreOffice numbers the axes at random
                text = body.decode()
                for i, ax in enumerate(dict.fromkeys(re.findall(r'<c:axId val="(\d+)"/>', text))):
                    text = text.replace(f'val="{ax}"', f'val="{500001 + 10 * int(info.filename[15:-4]) + i}"')
                body = text.encode()
            z = zipfile.ZipInfo(info.filename, stamp)
            z.compress_type, z.external_attr = zipfile.ZIP_DEFLATED, 0o644 << 16
            out.writestr(z, body)
    return buf.getvalue()


wb = openpyxl.Workbook()
p = wb.active
p.title = "Prices"
p.append(["SKU", "Description", "Supplier", "Status", "Unit cost", "List price", "Margin %", "Updated"])
for c in p[1]:
    c.font, c.fill = bold, head
for sku, desc, sup, status, cost, price, upd in PRODUCTS:
    p.append([sku, desc, sup, status, cost, price, None, dt.date.fromisoformat(upd)])
    r = p.max_row
    p[f"G{r}"] = f"=(F{r}-E{r})/F{r}"
    p[f"E{r}"].number_format = p[f"F{r}"].number_format = "#,##0.00"
    p[f"G{r}"].number_format = "0.0%"
    p[f"H{r}"].number_format = "yyyy-mm-dd"
last = p.max_row
assert last == 25
for col, w in zip("ABCDEFGH", (8, 30, 20, 9, 10, 10, 10, 11)):
    p.column_dimensions[col].width = w
p.freeze_panes = "A2"
p.auto_filter.ref = f"A1:H{last}"
for ref, text in COMMENTS.items():
    p[ref].comment = Comment(text, "Pricing")
dv = DataValidation(type="list", formula1="StatusList", allow_blank=False, showErrorMessage=True,
                    errorTitle="Status", error="Pick a status from the list.")
p.add_data_validation(dv)
dv.add(f"D2:D{last}")
p.conditional_formatting.add(f"G2:G{last}", CellIsRule(operator="lessThan", formula=["0.2"],
                                                       fill=PatternFill("solid", bgColor="F4C7C3")))
p.conditional_formatting.add(f"G2:G{last}", CellIsRule(operator="greaterThan", formula=["0.45"],
                                                       fill=PatternFill("solid", bgColor="C6EFCE")))

d = wb.create_sheet("Dashboard")
d["A1"] = "Price book: margins at a glance"
d["A1"].font = Font(bold=True, size=14)
d["A1"].alignment = Alignment(horizontal="center")
d.merge_cells("A1:F1")
d["A3"], d["B3"] = "Average margin", f"=AVERAGE(Prices!G2:G{last})"
d["A4"], d["B4"] = "Active products", f'=COUNTIF(Prices!D2:D{last},"Active")'
d["B3"].number_format = "0.0%"
d.column_dimensions["A"].width = 18
bar = BarChart()
bar.type, bar.title, bar.legend = "col", "Margin by product", None
bar.add_data(Reference(p, min_col=7, min_row=2, max_row=last), titles_from_data=False)
bar.set_categories(Reference(p, min_col=1, min_row=2, max_row=last))
bar.width, bar.height = 18, 8
d.add_chart(bar, "A6")
line = LineChart()
line.title, line.legend = "List price by product", None
line.add_data(Reference(p, min_col=6, min_row=2, max_row=last), titles_from_data=False)
line.set_categories(Reference(p, min_col=1, min_row=2, max_row=last))
line.width, line.height = 18, 8
d.add_chart(line, "A23")

ls = wb.create_sheet("Lists")
ls["A1"], ls["C1"], ls["D1"] = "Status", "Minimum margin", 0.20
ls["A1"].font = ls["C1"].font = bold
for i, s in enumerate(["Active", "Hold", "Retired"]):
    ls[f"A{i + 2}"] = s
ls["D1"].number_format = "0%"
ls.protection.sheet = True
wb.defined_names["StatusList"] = DefinedName("StatusList", attr_text="Lists!$A$2:$A$4")
wb.defined_names["PriceRows"] = DefinedName("PriceRows", attr_text=f"Prices!$A$2:$H${last}")
wb.defined_names["MinMargin"] = DefinedName("MinMargin", attr_text="Lists!$D$1")

wb.properties.creator = "Pricing"
wb.properties.created = wb.properties.modified = dt.datetime(*STAMP)
os.makedirs("/tmp/raw", exist_ok=True)
wb.save("/tmp/raw/pricebook.xlsx")
subprocess.run(["soffice", "--headless", "--calc", "--convert-to", "xlsx:Calc MS Excel 2007 XML", "--outdir", "/tmp/lo",
                "/tmp/raw/pricebook.xlsx"], check=True, capture_output=True)
with open("/tmp/lo/pricebook.xlsx", "rb") as f:
    data = pin(f.read())
with open(os.path.join(OUT, "pricebook.xlsx"), "wb") as f:
    f.write(data)

# What came out, for a person to look at.
w = openpyxl.load_workbook(os.path.join(OUT, "pricebook.xlsx"))
v = openpyxl.load_workbook(os.path.join(OUT, "pricebook.xlsx"), data_only=True)
ps = w["Prices"]
print("names", {n: w.defined_names[n].attr_text for n in w.defined_names})
print("filter", ps.auto_filter.ref, "panes", ps.freeze_panes)
print("validations", [(x.sqref, x.formula1) for x in ps.data_validations.dataValidation])
print("cf", [(str(cf.sqref), [(r.operator, r.formula) for r in cf.rules]) for cf in ps.conditional_formatting])
print("comments", [(c.coordinate, c.comment.text) for row in ps.iter_rows() for c in row if c.comment])
print("dashboard", [(c.coordinate, c.value) for row in w["Dashboard"].iter_rows() for c in row if c.value],
      [(c.coordinate, c.value) for row in v["Dashboard"].iter_rows() for c in row if c.value])
with zipfile.ZipFile(os.path.join(OUT, "pricebook.xlsx")) as z:
    for n in sorted(z.namelist()):
        if n.startswith("xl/charts/chart"):
            print(n, re.findall(r"<c:f>([^<]*)</c:f>", z.read(n).decode()))
    print(sorted(z.namelist()))
print("G2", v["Prices"]["G2"].value, w["Prices"]["G2"].value, w["Lists"].protection.sheet)
