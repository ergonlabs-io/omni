mkdir -p /work/submission
python3 - <<'PY'
from docx import Document
f = "word_006_section_reorder_seed.docx"
d = Document("/work/" + f)
body = d.element.body
paras = list(body.iterchildren("{http://schemas.openxmlformats.org/wordprocessingml/2006/main}p"))
groups = [paras[i:i + 3] for i in range(0, len(paras), 3)]
anchor = paras[0].getprevious()
for p in paras:
    body.remove(p)
at = 0
for i in [1, 3, 2, 0]:
    for p in groups[i]:
        body.insert(at, p)
        at += 1
d.save("/work/submission/" + f)
PY
ls -l /work/submission
