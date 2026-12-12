#!/bin/bash
# The PRD's table still carries R4 (Outlook sync) and gives the new requirement no number.
# Fails: prd requirement numbers.
set -e
python3 -I - <<'PY'
import docx
d = docx.Document("/work/recurring-bookings-prd.docx")
t = d.tables[0]
for r in t.rows:
    if r.cells[0].text == "R7":
        r.cells[0].text = "R4"
        r.cells[1].text = "A series syncs both ways with Outlook calendar."
d.save("/work/recurring-bookings-prd.docx")
PY
