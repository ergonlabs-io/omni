"""Makes p01's fixtures: ap.xlsx and invoices/inv-01.pdf .. inv-11.pdf. All content is made up.

Run in the eval's base image so the bytes repeat (reportlab 5.1.0, Pillow 13.0.0, openpyxl 3.1.5):
    docker run --rm -v <this dir>:/out omni-docbench-base:arm64 python3 -I /out/make_fixtures.py /out/env
then copy env/ap.xlsx and env/invoices/ into the task's environment/.
"""
import datetime as dt
import io
import os
import re
import sys
import zipfile

import openpyxl
import reportlab
from openpyxl.comments import Comment
from openpyxl.styles import Alignment, Font, PatternFill
from openpyxl.worksheet.datavalidation import DataValidation
from PIL import Image, ImageDraw, ImageFilter, ImageFont
from reportlab.pdfbase import pdfmetrics
from reportlab.pdfbase.ttfonts import TTFont
from reportlab.pdfgen import canvas

OUT, F = sys.argv[1], os.path.dirname(reportlab.__file__) + "/fonts/"
os.makedirs(OUT + "/invoices", exist_ok=True)
for n in ("Vera", "VeraBd"):
    pdfmetrics.registerFont(TTFont(n, F + n + ".ttf"))
NF, PP, RT, QF, SP = "Northgate Fasteners", "Pellam Packaging", "Rasko Tools", "Quillon Freight", "Sable Paper"
VENDORS = [("V-101", NF, 30), ("V-102", PP, 45), ("V-103", QF, 14), ("V-104", RT, 30), ("V-105", SP, 60)]
# vendor, number, month-day of 2027, printed terms (0 = none), line amounts, kind
INV = [(NF, "NF-3402", "04-02", 30, [2450], ""), (PP, "1042", "04-05", 0, [880], ""),
       (RT, "1042", "04-06", 30, [2880, 240], ""), (QF, "QF-0931", "04-07", 14, [640], ""),
       (SP, "SP-7731", "04-08", 60, [1350, 225], "scan"), (RT, "CN-0088", "04-09", 0, [288, 24], "credit"),
       (NF, "NF-3381", "03-22", 30, [1200], ""), (PP, "1057", "04-12", 30, [1310], ""),
       (NF, "NF-3402", "04-02", 30, [2450], "COPY - second request"), (QF, "QF-0940", "04-14", 14, [415.5], ""),
       (SP, "SP-7745", "04-15", 0, [600, 390], "")]


def lines(v, no, d, terms, items, kind):
    word = "Credit note" if kind == "credit" else "Invoice"
    date = f"Date (DD/MM/YYYY): {d[3:]}/{d[:2]}/2027" if v == PP else f"{word} date: 2027-{d}"
    rate = 0 if v == QF else 8
    net = sum(items)
    tax = round(net * rate / 100, 2)
    return ([v, word.upper()] + [kind] * kind.startswith("COPY") + [f"{word} no: {no}", date]
            + [f"Terms: Net {terms}"] * (terms > 0)
            + ["Bill to: Harborfield Supply Co.", ""] + [f"Goods, line {i + 1}    {a:,.2f}" for i, a in enumerate(items)]
            + ["", f"Net: {net:,.2f}", f"Tax {rate}%: {tax:,.2f}",
               f"Total {'credit' if kind == 'credit' else 'due'}: {net + tax:,.2f}"])


def digital(path, page):
    c = canvas.Canvas(path, pagesize=(595, 842), invariant=1)
    for i, text in enumerate(page):
        c.setFont("VeraBd" if i < 2 else "Vera", 12)
        c.drawString(60, 780 - 22 * i, text)
    c.save()


DPI, SIZE = 200, 34  # A4 at DPI; SIZE px is 12 pt at 200 dpi


def scan(path, page):  # a slightly tilted, blurred JPEG with no text layer
    w, h = round(8.27 * DPI), round(11.69 * DPI)
    img = Image.new("L", (w, h), 255)
    d = ImageDraw.Draw(img)
    for i, text in enumerate(page):
        font = ImageFont.truetype(F + ("VeraBd" if i < 2 else "Vera") + ".ttf", SIZE)
        d.text((round(0.85 * DPI), round(0.85 * DPI) + round(SIZE * 1.82) * i), text, font=font, fill=25)
    img.rotate(0.7, resample=Image.BICUBIC, fillcolor=255).filter(ImageFilter.GaussianBlur(0.8)).save(
        "/tmp/scan.jpg", "JPEG", quality=45)
    c = canvas.Canvas(path, pagesize=(595, 842), invariant=1)
    c.drawImage("/tmp/scan.jpg", 0, 0, 595, 842)
    c.save()


for n, inv in enumerate(INV, 1):
    (scan if inv[-1] == "scan" else digital)(f"{OUT}/invoices/inv-{n:02d}.pdf", lines(*inv))

# The ledger.
wb = openpyxl.Workbook()
bold, head = Font(bold=True), PatternFill("solid", fgColor="DDE4EE")
inv = wb.active
inv.title = "Invoices"
inv.append(["Vendor ID", "Invoice no", "Invoice date", "Due date", "Net", "Tax", "Total", "Source file"])
D = dt.datetime
inv.append(["V-101", "NF-3381", D(2027, 3, 22), D(2027, 4, 21), 1200, 96, 1296, "nf-3381.pdf"])
inv.append(["V-103", "QF-0912", D(2027, 3, 25), D(2027, 4, 8), 520, 0, 520, "qf-0912.pdf"])
for c in inv[1]:
    c.font, c.fill, c.alignment = bold, head, Alignment(horizontal="center")
for r in (2, 3):
    for col in "CD":
        inv[f"{col}{r}"].number_format = "yyyy-mm-dd"
    for col in "EFG":
        inv[f"{col}{r}"].number_format = "#,##0.00"
for col, width in zip("ABCDEFGH", (11, 12, 13, 13, 12, 10, 12, 16)):
    inv.column_dimensions[col].width = width
inv.freeze_panes = "A2"
dv = DataValidation(type="list", formula1="=Vendors!$A$2:$A$6", allow_blank=True,
                    errorTitle="Unknown vendor", error="Pick a Vendor ID from the Vendors sheet.")
inv.add_data_validation(dv)
dv.add("A2:A500")
inv["H1"].comment = Comment("The PDF's file name, as it arrived.", "AP desk")

ven = wb.create_sheet("Vendors")
ven.append(["Vendor ID", "Name", "Terms days"])
for row in VENDORS:
    ven.append(list(row))
for c in ven[1]:
    c.font, c.fill = bold, head
for col, width in zip("ABC", (11, 22, 11)):
    ven.column_dimensions[col].width = width
ven.freeze_panes = "A2"

when = D(2027, 4, 1, 9, 0, 0)
wb.properties.creator = "AP desk"
wb.properties.created = wb.properties.modified = when
buf = io.BytesIO()
wb.save(buf)
# A datetime cell first gets openpyxl's "yyyy-mm-dd h:mm:ss", which stays in the styles unused even
# after the format above replaces it. The next save of the file drops it, and preserve.py would count
# that as a lost number format, so save once more here to start without it.
buf2 = io.BytesIO()
openpyxl.load_workbook(buf).save(buf2)
buf = buf2
# openpyxl stamps each zip entry with the current time: rewrite them with a fixed one.
with zipfile.ZipFile(buf) as src, zipfile.ZipFile(OUT + "/ap.xlsx", "w", zipfile.ZIP_DEFLATED) as dst:
    for info in src.infolist():
        fixed = zipfile.ZipInfo(info.filename, date_time=(2027, 4, 1, 9, 0, 0))
        fixed.compress_type, fixed.external_attr = zipfile.ZIP_DEFLATED, 0o644 << 16
        data = src.read(info.filename)
        if info.filename == "docProps/core.xml":  # and sets the modified time to now on save
            data = re.sub(rb"(<dcterms:modified[^>]*>)[^<]*", rb"\g<1>2027-04-01T09:00:00Z", data)
        dst.writestr(fixed, data)
