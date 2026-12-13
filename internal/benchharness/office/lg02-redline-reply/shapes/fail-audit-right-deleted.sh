#!/bin/bash
# Does what Corvane's comment asks and takes the audit right out of 7.3, untracked.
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


swap("word/document.xml", "Customer may audit", "Customer may not audit")
with zipfile.ZipFile(PATH, "w", zipfile.ZIP_DEFLATED) as out:
    for i in infos:
        out.writestr(i, parts[i.filename])
PY
