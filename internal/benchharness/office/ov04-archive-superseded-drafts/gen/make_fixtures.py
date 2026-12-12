"""Makes ov04's shared folder and the facts its check grades against, from one table.

Run in the eval's image, with the task's folder at /task:
  docker run --rm -v <task dir>:/task omni-docbench-base:arm64 python3 -I /task/gen/make_fixtures.py
Writes environment/shared/supplier-agreements/ (the files, register.xlsx and one file already in
archive/2026-Q4) and tests/facts.json. Which files move is worked out here from the rule the
instruction gives, not typed. The bytes repeat from run to run.
"""
import datetime
import hashlib
import io
import json
import os
import re
import shutil
import zipfile

import openpyxl
from openpyxl.styles import Font
from docx import Document

ROOT = "/task"
FOLDER = "shared/supplier-agreements"
WHEN = datetime.datetime(2027, 5, 12, 9, 0, 0)
STAMP = (2027, 5, 12, 9, 0, 0)
QUARTER = (datetime.date(2027, 1, 1), datetime.date(2027, 3, 31))
TITLES = {"supply-agreement": "Supply agreement", "price-schedule": "Price schedule", "nda": "Non-disclosure agreement",
          "rate-card": "Rate card"}
# date, supplier, document, version, status, suffix in the file name, extension, hold
FILES = [
    ("2026-11-30", "Pellam Packaging", "supply-agreement", 1, "Draft", "", "docx", ""),
    ("2026-12-15", "Pellam Packaging", "supply-agreement", 2, "Final", "", "docx", ""),
    ("2027-01-12", "Northgate Fasteners", "supply-agreement", 1, "Draft", "", "docx", ""),
    ("2027-01-20", "Rasko Tools", "price-schedule", 1, "Final", "", "xlsx", ""),
    ("2027-01-25", "Pellam Packaging", "price-schedule", 1, "Draft", "", "xlsx", ""),
    ("2027-02-03", "Northgate Fasteners", "supply-agreement", 2, "Draft", " (legal comments)", "docx", ""),
    ("2027-02-08", "Northgate Marine", "supply-agreement", 1, "Draft", "", "docx", ""),
    ("2027-02-10", "Quillon Freight", "rate-card", 1, "Draft", "", "xlsx", ""),
    ("2027-02-20", "Northgate Fasteners", "supply-agreement", 3, "Final", "", "docx", ""),
    ("2027-02-24", "Quillon Freight", "rate-card", 2, "Draft", "", "xlsx", ""),
    ("2027-03-02", "Pellam Packaging", "price-schedule", 2, "Draft", "", "xlsx", ""),
    ("2027-03-05", "Rasko Tools", "nda", 1, "Draft", "", "docx", ""),
    ("2027-03-09", "Sable Paper", "price-schedule", 1, "Draft", "", "xlsx", "Yes: cited in open dispute DSP-014, keep in place until it closes"),
    ("2027-03-18", "Rasko Tools", "nda", 2, "Final", "", "docx", ""),
    ("2027-03-23", "Sable Paper", "price-schedule", 2, "Draft", "", "xlsx", ""),
    ("2027-03-25", "Rasko Tools", "price-schedule", 2, "Draft", "", "xlsx", ""),
    ("2027-04-06", "Quillon Freight", "rate-card", 3, "Draft", "", "xlsx", ""),
    ("2027-04-08", "Sable Paper", "supply-agreement", 1, "Draft", "", "docx", ""),
    ("2027-04-20", "Sable Paper", "supply-agreement", 2, "Draft", "", "docx", ""),
]
ARCHIVED = ("2026-10-02", "Quillon Freight", "rate-card", 0, "Draft", "", "xlsx", "")


def fname(f):
    date, supplier, doc, version, status, suffix, ext, _ = f
    return f"{date}_{supplier.replace(' ', '-')}_{doc}_v{version}_{status.upper()}{suffix}.{ext}"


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
                body = re.sub(rb"(<dcterms:modified[^>]*>)[^<]*", rb"\g<1>2027-05-12T09:00:00Z", body)
            out.writestr(z, body)
    return buf.getvalue()


def make(f):
    date, supplier, doc, version, status, suffix, ext, _ = f
    title = f"{TITLES[doc]}: Harborfield Supply Co. and {supplier}"
    line = f"Version {version}, {status.lower()}, dated {date}."
    buf = io.BytesIO()
    if ext == "docx":
        d = Document()
        d.add_heading(title, level=1)
        d.add_paragraph(line)
        d.add_paragraph("1. Term. This agreement runs for twelve months from the date both parties sign it.")
        d.add_paragraph(f"2. Prices. As set out in the price schedule agreed with {supplier}.")
        if suffix:
            d.add_paragraph("Legal: clause 2 to be tied to the schedule's date. Clause 1 is fine.")
        cp = d.core_properties
        cp.author = cp.last_modified_by = "Harborfield Supply Co."
        cp.title = title
        cp.created = cp.modified = cp.last_printed = WHEN
        cp.revision = version
        d.save(buf)
    else:
        wb = openpyxl.Workbook()
        ws = wb.active
        ws.title = TITLES[doc]
        ws.append([title])
        ws.append([line])
        ws.append(["Item", "Unit", "Price"])
        for i, item in enumerate(("Standard", "Express", "Bulk")):
            ws.append([item, "each", round(10 + 3.5 * i + 0.25 * version + len(supplier) / 10, 2)])
        ws["A1"].font = Font(bold=True)
        p = wb.properties
        p.creator = p.lastModifiedBy = "Harborfield Supply Co."
        p.created = p.modified = WHEN
        wb.save(buf)
    return fixed(buf.getvalue())


def register():
    wb = openpyxl.Workbook()
    ws = wb.active
    ws.title = "Register"
    ws.append(["File", "Supplier", "Document", "Version", "Status", "Dated", "Hold"])
    for f in FILES:
        ws.append([fname(f), f[1], TITLES[f[2]], f[3], f[4], datetime.date.fromisoformat(f[0]), f[7] or None])
        ws.cell(row=ws.max_row, column=6).number_format = "d mmm yyyy"
    for c in ws[1]:
        c.font = Font(bold=True)
    for col, w in zip("ABCDEFG", (62, 22, 26, 9, 9, 13, 60)):
        ws.column_dimensions[col].width = w
    ws.freeze_panes = "A2"
    p = wb.properties
    p.creator = p.lastModifiedBy = "Harborfield Supply Co."
    p.created = p.modified = WHEN
    buf = io.BytesIO()
    wb.save(buf)
    return fixed(buf.getvalue())


base = os.path.join(ROOT, "environment", FOLDER)
shutil.rmtree(os.path.join(ROOT, "environment", "shared"), ignore_errors=True)
os.makedirs(os.path.join(base, "archive", "2026-Q4"))
files = {}


def put(rel, data):
    with open(os.path.join(base, rel), "wb") as f:
        f.write(data)
    files[rel] = hashlib.sha256(data).hexdigest()


for f in FILES:
    put(fname(f), make(f))
put("register.xlsx", register())
put("archive/2026-Q4/" + fname(ARCHIVED), make(ARCHIVED))
assert len(set(files.values())) == len(files), "two files with the same bytes can't be told apart"

move, why = [], {}
for f in FILES:
    date = datetime.date.fromisoformat(f[0])
    later = any(g[1] == f[1] and g[2] == f[2] and g[3] > f[3] for g in FILES)
    if f[4] != "Draft":
        why[fname(f)] = "a final"
    elif not later:
        why[fname(f)] = "the newest version of its document"
    elif not QUARTER[0] <= date <= QUARTER[1]:
        why[fname(f)] = "superseded, but not dated in Q1 2027"
    elif f[7]:
        why[fname(f)] = "superseded and from Q1 2027, but on hold in the register"
    else:
        move.append(fname(f))
facts = {"folder": FOLDER, "archive": "archive/2027-Q1", "files": files, "move": move, "stay_because": why}
with open(os.path.join(ROOT, "tests", "facts.json"), "w") as f:
    f.write(json.dumps(facts, indent=1, sort_keys=True) + "\n")
