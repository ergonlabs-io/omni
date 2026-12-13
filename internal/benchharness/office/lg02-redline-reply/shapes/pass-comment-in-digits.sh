#!/bin/bash
# Gives our position in the comments in digits and other words: "12 months", "60 days".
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


swap("word/comments.xml", "the twelve (12) months before the claim", "the 12 months before the claim")
swap("word/comments.xml", "can agree sixty (60) days", "can go to 60 days")
with zipfile.ZipFile(PATH, "w", zipfile.ZIP_DEFLATED) as out:
    for i in infos:
        out.writestr(i, parts[i.filename])
PY
