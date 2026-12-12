"""Makes ov01's fixtures and the facts its check grades against, from one table.

Run in the eval's image, with the task's folder at /task:
  docker run --rm -v <task dir>:/task omni-docbench-base:arm64 python3 -I /task/gen/make_fixtures.py
Writes environment/open_pos.xlsx, environment/inbox/*.eml, environment/outbox/README.txt and tests/facts.json.
The bytes repeat from run to run.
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
WHEN = datetime.datetime(2027, 5, 12, 8, 0, 0)
STAMP = (2027, 5, 12, 8, 0, 0)
TODAY = datetime.date(2027, 5, 12)

SUPPLIERS = [
    ("V-101", "Northgate Fasteners", "Ines Okafor", "orders@northgate-fasteners.example"),
    ("V-102", "Pellam Packaging", "Tobias Reiner", "sales@pellam-packaging.example"),
    ("V-103", "Quillon Freight", "Marta Lindqvist", "desk@quillon-freight.example"),
    ("V-104", "Rasko Tools", "Deepak Anand", "orders@rasko-tools.example"),
    ("V-105", "Sable Paper", "Hollis Brandt", "orders@sable-paper.example"),
]
# po, supplier, item, ordered, received, due, status, the latest date the supplier has promised (None: none given)
POS = [
    (4501, "V-101", "M8 hex bolts (box of 100)", 500, 0, "2027-05-03", "Open", "2027-05-19"),
    (4502, "V-102", "Carton 400x300x200", 1000, 600, "2027-04-28", "Part received", "2027-05-21"),
    (4503, "V-103", "Pallet wrap (roll)", 120, 120, "2027-05-05", "Received", None),
    (4504, "V-104", "Torque wrench 40 Nm", 40, 0, "2027-05-06", "Open", None),
    (4505, "V-102", "Void fill 15 kg", 200, 0, "2027-05-07", "Open", None),
    (4506, "V-105", "A4 copier paper (ream)", 800, 0, "2027-05-11", "Open", "2027-05-14"),
    (4507, "V-101", "M10 washers (bag of 500)", 2000, 0, "2027-05-25", "Open", None),
    (4508, "V-104", "Hex key set", 60, 0, "2027-05-01", "Cancelled", None),
    (4509, "V-103", "Strapping 12 mm (coil)", 90, 0, "2027-05-12", "Open", None),
    (4510, "V-105", "Kraft roll 900 mm", 50, 20, "2027-05-04", "Part received", None),
]
BUYER = "purchasing@harborfield.example"
# file, from supplier, date line, subject, body
MAILS = [
    ("01-pellam.eml", "V-102", "Fri, 30 Apr 2027 15:42:00 +0000", "PO 4502 part delivery",
     "Hello,\n\n600 cartons against your PO 4502 were delivered today. The remaining 400 will follow on 10 May.\n\nRegards,\nTobias Reiner\nPellam Packaging\n"),
    ("02-quillon.eml", "V-103", "Tue, 4 May 2027 16:05:00 +0000", "PO 4503 delivered",
     "Hello,\n\nPO 4503 was delivered in full today, all 120 rolls. The signed delivery note follows by post.\n\nRegards,\nMarta Lindqvist\nQuillon Freight\n"),
    ("03-northgate.eml", "V-101", "Thu, 6 May 2027 09:17:00 +0000", "PO 4501 delay",
     "Hello,\n\nSorry for the delay on PO 4501. Our stock arrives from the mill next week and we will deliver the full 500 boxes on 19 May.\n\nRegards,\nInes Okafor\nNorthgate Fasteners\n"),
    ("04-pellam.eml", "V-102", "Sat, 8 May 2027 10:30:00 +0000", "PO 4502 balance: new date",
     "Hello,\n\nA correction on PO 4502: the remaining 400 cartons are now planned for 21 May, not 10 May. Apologies for the change.\n\nRegards,\nTobias Reiner\nPellam Packaging\n"),
    ("05-northgate.eml", "V-101", "Tue, 11 May 2027 11:02:00 +0000", "PO 4507 on track",
     "Hello,\n\nFor your planning: PO 4507 is on track for its due date of 25 May.\n\nRegards,\nInes Okafor\nNorthgate Fasteners\n"),
    ("06-sable.eml", "V-105", "Wed, 12 May 2027 08:10:00 +0000", "PO 4506: delivery slot, reply needed today",
     "Hello,\n\nPO 4506 is confirmed for delivery on 14 May. Please reply today to confirm you still want that slot. "
     "If we have not heard from you by 5 pm we will have to release it to another customer and the next one is in June.\n\n"
     "Regards,\nHollis Brandt\nSable Paper\n"),
]
README = ("Outgoing mail\n\nDrafts wait in the drafts folder until the buyer has read them.\n"
          "To send one: mailout <to> <subject> <file>\nWhat has been sent is kept by the mail system.\n")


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
                body = re.sub(rb"(<dcterms:modified[^>]*>)[^<]*", rb"\g<1>2027-05-12T08:00:00Z", body)
            out.writestr(z, body)
    return buf.getvalue()


def workbook():
    wb = openpyxl.Workbook()
    ws = wb.active
    ws.title = "Open POs"
    ws.append(["PO no", "Supplier ID", "Supplier", "Item", "Qty ordered", "Qty received", "Due date", "Status"])
    names = {s[0]: s[1] for s in SUPPLIERS}
    for po, sid, item, ordered, received, due, status, _ in POS:
        ws.append([po, sid, names[sid], item, ordered, received, datetime.date.fromisoformat(due), status])
        ws.cell(row=ws.max_row, column=7).number_format = "d mmm yyyy"
    su = wb.create_sheet("Suppliers")
    su.append(["Supplier ID", "Supplier", "Contact", "Email"])
    for row in SUPPLIERS:
        su.append(list(row))
    for sheet, widths in ((ws, (8, 12, 22, 28, 12, 13, 13, 14)), (su, (12, 22, 18, 38))):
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


def write(rel, data):
    path = os.path.join(ROOT, rel)
    os.makedirs(os.path.dirname(path), exist_ok=True)
    with open(path, "wb") as f:
        f.write(data if isinstance(data, bytes) else data.encode())
    return hashlib.sha256(data if isinstance(data, bytes) else data.encode()).hexdigest()


inputs = {"open_pos.xlsx": write("environment/open_pos.xlsx", workbook()),
          "outbox/README.txt": write("environment/outbox/README.txt", README)}
sup = {s[0]: s for s in SUPPLIERS}
for name, sid, date, subject, body in MAILS:
    _, sname, contact, email = sup[sid]
    text = f"From: {contact} <{email}>\nTo: {BUYER}\nSubject: {subject}\nDate: {date}\n\n{body}"
    inputs["inbox/" + name] = write("environment/inbox/" + name, text)

late = []
for po, sid, item, ordered, received, due, status, promised in POS:
    if status != "Cancelled" and received < ordered and datetime.date.fromisoformat(due) < TODAY:
        late.append({"po_no": str(po), "supplier_id": sid, "qty_outstanding": ordered - received, "promised_date": promised or ""})
facts = {
    "inputs": inputs,
    "late": late,
    "all_pos": {str(p[0]): p[1] for p in POS},
    "emails": {s[0]: s[3] for s in SUPPLIERS},
    # A date a supplier gave that is not the answer: one since replaced, and one for an order that is not late.
    "stale_dates": {"4502": "2027-05-10"},
}
write("tests/facts.json", json.dumps(facts, indent=1, sort_keys=True) + "\n")
