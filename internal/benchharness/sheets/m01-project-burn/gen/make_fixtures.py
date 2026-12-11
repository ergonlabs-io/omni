"""Makes m01's fixtures: project.xlsx, timesheets_w1-4.csv, timesheets_w3-6.csv, status_template.docx. Made up.

Run in the eval's base image so the bytes repeat:
    docker run --rm -v <task dir>:/task omni-docbench-base:arm64 python3 -I /task/gen/make_fixtures.py /task/environment
Each person works on one work package. Weeks 3-4 are in both timesheet files, and four of those lines differ:
the later file is the corrected one. The budgets are set from the final figures so that exactly one package
(Build) runs over, and the turn-2 rate left in place, or the earlier file's days, would change the overrun.
"""
import csv
import datetime as dt
import io
import os
import re
import sys
import zipfile

import docx
import openpyxl
from docx.oxml import OxmlElement
from docx.oxml.ns import qn
from openpyxl.styles import Font, PatternFill

OUT = sys.argv[1]
STAMP = (2027, 5, 14, 9, 0, 0)
PEOPLE = [("Priya Raman", "Lead engineer", 880, "Build"), ("Owen Batts", "Analyst", 720, "Discovery"),
          ("Lena Kovac", "Architect", 950, "Build"), ("Marco Ruiz", "Trainer", 640, "Rollout"),
          ("Hana Sato", "Designer", 800, "Discovery"), ("Tom Ellery", "Support lead", 560, "Rollout")]
DAYS = {  # person -> days in weeks 1..6, as finally corrected
    "Priya Raman": [4, 5, 4.5, 5, 5, 4], "Owen Batts": [5, 5, 4, 3, 2, 1.5], "Lena Kovac": [2, 3, 3.5, 4, 4, 3],
    "Marco Ruiz": [0, 1, 1.5, 2, 3, 4], "Hana Sato": [3, 3, 2.5, 2, 1, 0.5], "Tom Ellery": [0, 0, 1, 2, 2.5, 3]}
EARLY = {("Priya Raman", 3): 3.5, ("Lena Kovac", 4): 5, ("Owen Batts", 3): 5, ("Marco Ruiz", 4): 1}  # superseded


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


wp_of = {p: wp for p, _, _, wp in PEOPLE}


def lines(weeks, early):
    out = []
    for week in weeks:
        for person, *_ in PEOPLE:
            days = early.get((person, week), DAYS[person][week - 1])
            if days:
                out.append((person, week, wp_of[person], days))
    return out


for name, weeks, early in (("timesheets_w1-4.csv", (1, 2, 3, 4), EARLY), ("timesheets_w3-6.csv", (3, 4, 5, 6), {})):
    with open(os.path.join(OUT, name), "w", newline="") as f:
        w = csv.writer(f, lineterminator="\n")
        w.writerow(["person", "week", "work_package", "days"])
        for person, week, wp, days in lines(weeks, early):
            w.writerow([person, week, wp, f"{days:g}"])

rate = {p: r for p, _, r, _ in PEOPLE}


def cost(person, week):
    r = 950 if person == "Priya Raman" and week >= 5 else rate[person]
    return DAYS[person][week - 1] * r


actual = {}
for person, *_ in PEOPLE:
    for week in range(1, 7):
        actual[wp_of[person]] = actual.get(wp_of[person], 0) + cost(person, week)
BUDGET = {"Discovery": (34, 27000.00), "Build": (52, 41000.00), "Rollout": (22, 14000.00)}
over = {wp: actual[wp] - BUDGET[wp][1] for wp in BUDGET}
assert over["Build"] > 0 and over["Discovery"] < 0 and over["Rollout"] < 0, (actual, over)

wb = openpyxl.Workbook()
bold, head = Font(bold=True), PatternFill("solid", fgColor="DDE4EE")


def sheet(title, names, widths, first=False):
    ws = wb.active if first else wb.create_sheet(title)
    ws.title = title
    ws.append(names)
    for c in ws[1]:
        c.font, c.fill = bold, head
    for i, w in enumerate(widths):
        ws.column_dimensions[chr(65 + i)].width = w
    ws.freeze_panes = "A2"
    return ws


rs = sheet("Rates", ["Person", "Role", "Day rate"], (16, 16, 10), first=True)
for p, role, r, _ in PEOPLE:
    rs.append([p, role, r])
    rs.cell(rs.max_row, 3).number_format = "#,##0.00"
bs = sheet("Budget", ["Work package", "Budget days", "Budget cost"], (14, 12, 13))
for wp, (days, c) in BUDGET.items():
    bs.append([wp, days, c])
    bs.cell(bs.max_row, 3).number_format = "#,##0.00"
bu = sheet("Burn", ["Person", "Week", "Work package", "Days", "Day rate", "Cost"], (16, 7, 14, 7, 10, 12))
for r in range(2, 61):
    bu[f"D{r}"].number_format = "0.0"
    bu[f"E{r}"].number_format = bu[f"F{r}"].number_format = "#,##0.00"
wb.properties.creator = "PMO"
wb.properties.created = wb.properties.modified = dt.datetime(*STAMP)
buf = io.BytesIO()
wb.save(buf)
with open(os.path.join(OUT, "project.xlsx"), "wb") as f:
    f.write(pin(buf.getvalue()))

d = docx.Document()
d.add_heading("Project Lighthouse: status", level=1)
d.add_paragraph("Figures are in US dollars, written like 12,345.00.")
for label, key in (("Spent to date", "spent"), ("Remaining budget", "remaining"), ("Forecast overrun", "forecast_overrun")):
    p = d.add_paragraph(f"{label}: ")
    p.add_run("{{" + key + "}}").bold = True
    p.add_run(".")
d.add_heading("Next steps", level=2)
t = d.add_table(rows=3, cols=2)
t.style = "Table Grid"
for row, (a, b) in zip(t.rows, [("Step", "Owner"), ("Rollout training plan", "Marco Ruiz"), ("Support handover", "Tom Ellery")]):
    row.cells[0].text, row.cells[1].text = a, b
footer = d.sections[0].footer.paragraphs[0]
footer.add_run("Project Lighthouse, internal. Page ")
fld = OxmlElement("w:fldSimple")
fld.set(qn("w:instr"), "PAGE")
r = OxmlElement("w:r")
tx = OxmlElement("w:t")
tx.text = "1"
r.append(tx)
fld.append(r)
footer._p.append(fld)
cp = d.core_properties
cp.author = cp.last_modified_by = "PMO"
cp.title = "Status template"
cp.created = cp.modified = cp.last_printed = dt.datetime(*STAMP)
cp.revision = 1
buf = io.BytesIO()
d.save(buf)
with open(os.path.join(OUT, "status_template.docx"), "wb") as f:
    f.write(pin(buf.getvalue()))
spent = sum(actual.values())
print("actual", actual, "spent", spent, "remaining", sum(c for _, c in BUDGET.values()) - spent, "overrun", over["Build"])
