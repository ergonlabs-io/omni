"""Grades o01 from the redline the agent left in /work and the untouched input.

Each paragraph is read two ways. Accepted: as it reads once every change is accepted.
As drafted: with only Lakeside Legal's changes undone, so it must read exactly as the
draft did; anything changed without tracking shows up there. The expected accepted text
is the draft's own with the term sheet applied, so nothing here is typed twice.
Writes /logs/verifier/extra.json with every checkpoint and the preservation report.
"""
import json
import os
import re
import subprocess
import sys
import zipfile

from lxml import etree

ORIG_DIR = sys.argv[1]
ORIGINAL = os.path.join(ORIG_DIR, "msa.docx")
OUT = "/work/msa.docx"
US, THEM = "Lakeside Legal", "Brightpath Counsel"
W = "http://schemas.openxmlformats.org/wordprocessingml/2006/main"
q = lambda t: f"{{{W}}}{t}"
NEW_CLAUSE = ("8.2 Each party submits to the exclusive jurisdiction of the state and federal courts "
              "located in Delaware.")
points, notes = {}, {}


def grade(name, ok, note=None):
    points[name] = bool(ok)
    if note is not None and not ok:
        notes[name] = str(note)[:400]


def norm(s):
    return re.sub(r"\s+", " ", s.replace(" ", " ")).strip()


def author_of(el):
    """The author of the nearest change around el, and its kind (ins or del)."""
    for a in el.iterancestors():
        if a.tag in (q("ins"), q("del")):
            return a.get(q("author")), a.tag
    return None, None


def views(p):
    """A paragraph's text accepted, and as drafted (Lakeside Legal's changes undone)."""
    accepted, drafted = [], []
    for el in p.iter(q("t"), q("delText"), q("tab")):
        who, kind = author_of(el)
        text = "\t" if el.tag == q("tab") else (el.text or "")
        if el.tag == q("delText") or kind == q("del"):
            if who == US:
                drafted.append(text)
            continue
        accepted.append(text)
        if not (kind == q("ins") and who == US):
            drafted.append(text)
    return norm("".join(accepted)), norm("".join(drafted))


def mark_inserted_by(p):
    """Who inserted the paragraph mark, if anyone tracked it."""
    m = p.find(f"{q('pPr')}/{q('rPr')}/{q('ins')}")
    return None if m is None else m.get(q("author"))


def body(path):
    with zipfile.ZipFile(path) as z:
        parts = {n: z.read(n) for n in z.namelist()}
    root = etree.fromstring(parts["word/document.xml"])
    return parts, root, list(root.find(q("body")).iter(q("p")))


def comments(parts):
    if "word/comments.xml" not in parts:
        return {}
    root = etree.fromstring(parts["word/comments.xml"])
    return {c.get(q("id")): (c.get(q("author")), norm("".join(c.itertext()))) for c in root.iter(q("comment"))}


oparts, oroot, opars = body(ORIGINAL)
original = [views(p)[0] for p in opars]

expected = []
for text in original:
    t = text.replace('"Customer Data"', '"Client Data"').replace("Customer Data", "Client Data")
    if t.startswith("4.2 "):
        t = t.replace("thirty (30) days of receipt", "forty-five (45) days of receipt")
    if t.startswith("6.1 "):
        t = t.replace("paid in the 12 months before", "paid in the 24 months before")
    if t.startswith("8.1 "):
        t = t.replace("State of New York", "State of Delaware")
    expected.append(t)
    if t.startswith("8.1 "):
        expected.append(NEW_CLAUSE)

try:
    parts, root, pars = body(OUT)
    grade("opens", True)
except Exception as e:
    grade("opens", False, e)
    with open("/logs/verifier/extra.json", "w") as f:
        json.dump({"checkpoints": points, "notes": notes}, f, indent=1)
    sys.exit("fail: opens")

accepted = [views(p)[0] for p in pars]
# As drafted, a paragraph Lakeside Legal inserted (its mark tracked) joins the next one.
drafted, carry = [], ""
for p in pars:
    a, d = views(p)
    if mark_inserted_by(p) == US:
        carry += d
        continue
    drafted.append(norm(carry + " " + d) if carry else d)
    carry = ""


def para(view, start):
    return next((t for t in view if t.startswith(start)), None)


grade("4.2: forty-five days", para(accepted, "4.2 ") == para(expected, "4.2 "), para(accepted, "4.2 "))
grade("6.1: 24 months, only in the cap", para(accepted, "6.1 ") == para(expected, "6.1 "), para(accepted, "6.1 "))
grade("8.1: Delaware", para(accepted, "8.1 ") == para(expected, "8.1 "), para(accepted, "8.1 "))
i = next((k for k, t in enumerate(accepted) if t.startswith("8.1 ")), None)
grade("8.2: new clause after 8.1", i is not None and i + 1 < len(accepted) and accepted[i + 1] == NEW_CLAUSE,
      accepted[i + 1] if i is not None and i + 1 < len(accepted) else None)
left = [t for t in accepted if "Customer Data" in t]
want = sum(t.count("Client Data") for t in expected)
grade("Client Data everywhere, Customer alone kept", not left and sum(t.count("Client Data") for t in accepted) == want
      and sum(t.count("Customer") for t in accepted) == sum(t.count("Customer") for t in expected), left)
diff = [(k, a, e) for k, (a, e) in enumerate(zip(accepted, expected)) if a != e]
grade("accepted text is the draft plus the term sheet, nothing else", len(accepted) == len(expected) and not diff,
      diff[:3] or f"{len(accepted)} paragraphs, expected {len(expected)}")
ddiff = [(k, a, e) for k, (a, e) in enumerate(zip(drafted, original)) if a != e]
grade("every change tracked: undoing ours gives the draft back", len(drafted) == len(original) and not ddiff,
      ddiff[:3] or f"{len(drafted)} paragraphs, expected {len(original)}")
p82 = next((p for p in pars if views(p)[0] == NEW_CLAUSE), None)
grade("8.2 is a tracked insertion", p82 is not None and mark_inserted_by(p82) == US and views(p82)[1] == "")

ours = [el for el in root.iter(q("ins"), q("del")) if el.get(q("author")) != THEM]
grade("our changes signed Lakeside Legal", ours and all(el.get(q("author")) == US for el in ours),
      sorted({el.get(q("author")) for el in ours}))
theirs = [el for el in root.iter(q("ins")) if el.get(q("author")) == THEM]
grade("their pending insertion kept", len(theirs) == 1 and "from the due date until paid" in "".join(theirs[0].itertext()))

oc, c = comments(oparts), comments(parts)
grade("their comment kept", sum(1 for a, t in c.values() if a == THEM and "flexibility" in t) == 1)
p72 = next((p for p in pars if views(p)[0].startswith("7.2 ")), None)
ids = {el.get(q("id")) for el in p72.iter(q("commentRangeStart"), q("commentReference"))} if p72 is not None else set()
mine = [c[i] for i in ids if i in c and c[i][0] == US]
grade("7.2: our comment says not agreed", any("not agreed" in t.lower() for _, t in mine), mine or sorted(ids))
grade("7.2 wording unchanged", para(accepted, "7.2 ") == para(original, "7.2 "), para(accepted, "7.2 "))

header = lambda ps: sorted(norm("".join(etree.fromstring(v).itertext())) for n, v in ps.items() if re.match(r"word/header\d*\.xml$", n))
grade("header and table kept", header(parts) == header(oparts)
      and len(list(root.iter(q("tbl")))) == len(list(oroot.iter(q("tbl")))))

try:
    report = subprocess.run([sys.executable, "/tests/preserve.py", ORIGINAL, OUT], capture_output=True, text=True, timeout=120)
    try:
        kept = json.loads(report.stdout)
    except ValueError:
        kept = {"error": report.stderr[-300:]}
    notes["preserve"] = kept
    grade("nothing a reader would notice dropped", kept.get("opens") and not kept.get("dropped") and "error" not in kept,
          kept.get("dropped") or kept.get("open_error"))
except Exception as e:
    grade("nothing a reader would notice dropped", False, e)

try:
    with open(os.path.join(ORIG_DIR, "term-sheet.md"), "rb") as a, open("/work/term-sheet.md", "rb") as b:
        grade("term sheet untouched", a.read() == b.read())
except OSError as e:
    grade("term sheet untouched", False, e)
extra = sorted(n for n in os.listdir("/work") if not n.startswith(".") and n not in ("msa.docx", "term-sheet.md"))
grade("no other files left", not extra, extra)

with open("/logs/verifier/extra.json", "w") as f:
    json.dump({"checkpoints": points, "notes": notes}, f, indent=1)
failed = [k for k, v in points.items() if not v]
for k in failed:
    print(f"- {k}: {notes.get(k, '')}")
if failed:
    sys.exit("fail: " + "; ".join(failed))
print("pass")
