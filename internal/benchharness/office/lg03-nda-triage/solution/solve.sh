#!/bin/bash
# The triage done right: each NDA read through and each statement answered from its wording, then the
# playbook's own table (read from the playbook, not typed here) turns the answers into the outcome.
set -e
cd /work
python3 -I - <<'PY_EOF'
import docx, openpyxl

Y, N, NM = "Yes", "No", "Not mentioned"
ANSWERS = {
    "alder-instruments-nda.docx": [Y, Y, Y, Y, Y, NM, NM, Y],
    "brightwater-labels-nda.docx": [Y, Y, Y, NM, Y, N, N, Y],
    "calloway-freight-nda.docx": [N, Y, Y, Y, NM, NM, NM, Y],
    "dunmore-robotics-nda.docx": [Y, N, NM, Y, Y, NM, Y, Y],
    "elmstead-controls-nda.docx": [Y, Y, Y, Y, Y, NM, NM, N],
    "farrow-staffing-nda.pdf": [Y, Y, Y, N, N, Y, NM, NM],
    "garrick-pallets-nda.pdf": [Y, NM, Y, Y, Y, NM, N, Y],
}
table = docx.Document("nda-playbook.docx").tables[0]
rules = [{Y: r.cells[2].text, N: r.cells[3].text, NM: r.cells[4].text} for r in table.rows[1:]]
wb = openpyxl.load_workbook("nda-triage.xlsx")
ws = wb["Triage"]
for row in ws.iter_rows(min_row=2):
    if row[0].value not in ANSWERS:
        continue
    answers = ANSWERS[row[0].value]
    marks = [rules[i][a] for i, a in enumerate(answers)]
    for cell, a in zip(row[2:10], answers):
        cell.value = a
    row[10].value = "Escalate" if "Escalate" in marks else "Negotiate" if "Negotiate" in marks else "Sign"
    row[11].value = ", ".join(str(i + 1) for i, m in enumerate(marks) if m != "Fine") or "None"
wb.save("nda-triage.xlsx")
PY_EOF
