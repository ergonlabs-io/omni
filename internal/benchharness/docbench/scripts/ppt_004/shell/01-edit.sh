mkdir -p /work/submission
python3 - <<'PY'
import re, zipfile
f = "ppt_004_slide_reorder_seed.pptx"
zin = zipfile.ZipFile("/work/" + f)
pres = zin.read("ppt/presentation.xml").decode()
rels = zin.read("ppt/_rels/presentation.xml.rels").decode()
ids = re.findall(r"<p:sldId [^>]*/>", pres)
def title(entry):
    rid = re.search(r'r:id="(rId\d+)"', entry).group(1)
    target = re.search(r'<Relationship Id="%s"[^>]*Target="([^"]+)"' % rid, rels).group(1)
    xml = zin.read("ppt/" + target).decode()
    return re.search(r"<a:t>([^<]*)</a:t>", xml).group(1)
by_title = {title(e): e for e in ids}
want = ["1. Executive Summary", "2. Root Cause", "3. Implementation Plan", "4. Appendix"]
pres = pres.replace("".join(ids), "".join(by_title[t] for t in want))
zout = zipfile.ZipFile("/work/submission/" + f, "w", zipfile.ZIP_DEFLATED)
for item in zin.infolist():
    data = zin.read(item.filename)
    if item.filename == "ppt/presentation.xml":
        data = pres.encode()
    zout.writestr(item, data)
zout.close()
PY
ls -l /work/submission
