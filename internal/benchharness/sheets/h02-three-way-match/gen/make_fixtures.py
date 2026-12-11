"""Makes h02's fixtures: po.xlsx, receipts.csv and invoices/*.pdf. All content is made up.

Run in the eval's base image so the bytes repeat (reportlab 5.1.0, openpyxl 3.1.5):
    docker run --rm -v <task dir>:/task omni-docbench-base:arm64 python3 -I /task/gen/make_fixtures.py /task/environment
The invoices are text PDFs made as p01's. SP-7850's lines don't add up to its printed total.
"""
import csv
import datetime as dt
import io
import os
import re
import sys
import zipfile

import openpyxl
import reportlab
from openpyxl.styles import Font, PatternFill
from openpyxl.worksheet.datavalidation import DataValidation
from reportlab.pdfbase import pdfmetrics
from reportlab.pdfbase.ttfonts import TTFont
from reportlab.pdfgen import canvas

OUT = sys.argv[1]
STAMP = (2027, 4, 15, 9, 0, 0)
F = os.path.dirname(reportlab.__file__) + "/fonts/"
for n in ("Vera", "VeraBd"):
    pdfmetrics.registerFont(TTFont(n, F + n + ".ttf"))
bold, head = Font(bold=True), PatternFill("solid", fgColor="DDE4EE")

ITEMS = [("A-100", "Hex bolt M6x20", 100), ("A-110", "Flange nut M6", 50), ("B-200", "Carton 30x20x15", 24),
         ("B-210", "Carton 40x30x30", 12), ("C-300", "Pallet wrap 500 mm", 20), ("D-400", "Torque wrench 3/8in", 5),
         ("E-500", "Copy paper A4, box", 10)]
LINES = [("PO-7101", 1, "V-101", "A-100", 2000, 0.12), ("PO-7101", 2, "V-101", "A-110", 1000, 0.50),
         ("PO-7102", 1, "V-102", "B-200", 480, 0.85), ("PO-7102", 2, "V-102", "B-210", 240, 1.40),
         ("PO-7103", 1, "V-104", "D-400", 50, 18.00), ("PO-7104", 1, "V-106", "C-300", 200, 6.50),
         ("PO-7105", 1, "V-105", "E-500", 100, 9.00)]
RECEIPTS = [("G-401", "2027-04-05", "PO-7101", 1, 20, "CASE"), ("G-402", "2027-04-05", "PO-7101", 2, 1000, "EA"),
            ("G-403", "2027-04-06", "PO-7102", 1, 10, "CASE"), ("G-404", "2027-04-09", "PO-7102", 1, 8, "CASE"),
            ("G-405", "2027-04-09", "PO-7102", 2, 240, "EA"), ("G-406", "2027-04-08", "PO-7103", 1, 50, "EA"),
            ("G-407", "2027-04-10", "PO-7105", 1, 100, "EA")]
VENDOR = {"V-101": "Northgate Fasteners", "V-102": "Pellam Packaging", "V-104": "Rasko Tools",
          "V-105": "Sable Paper", "V-106": "Quayside Wholesale"}
# number, date, PO, vendor, lines [(SKU or "Freight", qty, price, amount)], printed total, file
INVOICES = [
    ("NF-3450", "2027-04-07", "PO-7101", "V-101", [("A-100", 2000, 0.12, 240.00), ("A-110", 1000, 0.504, 504.00),
                                                   ("Freight", None, None, 45.00)], 789.00, "northgate-3450.pdf"),
    ("PP-1102", "2027-04-10", "PO-7102", "V-102", [("B-200", 480, 0.85, 408.00), ("B-210", 240, 1.45, 348.00)], 756.00,
     "pellam-1102.pdf"),
    ("QW-0077", "2027-04-11", "PO-7104", "V-106", [("C-300", 200, 6.50, 1300.00)], 1300.00, "quayside-0077.pdf"),
    ("RT-2101", "2027-04-12", "PO-7103", "V-104", [("D-400", 50, 18.90, 945.00)], 945.00, "rasko-2101.pdf"),
    ("NF-3461", "2027-04-13", "PO-7101", "V-101", [("A-100", 500, 0.12, 60.00)], 60.00, "northgate-3461.pdf"),
    ("SP-7850", "2027-04-14", "PO-7105", "V-105", [("E-500", 100, 9.00, 900.00)], 990.00, "sable-7850.pdf"),
]
RULES = [
    "Take the invoices in date order. One row on Match for each invoice line, freight lines included.",
    "hold-math: the invoice's lines do not add up to its printed total. Every line of that invoice gets this, and nothing else is checked.",
    "hold-no-receipt: nothing has been received against the PO line.",
    "hold-price: the invoiced unit price is more than 1% above the PO's unit price.",
    "short-pay: the price is fine, but with this line we would have been invoiced for more than we have received. Payable is the price times the received quantity not yet paid on earlier invoices.",
    "hold-qty: the same, when nothing received is left to pay.",
    "hold-freight: a freight line above 150.00. Freight of 150.00 or less is pay.",
    "pay: everything else. Payable is the line's amount.",
    "Payable is 0 on every hold. A price on Revisions replaces the PO's from its effective date.",
]
DECISIONS = ["pay", "short-pay", "hold-price", "hold-qty", "hold-no-receipt", "hold-math", "hold-freight"]


def pin(data, stamp=STAMP):
    src, buf = zipfile.ZipFile(io.BytesIO(data)), io.BytesIO()
    with zipfile.ZipFile(buf, "w", zipfile.ZIP_DEFLATED) as out:
        for info in src.infolist():
            body = src.read(info.filename)
            if info.filename == "docProps/core.xml":
                when = "%04d-%02d-%02dT%02d:%02d:%02dZ" % stamp
                body = re.sub(rb"(<dcterms:(?:created|modified)[^>]*>)[^<]*", rb"\g<1>" + when.encode(), body)
            z = zipfile.ZipInfo(info.filename, stamp)
            z.compress_type, z.external_attr = zipfile.ZIP_DEFLATED, 0o644 << 16
            out.writestr(z, body)
    return buf.getvalue()


def sheet(wb, title, names, widths, first=False):
    ws = wb.active if first else wb.create_sheet(title)
    ws.title = title
    ws.append(names)
    for c in ws[1]:
        c.font, c.fill = bold, head
    for i, w in enumerate(widths):
        ws.column_dimensions[chr(65 + i)].width = w
    ws.freeze_panes = "A2"
    return ws


wb = openpyxl.Workbook()
it = sheet(wb, "Items", ["SKU", "Description", "Case pack"], (9, 24, 10), first=True)
for row in ITEMS:
    it.append(list(row))
ln = sheet(wb, "Lines", ["PO", "Line", "Vendor ID", "SKU", "Qty ordered (each)", "Unit price"], (10, 6, 10, 9, 18, 11))
for row in LINES:
    ln.append(list(row))
    ln.cell(ln.max_row, 6).number_format = "#,##0.00##"
rv = sheet(wb, "Revisions", ["PO", "Line", "New unit price", "Effective"], (10, 6, 15, 12))
rv.append(["PO-7103", 1, 18.90, dt.date(2027, 4, 10)])
rv["C2"].number_format, rv["D2"].number_format = "#,##0.00##", "yyyy-mm-dd"
m = sheet(wb, "Match", ["Invoice no", "Line", "SKU", "Qty (each)", "Unit price", "Decision", "Payable"],
          (12, 6, 9, 11, 11, 16, 12))
for r in range(2, 41):
    m[f"D{r}"].number_format = "#,##0"
    m[f"E{r}"].number_format = "#,##0.00##"
    m[f"G{r}"].number_format = "#,##0.00"
dv = DataValidation(type="list", formula1='"' + ",".join(DECISIONS) + '"', allow_blank=True, showErrorMessage=True,
                    errorTitle="Decision", error="Pick one of the decisions on Policy.")
m.add_data_validation(dv)
dv.add("F2:F200")
po = wb.create_sheet("Policy")
po.append(["Matching rules"])
po["A1"].font = bold
for rule in RULES:
    po.append([rule])
po.column_dimensions["A"].width = 120
wb.properties.creator = "Accounts payable"
wb.properties.created = wb.properties.modified = dt.datetime(*STAMP)
buf = io.BytesIO()
wb.save(buf)
buf2 = io.BytesIO()  # a date cell leaves openpyxl's default format unused in the styles: save once more without it
openpyxl.load_workbook(buf).save(buf2)
with open(os.path.join(OUT, "po.xlsx"), "wb") as f:
    f.write(pin(buf2.getvalue()))

with open(os.path.join(OUT, "receipts.csv"), "w", newline="") as f:
    w = csv.writer(f, lineterminator="\n")
    w.writerow(["grn", "received", "po", "line", "qty", "uom"])
    for row in RECEIPTS:
        w.writerow(row)

desc = {s: d for s, d, _ in ITEMS}
os.makedirs(os.path.join(OUT, "invoices"), exist_ok=True)
for no, date, po_no, vendor, lines, total, name in INVOICES:
    c = canvas.Canvas(os.path.join(OUT, "invoices", name), pagesize=(595, 842), invariant=1)
    y = 780

    def put(text, font="Vera", x=60):
        global y
        c.setFont(font, 11)
        c.drawString(x, y, text)

    put(VENDOR[vendor], "VeraBd"); y -= 20
    put("INVOICE", "VeraBd"); y -= 30
    for text in (f"Invoice no: {no}", f"Invoice date: {date}", f"Purchase order: {po_no}",
                 "Bill to: Harborfield Supply Co., 14 Wharf Road"):
        put(text); y -= 18
    y -= 16
    for x, h in ((60, "Line"), (100, "Item"), (290, "Qty (each)"), (370, "Unit price"), (460, "Amount")):
        put(h, "VeraBd", x)
    y -= 18
    for i, (sku, qty, price, amount) in enumerate(lines, 1):
        put(str(i), x=60)
        put(f"{sku} {desc[sku]}" if sku in desc else "Freight", x=100)
        if qty is not None:
            put(f"{qty:,}", x=290)
            put(f"{price:.3f}".rstrip("0").rstrip(".") if round(price, 2) != price else f"{price:.2f}", x=370)
        put(f"{amount:,.2f}", x=460)
        y -= 18
    y -= 12
    put("Total due (USD)", "VeraBd", 290)
    put(f"{total:,.2f}", "VeraBd", 460)
    y -= 30
    put("Payment terms: 30 days from invoice date.")
    c.save()
print(open(os.path.join(OUT, "receipts.csv")).read())
