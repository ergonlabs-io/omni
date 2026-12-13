#!/bin/bash
# Accepts Corvane's change to 9.1 in the document itself, so their markup is gone.
set -e
python3 -I - <<'PY'
import zipfile
PATH = "/work/services-agreement-corvane-redline.docx"
z = zipfile.ZipFile(PATH)
infos = z.infolist()
parts = {i.filename: z.read(i.filename) for i in infos}
z.close()


def swap(part, old, new):
    text = parts[part].decode("utf-8")
    assert text.count(old) == 1, (part, old, text.count(old))
    parts[part] = text.replace(old, new).encode("utf-8")


import re
text = parts["word/document.xml"].decode("utf-8")
new, n = re.subn(r"<w:ins\b[^>]*>((?:(?!</w:ins>).)*A copy shall also be sent(?:(?!</w:ins>).)*)</w:ins>", r"\1", text, flags=re.S)
assert n == 1, n
parts["word/document.xml"] = new.encode("utf-8")
with zipfile.ZipFile(PATH, "w", zipfile.ZIP_DEFLATED) as out:
    for i in infos:
        out.writestr(i, parts[i.filename])
PY
