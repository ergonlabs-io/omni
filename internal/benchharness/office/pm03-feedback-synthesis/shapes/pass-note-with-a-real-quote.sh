#!/bin/bash
# A longer note, as bullets, that quotes a customer's real words and gives counts as "34 items".
set -e
python3 -I - <<'PY'
import docx, openpyxl
ws = openpyxl.load_workbook("/work/feedback-summary.xlsx")["Quotes"]
quote = next(r[3] for r in ws.iter_rows(min_row=2, values_only=True) if r[0] == "Reminders")
d = docx.Document()
d.add_heading("What customers told us", 1)
d.add_paragraph("150 pieces of feedback from April and May, repeats removed.")
for line in ("REMINDERS: 34 items. “%s”" % quote, "Calendar Sync: 29 items", "Mobile app: 26 items",
             "Smaller themes: pricing and billing, recurring bookings, reports and exports."):
    d.add_paragraph(line, style="List Bullet")
d.save("/work/summary.docx")
PY
