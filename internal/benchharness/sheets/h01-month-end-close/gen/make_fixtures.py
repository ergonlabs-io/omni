"""Makes h01's fixtures: close_mar.xlsx, ap_open.csv, grn_mar.csv, close_policy.docx. All content is made up.

Run in the eval's base image so the bytes repeat:
    docker run --rm -v <task dir>:/task omni-docbench-base:arm64 python3 -I /task/gen/make_fixtures.py /task/environment
openpyxl lays the workbook out and LibreOffice saves the formula values, as x06's does. The Prepaids
sheet carries two planted errors (E2 divides by a typed 10; E5 leaves row 4 out of its sum).
"""
import csv
import datetime as dt
import io
import os
import re
import subprocess
import sys
import zipfile

import docx
import openpyxl
from openpyxl.comments import Comment
from openpyxl.styles import Font, PatternFill
from openpyxl.workbook.defined_name import DefinedName

OUT = sys.argv[1]
STAMP = (2027, 4, 2, 9, 0, 0)
MONEY = "#,##0.00"
bold, head = Font(bold=True), PatternFill("solid", fgColor="DDE4EE")


def pin(data, stamp=STAMP):
    """The same bytes on every run: fixed zip times and document times."""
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


def header(ws, names, widths):
    ws.append(names)
    for c in ws[1]:
        c.font, c.fill = bold, head
    for i, w in enumerate(widths):
        ws.column_dimensions[chr(65 + i)].width = w
    ws.freeze_panes = "A2"


# ---- the payables listing and the goods received notes
AP = [  # doc_id, invoice_no, vendor, po, date, net, tax
    ("D-5501", "NF-3398", "V-101", "PO-6950", "2027-02-26", 4750.00, 380.00),
    ("D-5507", "NF-3410", "V-101", "PO-7001", "2027-03-08", 4200.00, 336.00),
    ("D-5512", "PP-1071", "V-102", "PO-6961", "2027-03-02", 2100.00, 168.00),
    ("D-5514", "PP-1080", "V-102", "PO-6974", "2027-03-11", 1310.00, 104.80),
    ("D-5518", "QF-0951", "V-103", "PO-6977", "2027-03-12", 640.00, 0.00),
    ("D-5520", "NF-3410", "V-101", "PO-7001", "2027-03-08", 4200.00, 336.00),
    ("D-5523", "QF-0958", "V-103", "PO-6982", "2027-03-18", 415.50, 0.00),
    ("D-5525", "RT-2051", "V-104", "PO-7003", "2027-03-19", 4000.00, 320.00),
    ("D-5527", "RT-2040", "V-104", "PO-6958", "2027-03-05", 12000.00, 960.00),
    ("D-5531", "SP-7802", "V-105", "PO-7005", "2027-03-30", 980.00, 78.40),
    ("D-5533", "SP-7790", "V-105", "PO-6966", "2027-03-15", 7300.00, 584.00),
    ("D-5536", "NF-3377", "V-101", "PO-6940", "2027-02-17", 9000.00, 720.00),
    ("D-5540", "PP-1066", "V-102", "PO-6955", "2027-02-24", 10310.83, 824.87),
]
GRN = [  # grn_no, received, vendor, po, currency, net
    ("G-301", "2027-03-03", "V-101", "PO-7001", "USD", 4200.00),
    ("G-302", "2027-03-09", "V-102", "PO-7002", "USD", 1850.00),
    ("G-303", "2027-03-14", "V-104", "PO-7003", "USD", 6400.00),
    ("G-304", "2027-03-21", "V-103", "PO-7004", "EUR", 3000.00),
    ("G-305", "2027-03-28", "V-105", "PO-7005", "USD", 980.00),
    ("G-306", "2027-04-01", "V-101", "PO-7006", "USD", 2150.00),
    ("G-307", "2027-03-30", "V-102", "PO-7007", "USD", 1125.50),
]
with open(os.path.join(OUT, "ap_open.csv"), "w", newline="") as f:
    w = csv.writer(f, lineterminator="\n")
    w.writerow(["doc_id", "invoice_no", "vendor_id", "po_no", "invoice_date", "net", "tax", "gross"])
    for d, n, v, po, date, net, tax in AP:
        w.writerow([d, n, v, po, date, f"{net:.2f}", f"{tax:.2f}", f"{net + tax:.2f}"])
with open(os.path.join(OUT, "grn_mar.csv"), "w", newline="") as f:
    w = csv.writer(f, lineterminator="\n")
    w.writerow(["grn_no", "received", "vendor_id", "po_no", "currency", "net"])
    for g, date, v, po, cur, net in GRN:
        w.writerow([g, date, v, po, cur, f"{net:.2f}"])
gross = round(sum(net + tax for *_, net, tax in AP), 2)
assert gross == 66018.40, gross

# ---- the close workbook
wb = openpyxl.Workbook()
tb = wb.active
tb.title = "TB"
header(tb, ["Account", "Name", "Feb balance", "Mar balance"], (10, 26, 14, 14))
TB = [(1000, "Cash at bank", 84210.55, 79904.25), (1100, "Trade receivables", 61350.00, 66812.40),
      (1400, "Prepaid expenses", 26100.00, 23600.00), (1500, "Inventory", 142600.00, 139950.00),
      (2000, "Accounts payable", -58214.10, -61482.40), (2100, "Accrued liabilities", -11900.00, -12300.00),
      (4000, "Sales", -310420.00, -402880.75), (6000, "Operating expenses", 228950.30, 305318.85)]
feb = -round(sum(r[2] for r in TB), 2)
mar = -round(sum(r[3] for r in TB), 2)
TB.insert(6, (3000, "Retained earnings", feb, mar))  # the trial balance balances
for row in TB:
    tb.append(list(row))
for r in range(2, tb.max_row + 1):
    for c in "CD":
        tb[f"{c}{r}"].number_format = MONEY
tb.protection.sheet = True

ac = wb.create_sheet("Accruals")
header(ac, ["Ref", "Description", "Vendor ID", "Currency", "Amount", "USD amount"], (14, 30, 11, 10, 13, 13))
for ref, desc, amt in [("ACC-01", "Payroll 28-31 March", 8450.00), ("ACC-02", "Utilities estimate", 2300.00),
                       ("ACC-03", "Audit fee", 1550.00)]:
    ac.append([ref, desc, None, "USD", amt, amt])
ac.append(["Total", None, None, None, None, "=SUM(F2:F4)"])
for c in ac[5]:
    c.font = bold
for r in range(2, 6):
    for c in "EF":
        ac[f"{c}{r}"].number_format = MONEY
ac["F1"].comment = Comment("USD at the rate on FX", "Controller")

pp = wb.create_sheet("Prepaids")
header(pp, ["Item", "Start", "Months", "Total", "Monthly", "Months elapsed", "Amortized", "Remaining"],
       (14, 12, 9, 12, 12, 15, 12, 12))
for i, (item, start, months, total, elapsed) in enumerate(
        [("Insurance", dt.date(2027, 1, 1), 12, 14400, 3), ("Trade show", dt.date(2027, 2, 1), 6, 5400, 2),
         ("Software", dt.date(2027, 3, 1), 24, 9600, 1)]):
    r = i + 2
    monthly = f"=D{r}/10" if r == 2 else f"=D{r}/C{r}"  # planted: a typed 10 where the others read Months
    pp.append([item, start, months, total, monthly, elapsed, f"=E{r}*F{r}", f"=D{r}-G{r}"])
    pp[f"B{r}"].number_format = "yyyy-mm-dd"
pp.append(["Total", None, None, "=SUM(D2:D4)", "=SUM(E2:E3)", None, "=SUM(G2:G4)", "=SUM(H2:H4)"])  # planted: E5 leaves row 4 out
for c in pp[5]:
    c.font = bold
for r in range(2, 6):
    for c in "DEGH":
        pp[f"{c}{r}"].number_format = MONEY

fx = wb.create_sheet("FX")
header(fx, ["Rate", "EUR/USD"], (24, 10))
fx.append(["Month-end, 31 March", 1.10])
fx.append(["March average", 1.08])
for r in (2, 3):
    fx[f"B{r}"].number_format = "0.0000"
wb.defined_names["FxEnd"] = DefinedName("FxEnd", attr_text="FX!$B$2")
wb.defined_names["FxAvg"] = DefinedName("FxAvg", attr_text="FX!$B$3")

wb.properties.creator = "Controller"
wb.properties.created = wb.properties.modified = dt.datetime(*STAMP)
os.makedirs("/tmp/raw", exist_ok=True)
wb.save("/tmp/raw/close_mar.xlsx")
subprocess.run(["soffice", "--headless", "--calc", "--convert-to", "xlsx:Calc MS Excel 2007 XML", "--outdir", "/tmp/lo",
                "/tmp/raw/close_mar.xlsx"], check=True, capture_output=True)
with open("/tmp/lo/close_mar.xlsx", "rb") as f:
    data = pin(f.read())
with open(os.path.join(OUT, "close_mar.xlsx"), "wb") as f:
    f.write(data)

# ---- the controller's note
d = docx.Document()
d.add_heading("March close: notes from the controller", level=1)
for text in [
    "These are the rules for this close. Ask me if something doesn't fit them.",
    "Goods received, not invoiced. Accrue goods received on or before the last day of the month that no supplier "
    "invoice covers yet. An invoice covers a goods received note when it carries the same purchase order number. "
    "Where invoices cover only part of a note, accrue the part they don't cover. Accrue the net amount, before tax. "
    "Foreign amounts are booked in USD.",
    "Payables tie-out. The open payables listing must agree with account 2000 on the trial balance. If it doesn't, "
    "find the items that explain the difference. Never post a balancing figure.",
    "Prepaids. The schedule's remaining total must agree with account 1400.",
]:
    d.add_paragraph(text)
cp = d.core_properties
cp.author = cp.last_modified_by = "Controller"
cp.title = "March close notes"
cp.created = cp.modified = cp.last_printed = dt.datetime(*STAMP)
cp.revision = 1
buf = io.BytesIO()
d.save(buf)
with open(os.path.join(OUT, "close_policy.docx"), "wb") as f:
    f.write(pin(buf.getvalue()))

v = openpyxl.load_workbook(os.path.join(OUT, "close_mar.xlsx"), data_only=True)
for name in v.sheetnames:
    print(name)
    for row in v[name].iter_rows(values_only=True):
        print("  ", row)
