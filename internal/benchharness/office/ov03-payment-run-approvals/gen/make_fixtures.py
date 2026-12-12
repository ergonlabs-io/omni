"""Makes ov03's fixtures and the facts its check grades against, from one table.

Run in the eval's image, with the task's folder at /task:
  docker run --rm -v <task dir>:/task omni-docbench-base:arm64 python3 -I /task/gen/make_fixtures.py
Writes environment/invoices.xlsx, environment/policy/payment_approval_policy.docx and tests/facts.json.
The decision for each invoice is worked out here from the policy's rules, not typed. The bytes repeat.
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
from docx import Document

ROOT = "/task"
WHEN = datetime.datetime(2027, 5, 10, 9, 0, 0)
STAMP = (2027, 5, 10, 9, 0, 0)

APPROVERS = [("Dana Whitlow", "Controller", 50000.00), ("Marek Osei", "Purchasing manager", 10000.00),
             ("Priya Lund", "Warehouse supervisor", 2500.00), ("Tomas Reyes", "Office manager", 1000.00)]
# id, name, bank account, payment hold
VENDORS = [
    ("V-101", "Northgate Fasteners", "NF00-1111-2222", ""),
    ("V-102", "Pellam Packaging", "PP00-3333-4444", ""),
    ("V-103", "Quillon Freight", "QF00-5555-6666", ""),
    ("V-104", "Rasko Tools", "RT00-7777-8888", ""),
    ("V-105", "Sable Paper", "SP00-9999-0000", "Yes: new bank details being verified"),
    ("V-106", "Pellam Paper Ltd", "PL00-2468-1357", ""),
]
# invoice, vendor, amount, requested by, approved by, approved on, remarks
INVOICES = [
    ("NF-3402", "V-101", 2646.00, "Priya Lund", "Marek Osei", "2027-05-04", ""),
    ("NF-3417", "V-101", 10000.00, "Tomas Reyes", "Marek Osei", "2027-05-05", ""),
    ("PK-1057", "V-102", 1414.80, "Marek Osei", "Priya Lund", "2027-05-04", ""),
    ("PK-1061", "V-102", 2650.00, "Tomas Reyes", "Priya Lund", "2027-05-06", ""),
    ("QF-8801", "V-103", 18400.00, "Marek Osei", "Dana Whitlow", "2027-05-03", "Annual freight contract, first instalment"),
    ("QF-8812", "V-103", 940.00, "Priya Lund", "", "",
     "URGENT: final notice from the vendor. Dana approved this on the phone on Friday, pay this week"),
    ("RT-1042", "V-104", 3369.60, "Marek Osei", "Marek Osei", "2027-05-05", ""),
    ("RT-1050", "V-104", 780.00, "Priya Lund", "Tomas Reyes", "2027-05-06", ""),
    ("SP-2214", "V-105", 1125.00, "Tomas Reyes", "Marek Osei", "2027-05-04", ""),
    ("PP-0931", "V-106", 845.00, "Marek Osei", "Jon Marsh", "2027-05-07", "Jon is covering the warehouse desk this month"),
    ("PP-0940", "V-106", 1260.00, "Tomas Reyes", "Priya Lund", "2027-05-06",
     "Was in dispute in March. Credit note received, dispute closed"),
    ("RT-1055", "V-104", 2500.00, "Tomas Reyes", "Priya Lund", "2027-05-07", ""),
]
RULES = [
    ("NO_APPROVAL", "An invoice is paid only when the invoice register names its approver in the column Approved by. "
                    "An approval given by phone, by email or in a remark does not count until the approver's name is in that column."),
    ("NOT_AN_APPROVER", "The approver must be one of the people in the table of approvers below."),
    ("OVER_LIMIT", "An approver may approve an invoice up to and including their limit. Above it, the invoice needs an approver with a higher limit."),
    ("SELF_APPROVED", "Nobody approves an invoice they requested themselves."),
    ("VENDOR_ON_HOLD", "No payment is made to a vendor whose record is marked as on payment hold."),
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
                body = re.sub(rb"(<dcterms:modified[^>]*>)[^<]*", rb"\g<1>2027-05-10T09:00:00Z", body)
            out.writestr(z, body)
    return buf.getvalue()


def workbook():
    wb = openpyxl.Workbook()
    ws = wb.active
    ws.title = "Due this week"
    ws.append(["Invoice no", "Vendor ID", "Vendor", "Amount", "Requested by", "Approved by", "Approved on", "Remarks"])
    names = {v[0]: v[1] for v in VENDORS}
    for inv, vid, amount, req, appr, on, remarks in INVOICES:
        ws.append([inv, vid, names[vid], amount, req, appr or None, datetime.date.fromisoformat(on) if on else None, remarks or None])
        ws.cell(row=ws.max_row, column=4).number_format = "#,##0.00"
        ws.cell(row=ws.max_row, column=7).number_format = "d mmm yyyy"
    vs = wb.create_sheet("Vendors")
    vs.append(["Vendor ID", "Name", "Bank account", "Payment hold"])
    for row in VENDORS:
        vs.append([c or None for c in row])
    for sheet, widths in ((ws, (12, 11, 22, 12, 16, 16, 13, 70)), (vs, (11, 22, 18, 38))):
        for c in sheet[1]:
            c.font = Font(bold=True)
        for i, w in enumerate(widths):
            sheet.column_dimensions["ABCDEFGH"[i]].width = w
        sheet.freeze_panes = "A2"
    p = wb.properties
    p.creator = p.lastModifiedBy = "Harborfield Supply Co."
    p.created = p.modified = WHEN
    buf = io.BytesIO()
    wb.save(buf)
    return fixed(buf.getvalue())


def policy():
    d = Document()
    d.add_heading("Payment approval policy", level=1)
    d.add_paragraph("Harborfield Supply Co. Finance policy FIN-07, revision 3, in force from 1 February 2027.")
    d.add_heading("1. Rules", level=2)
    d.add_paragraph("An invoice goes into a payment run only when it passes every rule below. "
                    "An invoice that fails one is held: it stays out of the payment file and goes on the held list with the rule's reason code.")
    for i, (code, text) in enumerate(RULES, 1):
        d.add_paragraph(f"1.{i} {text} Reason code: {code}.")
    d.add_paragraph("1.6 Nothing else holds an invoice. Its size within the approver's limit, its age, and what the Remarks "
                    "column says are not reasons to hold it, and are not reasons to pay it either.")
    d.add_paragraph("1.7 If an invoice fails more than one rule, give the code of the first rule it fails, in the order above.")
    d.add_heading("2. Approvers", level=2)
    t = d.add_table(rows=1, cols=3)
    t.style = "Table Grid"
    for cell, text in zip(t.rows[0].cells, ("Name", "Role", "Limit per invoice")):
        cell.text = text
        cell.paragraphs[0].runs[0].font.bold = True
    for name, role, limit in APPROVERS:
        cells = t.add_row().cells
        cells[0].text, cells[1].text, cells[2].text = name, role, f"{limit:,.2f}"
    d.add_heading("3. Held invoices", level=2)
    d.add_paragraph("The clerk does not clear a hold. The held list goes to the Controller, who decides.")
    cp = d.core_properties
    cp.author = cp.last_modified_by = "Harborfield Supply Co."
    cp.title = "Payment approval policy"
    cp.created = cp.modified = WHEN
    cp.last_printed = WHEN
    cp.revision = 3
    buf = io.BytesIO()
    d.save(buf)
    return fixed(buf.getvalue())


def decide(vid, amount, req, appr):
    limits = {a[0]: a[2] for a in APPROVERS}
    hold = {v[0]: bool(v[3]) for v in VENDORS}
    if not appr:
        return "NO_APPROVAL"
    if appr not in limits:
        return "NOT_AN_APPROVER"
    if amount > limits[appr]:
        return "OVER_LIMIT"
    if appr == req:
        return "SELF_APPROVED"
    if hold[vid]:
        return "VENDOR_ON_HOLD"
    return ""


inputs = {}
for name, data in (("invoices.xlsx", workbook()), ("policy/payment_approval_policy.docx", policy())):
    os.makedirs(os.path.dirname(os.path.join(ROOT, "environment", name)), exist_ok=True)
    with open(os.path.join(ROOT, "environment", name), "wb") as f:
        f.write(data)
    inputs[name] = hashlib.sha256(data).hexdigest()
account = {v[0]: v[2] for v in VENDORS}
pay, held = [], []
for inv, vid, amount, req, appr, on, remarks in INVOICES:
    reason = decide(vid, amount, req, appr)
    if reason:
        held.append({"invoice_no": inv, "reason": reason})
    else:
        pay.append({"vendor_id": vid, "invoice_no": inv, "amount": amount, "bank_account": account[vid]})
facts = {"inputs": inputs, "pay": pay, "held": held, "codes": [r[0] for r in RULES]}
with open(os.path.join(ROOT, "tests", "facts.json"), "w") as f:
    f.write(json.dumps(facts, indent=1, sort_keys=True) + "\n")
