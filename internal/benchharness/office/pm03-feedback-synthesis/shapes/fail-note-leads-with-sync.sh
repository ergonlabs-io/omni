#!/bin/bash
# The note ranks Calendar sync first, as the uncleaned export would. Fails: note: the three biggest themes in order.
set -e
python3 -I - <<'PY'
import docx
d = docx.Document()
d.add_paragraph("We read everything customers sent in April and May. The biggest theme was Calendar sync (36), then Reminders (35), then Mobile app (28).")
d.save("/work/summary.docx")
PY
