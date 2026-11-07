mkdir -p /work/submission
python3 - <<'PY'
import re, zipfile
f = "ppt_006_delete_outdated_slide_seed.pptx"
zin = zipfile.ZipFile("/work/" + f)
names = zin.namelist()
slide = None
for n in names:
    if re.fullmatch(r"ppt/slides/slide\d+\.xml", n) and b"Old Appendix (DELETE ME)" in zin.read(n):
        slide = n
base = slide.rsplit("/", 1)[1]
rels = zin.read("ppt/_rels/presentation.xml.rels").decode()
rid = re.search(r'<Relationship Id="(rId\d+)"[^>]*Target="slides/%s"[^>]*/>' % base, rels).group(1)
zout = zipfile.ZipFile("/work/submission/" + f, "w", zipfile.ZIP_DEFLATED)
for item in zin.infolist():
    n = item.filename
    if n == slide or n == "ppt/slides/_rels/%s.rels" % base:
        continue
    data = zin.read(n)
    if n == "ppt/presentation.xml":
        data = re.sub(r'<p:sldId [^>]*r:id="%s"[^>]*/>' % rid, "", data.decode()).encode()
    elif n == "ppt/_rels/presentation.xml.rels":
        data = re.sub(r'<Relationship Id="%s"[^>]*/>' % rid, "", data.decode()).encode()
    elif n == "[Content_Types].xml":
        data = re.sub(r'<Override PartName="/%s"[^>]*/>' % slide, "", data.decode()).encode()
    zout.writestr(item, data)
zout.close()
PY
ls -l /work/submission
