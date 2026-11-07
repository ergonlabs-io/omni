mkdir -p /work/submission
python3 - <<'PY'
import re, zipfile
f = "word_006_section_reorder_seed.docx"
zin = zipfile.ZipFile("/work/" + f)
zout = zipfile.ZipFile("/work/submission/" + f, "w", zipfile.ZIP_DEFLATED)
for item in zin.infolist():
    data = zin.read(item.filename)
    if item.filename == "word/document.xml":
        s = data.decode("utf-8")
        head, rest = s.split("<w:body>", 1)
        body, tail = rest.rsplit("</w:body>", 1)
        paras = re.findall(r"<w:p>.*?</w:p>|<w:p [^>]*>.*?</w:p>", body, re.S)
        rest_of_body = body.replace("".join(paras), "", 1)
        groups = [paras[i:i + 3] for i in range(0, len(paras), 3)]  # heading, text, page break
        order = [1, 3, 2, 0]  # executive summary, findings, next steps, appendix
        body = "".join("".join(groups[i]) for i in order) + rest_of_body
        data = (head + "<w:body>" + body + "</w:body>" + tail).encode("utf-8")
    zout.writestr(item, data)
zout.close()
PY
ls -l /work/submission
