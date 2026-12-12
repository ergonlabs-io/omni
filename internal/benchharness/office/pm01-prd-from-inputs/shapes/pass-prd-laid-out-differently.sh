#!/bin/bash
# Another layout of the same PRD: numbered headings in plain bold paragraphs, the requirement
# number in the second column, an American date, and the open questions in a table.
set -e
python3 -I - <<'PY'
import docx
old = docx.Document("/work/recurring-bookings-prd.docx")
reqs = [(r.cells[0].text, r.cells[1].text) for r in old.tables[0].rows[1:]]
base = [p.text for p in old.paragraphs if "active Pro and Business accounts made" in p.text][0]
d = docx.Document()
d.add_heading("Recurring bookings PRD", 0)
def head(n, name):
    d.add_paragraph().add_run("%d. %s:" % (n, name)).bold = True
head(1, "PROBLEM".title()); d.add_paragraph(base)
head(2, "Goals"); d.add_paragraph("One-step repeat booking. Target: 30 percent of active Pro and Business accounts create a series within 60 days.")
head(3, "Scope"); d.add_paragraph("Pro and Business only; Starter is out of scope for this release. Email reminders; SMS is not part of launch.")
head(4, "Requirements")
t = d.add_table(rows=1, cols=3)
for i, h in enumerate(("Priority", "ID", "Requirement")):
    t.rows[0].cells[i].text = h
for n, what in reqs:
    c = t.add_row().cells
    c[0].text, c[1].text, c[2].text = "Must", n + ".", what
head(5, "Launch plan"); d.add_paragraph("General availability: July 19th, 2027.")
head(6, "Open questions")
q = d.add_table(rows=1, cols=2)
q.rows[0].cells[0].text, q.rows[0].cells[1].text = "Question", "Owner"
for a, b in (("Deposit on every visit or only the first?", "Priya"), ("Noshow rate for repeat clients: no data yet", "Dana")):
    c = q.add_row().cells
    c[0].text, c[1].text = a, b
d.save("/work/recurring-bookings-prd.docx")
PY
