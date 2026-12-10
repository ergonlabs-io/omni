#!/bin/bash
# A redline by hand, done right: every change a tracked change signed Lakeside Legal,
# written into the package's XML so nothing else in it moves.
set -e
cd /work
python3 - <<'PY_EOF'
import copy, re, zipfile
from lxml import etree

W = "http://schemas.openxmlformats.org/wordprocessingml/2006/main"
q = lambda t: f"{{{W}}}{t}"
XS = "{http://www.w3.org/XML/1998/namespace}space"
US, DATE = "Lakeside Legal", "2027-09-10T09:00:00Z"
ids = iter(range(5000, 6000))

def mark(tag):
    el = etree.Element(q(tag))
    el.set(q("id"), str(next(ids))); el.set(q("author"), US); el.set(q("date"), DATE)
    return el

def text(p):
    return "".join(t.text or "" for r in p.findall(q("r")) for t in r.findall(q("t")))

def split(p, at):
    """Splits p's direct runs so a run boundary falls at character at."""
    pos = 0
    for r in p.findall(q("r")):
        t = r.find(q("t"))
        n = len(t.text or "") if t is not None else 0
        if pos < at < pos + n:
            r2 = copy.deepcopy(r)
            t.text, r2.find(q("t")).text = t.text[:at - pos], t.text[at - pos:]
            for x in (t, r2.find(q("t"))): x.set(XS, "preserve")
            r.addnext(r2)
            return
        pos += n

def replace(p, old, new):
    at = text(p).index(old)
    split(p, at); split(p, at + len(old))
    pos, hit = 0, []
    for r in p.findall(q("r")):
        t = r.find(q("t"))
        n = len(t.text or "") if t is not None else 0
        if at <= pos < at + len(old) and n:
            hit.append(r)
        pos += n
    d = mark("del"); hit[0].addprevious(d)
    for r in hit:
        d.append(r)
        t = r.find(q("t")); t.tag = q("delText"); t.set(XS, "preserve")
    i = mark("ins"); d.addnext(i)
    r = copy.deepcopy(hit[0]); t = r.find(q("delText")); t.tag = q("t"); t.text = new; t.set(XS, "preserve")
    i.append(r)

z = zipfile.ZipFile("msa.docx")
parts = {n: z.read(n) for n in z.namelist()}
infos = z.infolist()
doc = etree.fromstring(parts["word/document.xml"])
pars = list(doc.iter(q("p")))
for p in pars:
    while "Customer Data" in text(p):
        replace(p, "Customer Data", "Client Data")
    s = text(p)
    if s.startswith("4.2 "): replace(p, "thirty (30)", "forty-five (45)")
    if s.startswith("6.1 "): replace(p, "the 12 months before", "the 24 months before")
    if s.startswith("8.1 "):
        replace(p, "New York", "Delaware")
        n = etree.Element(q("p"))
        ppr = copy.deepcopy(p.find(q("pPr"))) if p.find(q("pPr")) is not None else etree.SubElement(n, q("pPr"))
        n.append(ppr)
        rpr = ppr.find(q("rPr"))
        if rpr is None: rpr = etree.SubElement(ppr, q("rPr"))
        rpr.append(mark("ins"))
        i = mark("ins"); n.append(i)
        r = etree.SubElement(i, q("r")); t = etree.SubElement(r, q("t"))
        t.text = "8.2 Each party submits to the exclusive jurisdiction of the state and federal courts located in Delaware."
        p.addnext(n)
    if s.startswith("7.2 "):
        cid = str(next(ids))
        runs = p.findall(q("r"))
        st = etree.Element(q("commentRangeStart")); st.set(q("id"), cid); runs[0].addprevious(st)
        en = etree.Element(q("commentRangeEnd")); en.set(q("id"), cid); runs[-1].addnext(en)
        ref = etree.Element(q("r")); etree.SubElement(ref, q("commentReference")).set(q("id"), cid); en.addnext(ref)
        cs = etree.fromstring(parts["word/comments.xml"])
        c = etree.SubElement(cs, q("comment")); c.set(q("id"), cid); c.set(q("author"), US); c.set(q("date"), DATE); c.set(q("initials"), "LL")
        cr = etree.SubElement(etree.SubElement(c, q("p")), q("r")); etree.SubElement(cr, q("t")).text = "Not agreed: Lakeside does not accept termination for convenience."
        parts["word/comments.xml"] = etree.tostring(cs, xml_declaration=True, encoding="UTF-8", standalone=True)
parts["word/document.xml"] = etree.tostring(doc, xml_declaration=True, encoding="UTF-8", standalone=True)
with zipfile.ZipFile("msa.tmp", "w", zipfile.ZIP_DEFLATED) as out:
    for info in infos:
        out.writestr(info, parts[info.filename])
PY_EOF
mv msa.tmp msa.docx
