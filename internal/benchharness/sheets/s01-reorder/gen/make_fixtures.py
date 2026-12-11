"""Makes the s01 reorder fixtures: stock.xlsx and suppliers.csv. Made-up content.

Run in the eval image so openpyxl matches:
docker run --rm -v <this dir>:/out omni-docbench-base:arm64 python3 -I /out/gen.py
The zip entries and document dates are pinned, so the bytes repeat run to run.
"""
import io
import re
import zipfile
from datetime import datetime

import openpyxl
from openpyxl.comments import Comment
from openpyxl.formatting.rule import FormulaRule
from openpyxl.styles import Font, PatternFill
from openpyxl.workbook.defined_name import DefinedName

STAMP = datetime(2026, 12, 7, 9, 0, 0)
STOCK = [
    # SKU, Description, On hand, On order, Daily demand, Safety stock
    ("A-100", "Hex bolt M8 x 40, zinc", 400, 0, 30, 150),
    ("A-110", "Washer M8, flat", 900, 0, 20, 100),
    ("B-200", "Carton 400 x 300 x 200", 120, 240, 18, 60),
    ("B-210", "Carton 600 x 400 x 400", 50, 0, 4, 20),
    ("B-220", "Pallet corner board 1 m", 75, 0, 2.5, 10),
    ("C-300", "Stretch film roll 500 mm", 200, 100, 10, 60),
    ("C-310", "Kraft void fill roll", 30, 0, 6, 30),
    ("D-400", "Tape gun, heavy duty", 12, 0, 1, 5),
    ("D-410", "Strapping tensioner", 8, 0, 0.5, 4),
    ("D-420", "Box cutter, safety blade", 0, 60, 5, 25),
]
SUPPLIERS = [
    # sku, supplier, lead_time_days, moq, case_pack, unit_cost, status
    ("A-100", "Northgate Fasteners", 10, 500, 100, "0.12", "active"),
    ("A-110", "Northgate Fasteners", 7, 200, 50, "0.03", "active"),
    ("B-200", "Pellam Packaging", 21, 100, 24, "0.85", "active"),
    ("B-210", "Pellam Packaging", 21, 50, 12, "1.40", "active"),
    ("B-220", "Pellam Packaging", 21, 50, 12, "2.10", "active"),
    ("C-300", "Quillon Wrap", 10, 40, 20, "6.50", "active"),
    ("C-310", "Sable Paper", 30, 100, 25, "3.20", "discontinued"),
    ("D-400", "Rasko Tools", 14, 10, 5, "18.00", "active"),
    ("D-420", "Rasko Tools", 14, 10, 10, "4.00", "active"),
    ("E-500", "Rasko Tools", 14, 10, 10, "9.00", "active"),
]

wb = openpyxl.Workbook()
st = wb.active
st.title = "Stock"
st.append(["SKU", "Description", "On hand", "On order", "Daily demand", "Safety stock"])
for row in STOCK:
    st.append(list(row))
bold = Font(bold=True)
for c in st[1]:
    c.font = bold
for col, width in zip("ABCDEF", (10, 28, 10, 10, 14, 13)):
    st.column_dimensions[col].width = width
for r in range(2, len(STOCK) + 2):
    st[f"E{r}"].number_format = "0.0"
st.freeze_panes = "A2"
st["E1"].comment = Comment("Average units a day over the last eight weeks.", "Ops planning")
st.conditional_formatting.add(
    f"C2:C{len(STOCK) + 1}",
    FormulaRule(formula=["$C2<$F2"], fill=PatternFill("solid", start_color="FFF4CCCC", end_color="FFF4CCCC")),
)

po = wb.create_sheet("Policy")
po["A1"] = "Review period (days)"
po["B1"] = 14
po["A2"] = "Order day"
po["B2"] = "Monday, every second week"
po["A1"].font = bold
po["A2"].font = bold
po.column_dimensions["A"].width = 22
po.column_dimensions["B"].width = 28
wb.defined_names["ReviewDays"] = DefinedName("ReviewDays", attr_text="Policy!$B$1")

wb.properties.creator = "Ops planning"
wb.properties.created = STAMP
buf = io.BytesIO()
wb.save(buf)

# openpyxl stamps the save time: pin it, and the zip entry times, so a rerun gives the same bytes.
src = zipfile.ZipFile(io.BytesIO(buf.getvalue()))
with zipfile.ZipFile("/out/out/stock.xlsx", "w", zipfile.ZIP_DEFLATED) as dst:
    for info in src.infolist():
        data = src.read(info.filename)
        if info.filename == "docProps/core.xml":
            data = re.sub(rb"(<dcterms:modified[^>]*>)[^<]*", rb"\g<1>2026-12-07T09:00:00Z", data)
        z = zipfile.ZipInfo(info.filename, date_time=STAMP.timetuple()[:6])
        z.compress_type = zipfile.ZIP_DEFLATED
        dst.writestr(z, data)

with open("/out/out/suppliers.csv", "w", newline="") as f:
    f.write("sku,supplier,lead_time_days,moq,case_pack,unit_cost,status\n")
    for row in SUPPLIERS:
        f.write(",".join(str(x) for x in row) + "\n")
