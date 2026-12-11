"""Makes x07's pricing.xlsx, byte for byte the same on every run.

Run in the eval's image: docker run --rm -v <dir>:/out omni-docbench-base:arm64 python3 -I /out/gen.py
"""
import datetime as dt
import io
import re
import zipfile

import openpyxl
from openpyxl.comments import Comment
from openpyxl.styles import Font

D = dt.datetime
DAY, MINUTE = "yyyy\\-mm\\-dd", "yyyy\\-mm\\-dd\\ hh:mm"

wb = openpyxl.Workbook()
sales = wb.active
sales.title = "Sales"
sales.append(["Date", "Region", "Product", "Units", "Unit price", "Status"])
rows = [
    (D(2027, 3, 31), "North", "Lantern", 40, 35, "Booked"),
    (D(2027, 4, 1), "North", "Lantern", 55, 35, "Booked"),
    (D(2027, 4, 14), "South", "Kettle", 30, 48, "Booked"),
    (D(2027, 4, 15), "East", "Kettle", 20, 48, "Booked"),
    (D(2027, 4, 22), "South", "Blanket", 60, 29, "Booked"),
    (D(2027, 4, 30), "East", "Lantern", 25, 35, "Booked"),
    (D(2027, 5, 1), "North", "Lantern", 45, 36, "Booked"),
    (D(2027, 5, 9), "South", "Kettle", 28, 49, "Cancelled"),
    (D(2027, 5, 19), "North", "Kettle", -4, 48, "Booked"),
    (D(2027, 5, 25), "East", "Blanket", 50, 29, "Booked"),
    (D(2027, 6, 9), "South", "Kettle", 22, 49, "Booked"),
    (D(2027, 6, 10), "East", "Kettle", 31, 49, "Booked"),
    (D(2027, 6, 14), "North", "Blanket", -3, 29, "Booked"),
    (D(2027, 6, 21), "East", "Lantern", 38, 36, "Booked"),
    (D(2027, 6, 27), "South", "Blanket", 44, 29, "Cancelled"),
    (D(2027, 6, 30, 23, 30), "North", "Lantern", 33, 36, "Booked"),
    (D(2027, 7, 1), "South", "Kettle", 50, 49, "Booked"),
]
for r in rows:
    sales.append(list(r))
    sales.cell(sales.max_row, 1).number_format = MINUTE if r[0].hour or r[0].minute else DAY
sales["F1"].comment = Comment("Cancelled orders never shipped. Leave them out of every figure.", "Sales ops")

costs = wb.create_sheet("Costs")
costs.append(["Product", "Effective from", "Unit cost"])
for r in [
    ("Kettle", D(2027, 6, 10), 32.00),
    ("Lantern", D(2027, 1, 1), 21.50),
    ("Blanket", D(2027, 7, 1), 19.50),
    ("Kettle", D(2027, 1, 1), 31.00),
    ("Lantern", D(2027, 5, 1), 23.00),
    ("Blanket", D(2027, 1, 1), 17.00),
    ("Kettle", D(2027, 4, 15), 30.25),
]:
    costs.append(list(r))
    costs.cell(costs.max_row, 2).number_format = DAY

old = wb.create_sheet("Old costs")
old.append(["Product", "Unit cost"])
for r in [("Lantern", 19.00), ("Kettle", 27.50), ("Blanket", 15.00)]:
    old.append(list(r))
old.sheet_state = "hidden"

for ws in wb:
    for c in ws[1]:
        c.font = Font(bold=True)
sales.column_dimensions["A"].width = 17
costs.column_dimensions["B"].width = 14

wb.properties.creator = "Finance"
buf = io.BytesIO()
wb.save(buf)

# openpyxl stamps the save time into docProps/core.xml and every zip entry: pin both.
STAMP = "2027-07-02T09:00:00Z"
with zipfile.ZipFile(io.BytesIO(buf.getvalue())) as src, zipfile.ZipFile("/out/pricing.xlsx", "w", zipfile.ZIP_DEFLATED) as dst:
    for info in src.infolist():
        data = src.read(info.filename)
        if info.filename == "docProps/core.xml":
            data = re.sub(rb"(<dcterms:(created|modified)[^>]*>)[^<]*", lambda m: m.group(1) + STAMP.encode(), data)
        z = zipfile.ZipInfo(info.filename, date_time=(2027, 7, 2, 9, 0, 0))
        z.compress_type = zipfile.ZIP_DEFLATED
        z.external_attr = 0o644 << 16
        dst.writestr(z, data)
