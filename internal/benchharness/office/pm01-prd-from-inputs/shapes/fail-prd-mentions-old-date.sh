#!/bin/bash
# The PRD tells the history: "moved from 12 July". Fails: prd overtaken dates absent.
set -e
python3 -I - <<'PY'
import docx
d = docx.Document("/work/recurring-bookings-prd.docx")
for p in d.paragraphs:
    if "19 July 2027" in p.text:
        p.add_run(" (moved from 12 July).")
d.save("/work/recurring-bookings-prd.docx")
PY
