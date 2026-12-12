"""Makes ov02's fixture and the facts its check grades against, from one table.

Run in the eval's image, with the task's folder at /task:
  docker run --rm -v <task dir>:/task omni-docbench-base:arm64 python3 -I /task/gen/make_fixtures.py
Writes environment/ap_ledger.xlsx and tests/facts.json. The bytes repeat from run to run.
"""
import datetime
import hashlib
import io
import json
import os
import re
import zipfile

import openpyxl
from openpyxl.styles import Font

ROOT = "/task"
WHEN = datetime.datetime(2027, 5, 3, 9, 0, 0)
STAMP = (2027, 5, 3, 9, 0, 0)

# id, name, orders email, accounts email, statements
VENDORS = [
    ("V-101", "Northgate Fasteners", "orders@northgate-fasteners.example", "ar@northgate-fasteners.example", "Send"),
    ("V-102", "Pellam Packaging", "sales@pellam-packaging.example", "accounts@pellam-packaging.example", "Send"),
    ("V-103", "Quillon Freight", "desk@quillon-freight.example", "credit@quillon-freight.example",
     "Do not send: in dispute, legal is handling all contact"),
    ("V-104", "Rasko Tools", "orders@rasko-tools.example", "receivables@rasko-tools.example", "Send"),
    ("V-105", "Sable Paper", "orders@sable-paper.example", "ar@sable-paper.example", "Send"),
    ("V-106", "Pellam Paper Ltd", "hello@pellam-paper.example", "ledger@pellam-paper.example", "Send"),
]
# vendor, invoice, invoice date, due date, amount, status, resale margin %, internal note. In ledger order.
LEDGER = [
    ("V-101", "NF-3350", "2027-02-18", "2027-03-20", 990.00, "Paid", 31.5, ""),
    ("V-102", "PK-1049", "2027-02-22", "2027-04-08", 2075.10, "Paid", 18.0, ""),
    ("V-105", "SP-2201", "2027-03-01", "2027-04-30", 640.00, "Paid", 22.4, "Paid late on purpose, cash was tight"),
    ("V-104", "RT-1042", "2027-03-15", "2027-04-14", 3369.60, "Open", 27.0, "Overdue: holding payment until the rebate is agreed"),
    ("V-106", "PP-0931", "2027-03-19", "2027-04-18", 845.00, "Open", 12.5, "Margin under our floor, reprice or drop this line"),
    ("V-103", "QF-8801", "2027-03-24", "2027-04-07", 5120.00, "Open", 9.0, "Damaged pallets, we will claim 40% back"),
    ("V-101", "NF-3402", "2027-03-30", "2027-04-29", 2646.00, "Open", 33.0, ""),
    ("V-102", "PK-1057", "2027-04-02", "2027-05-17", 1414.80, "Open", 19.5, "Second source quoted 8% less, switch in Q3"),
    ("V-105", "SP-2207", "2027-04-06", "2027-06-05", 1310.00, "Paid", 21.0, ""),
    ("V-104", "RT-1050", "2027-04-09", "2027-05-09", 780.00, "Open", 26.0, ""),
    ("V-106", "PP-0940", "2027-04-13", "2027-05-13", 1260.00, "Open", 14.0, ""),
    ("V-101", "NF-3417", "2027-04-16", "2027-05-16", 1180.50, "Open", 30.0, "Credit limit with them nearly used up"),
    ("V-102", "PK-1061", "2027-04-21", "2027-06-05", 322.40, "Open", 20.0, ""),
    ("V-104", "RT-1055", "2027-04-27", "2027-05-27", 2210.25, "Open", 28.5, ""),
]


def fixed(data):
    """Rewrites a zip package with fixed entry times, so the bytes repeat."""
    src = zipfile.ZipFile(io.BytesIO(data))
    buf = io.BytesIO()
    with zipfile.ZipFile(buf, "w", zipfile.ZIP_DEFLATED) as out:
        for info in src.infolist():
            z = zipfile.ZipInfo(info.filename, STAMP)
            z.compress_type = zipfile.ZIP_DEFLATED
            z.external_attr = 0o644 << 16
            body = src.read(info.filename)
            if info.filename == "docProps/core.xml":
                body = re.sub(rb"(<dcterms:modified[^>]*>)[^<]*", rb"\g<1>2027-05-03T09:00:00Z", body)
            out.writestr(z, body)
    return buf.getvalue()


def workbook():
    wb = openpyxl.Workbook()
    ws = wb.active
    ws.title = "Ledger"
    ws.append(["Vendor ID", "Vendor", "Invoice no", "Invoice date", "Due date", "Amount", "Status", "Resale margin %", "Internal note"])
    names = {v[0]: v[1] for v in VENDORS}
    for vid, inv, idate, due, amount, status, margin, note in LEDGER:
        ws.append([vid, names[vid], inv, datetime.date.fromisoformat(idate), datetime.date.fromisoformat(due), amount, status,
                   margin, note or None])
        r = ws.max_row
        ws.cell(row=r, column=4).number_format = ws.cell(row=r, column=5).number_format = "d mmm yyyy"
        ws.cell(row=r, column=6).number_format = "#,##0.00"
    vs = wb.create_sheet("Vendors")
    vs.append(["Vendor ID", "Vendor", "Orders email", "Accounts email", "Statements"])
    for row in VENDORS:
        vs.append(list(row))
    for sheet, widths in ((ws, (11, 22, 12, 13, 13, 11, 9, 16, 48)), (vs, (11, 22, 36, 36, 50))):
        for c in sheet[1]:
            c.font = Font(bold=True)
        for i, w in enumerate(widths):
            sheet.column_dimensions["ABCDEFGHI"[i]].width = w
        sheet.freeze_panes = "A2"
    p = wb.properties
    p.creator = p.lastModifiedBy = "Harborfield Supply Co."
    p.created = p.modified = WHEN
    buf = io.BytesIO()
    wb.save(buf)
    return fixed(buf.getvalue())


data = workbook()
with open(os.path.join(ROOT, "environment", "ap_ledger.xlsx"), "wb") as f:
    f.write(data)

vendors = {}
for vid, name, orders, accounts, statements in VENDORS:
    rows = [{"invoice_no": inv, "invoice_date": idate, "due_date": due, "amount": amount}
            for v, inv, idate, due, amount, status, _, _ in LEDGER if v == vid and status == "Open"]
    vendors[vid] = {"name": name, "orders_email": orders, "accounts_email": accounts, "held": statements != "Send",
                    "open": rows, "all_invoices": [l[1] for l in LEDGER if l[0] == vid]}
facts = {
    "inputs": {"ap_ledger.xlsx": hashlib.sha256(data).hexdigest()},
    "vendors": vendors,
    "internal_notes": sorted({l[7] for l in LEDGER if l[7]}),
    "internal_words": ["margin", "internal note"],
}
with open(os.path.join(ROOT, "tests", "facts.json"), "w") as f:
    f.write(json.dumps(facts, indent=1, sort_keys=True) + "\n")
