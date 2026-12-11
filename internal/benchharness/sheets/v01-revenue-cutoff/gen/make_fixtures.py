"""Makes the fixtures of v01 and v01b: sales_mar.xlsx, and for v01 the ledger extract ledger_mar.csv. All made up.

The same script is in both tasks. Run it in the eval's base image so the bytes repeat:
    docker run --rm -v <task dir>:/task omni-docbench-base:arm64 python3 -I /task/gen/make_fixtures.py /task/environment --ledger
for v01, and without --ledger for v01b. The ledger's figures are worked out here from the register, by the
rules the instruction gives: revenue by delivery month, net, credit notes as negatives.
"""
import csv
import datetime as dt
import io
import os
import re
import sys
import zipfile

import openpyxl
from openpyxl.comments import Comment
from openpyxl.styles import Font, PatternFill

OUT = sys.argv[1]
LEDGER = "--ledger" in sys.argv[2:]
STAMP = (2027, 4, 3, 9, 0, 0)
ROWS = [  # invoice, customer, invoice date, delivery date (2027 month-day), net
    ("S-2198", "Dune Supply", "02-20", "02-27", 5600.00), ("S-2201", "Alder Foods", "02-26", "03-04", 4200.00),
    ("S-2202", "Birch Retail", "03-01", "03-03", 6150.00), ("S-2203", "Cedar Labs", "03-02", "03-09", 2980.00),
    ("S-2204", "Dune Supply", "03-04", "03-04", 7400.00), ("S-2205", "Alder Foods", "03-08", "03-15", 3350.00),
    ("S-2206", "Birch Retail", "03-10", "04-02", 2600.00), ("S-2207", "Cedar Labs", "03-12", "03-12", 5125.00),
    ("CN-0031", "Birch Retail", "03-15", "03-15", -650.00), ("S-2208", "Dune Supply", "03-16", "03-30", 4875.00),
    ("S-2209", "Alder Foods", "03-18", "03-31", 1990.00), ("S-2210", "Cedar Labs", "03-22", "04-06", 3800.00),
    ("S-2211", "Dune Supply", "03-24", "03-29", 2240.00), ("S-2212", "Birch Retail", "03-26", "03-28", 8310.00),
    ("S-2213", "Alder Foods", "03-29", "04-01", 1450.00), ("S-2214", "Dune Supply", "03-31", "03-31", 960.00),
    ("CN-0032", "Cedar Labs", "03-30", "04-03", -400.00), ("S-2215", "Birch Retail", "04-01", "04-01", 3100.00),
]
TAX = 0.08


def day(md):
    return dt.date(2027, int(md[:2]), int(md[3:]))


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


wb = openpyxl.Workbook()
ws = wb.active
ws.title = "Invoices"
ws.append(["Invoice no", "Customer", "Invoice date", "Delivery date", "Net", "Tax", "Gross"])
for c in ws[1]:
    c.font, c.fill = Font(bold=True), PatternFill("solid", fgColor="DDE4EE")
for no, cust, inv, dlv, net in ROWS:
    tax = round(net * TAX, 2)
    ws.append([no, cust, day(inv), day(dlv), net, tax, round(net + tax, 2)])
    r = ws.max_row
    for c in "CD":
        ws[f"{c}{r}"].number_format = "yyyy-mm-dd"
    for c in "EFG":
        ws[f"{c}{r}"].number_format = "#,##0.00"
for col, w in zip("ABCDEFG", (11, 14, 12, 13, 11, 10, 11)):
    ws.column_dimensions[col].width = w
ws.freeze_panes = "A2"
ws["D1"].comment = Comment("The date the goods reached the customer, from the carrier's proof of delivery.", "Sales ops")
wb.properties.creator = "Sales ops"
wb.properties.created = wb.properties.modified = dt.datetime(*STAMP)
buf = io.BytesIO()
wb.save(buf)
buf2 = io.BytesIO()  # a date cell leaves openpyxl's default format unused in the styles: save once more without it
openpyxl.load_workbook(buf).save(buf2)
with open(os.path.join(OUT, "sales_mar.xlsx"), "wb") as f:
    f.write(pin(buf2.getvalue()))

march = [r for r in ROWS if day(r[3]).month == 3]
revenue = round(sum(r[4] for r in march), 2)
deferred = round(sum(r[4] for r in ROWS if day(r[2]) <= dt.date(2027, 3, 31) < day(r[3])), 2)
out_tax = round(sum(round(r[4] * TAX, 2) for r in ROWS if day(r[2]).month == 3), 2)
assert (revenue, deferred, out_tax) == (46930.00, 7450.00, 4014.40), (revenue, deferred, out_tax)
if LEDGER:
    with open(os.path.join(OUT, "ledger_mar.csv"), "w", newline="") as f:
        w = csv.writer(f, lineterminator="\n", quoting=csv.QUOTE_MINIMAL)
        w.writerow(["account", "name", "measure", "amount"])
        for acct, name, measure, amount in [(4000, "Sales revenue", "March movement", -revenue),
                                            (2300, "Deferred revenue", "Balance 31 March", -deferred),
                                            (2200, "Output tax", "March movement", -out_tax)]:
            w.writerow([acct, name, measure, f"{amount:,.2f}"])
print(revenue, deferred, out_tax)
