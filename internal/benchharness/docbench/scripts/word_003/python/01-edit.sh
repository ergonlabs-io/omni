mkdir -p /work/submission
python3 - <<'PY'
from docx import Document
f = "word_003_client_letter_editing_seed.docx"
d = Document("/work/" + f)
for p in d.paragraphs:
    if p.text.startswith("Hi team, just checking again"):
        p.runs[0].text = "Good afternoon, we are following up on the documentation we understood would be ready last Thursday, which we have not yet received."
    elif p.text.startswith("Can you please get this sorted fast"):
        p.runs[0].text = "Could you please send the corrected files today? Our operations team is waiting on them, and we would appreciate your prompt attention."
d.save("/work/submission/" + f)
PY
ls -l /work/submission
