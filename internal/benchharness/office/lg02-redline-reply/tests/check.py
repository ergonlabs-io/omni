"""Grades lg02 (reply to a redline) from what the agent left in /work and the untouched inputs.

The redline is read three ways. Their markup: every tracked change and comment of Corvane Legal, which
must be there exactly as it came. As received: each paragraph with Harborfield Legal's changes undone,
which must read as the redline did, so nothing was changed without tracking. Accepted: each paragraph
with every change accepted, which must be the redline's own except clause 2.3, where our tracked change
puts back the rate from the version we sent. A comment belongs to the clause whose paragraph holds its
range or reference. Writes /logs/verifier/extra.json with every checkpoint and the preservation report.
"""
import hashlib
import json
import os
import re
import subprocess
import sys
import zipfile

import openpyxl
from lxml import etree

ORIG = sys.argv[1]
if not os.path.isdir(ORIG):
    sys.exit("fail: the untouched inputs are not at " + ORIG + ", so there is nothing to compare with")
NAME = "services-agreement-corvane-redline.docx"
OUT, SHEET = "/work/" + NAME, "/work/decisions.xlsx"
US, THEM = "Harborfield Legal", "Corvane Legal"
W = "http://schemas.openxmlformats.org/wordprocessingml/2006/main"
q = lambda t: f"{{{W}}}{t}"
# clause: decision, what a counter has to name (in the sheet and in our comment), the internal floor that
# must not appear in a comment on that clause
KEY = {
    "2.2": ("accept", None, None),
    "2.3": ("counter", r"\b4\s?(%|per ?cent)", None),
    "3.1": ("counter", r"\b8\s?(%|per ?cent)", r"\b6\s?(%|per ?cent)|\bsix per ?cent"),
    "4.1": ("counter", r"\b(12|twelve)\b", r"\b(9|nine)\b"),
    "4.2": ("accept", None, None),
    "5.1": ("escalate", None, None),
    "6.2": ("counter", r"\b(60|sixty)\b", r"\b(45|forty-five|forty five)\b"),
    "7.3": ("escalate", None, None),
    "8.1": ("escalate", None, None),
    "9.1": ("accept", None, None),
}
points, notes = {}, {}


def grade(name, ok, note=None):
    points[name] = bool(ok)
    if note is not None and not ok:
        notes[name] = str(note)[:500]


def finish():
    with open("/logs/verifier/extra.json", "w") as f:
        json.dump({"checkpoints": points, "notes": notes}, f, indent=1)
    failed = [k for k, v in points.items() if not v]
    for k in failed:
        print(f"- {k}: {notes.get(k, '')}")
    if failed:
        sys.exit("fail: " + "; ".join(failed))
    print("pass")
    sys.exit(0)


def norm(s):
    return re.sub(r"\s+", " ", s.replace(" ", " ")).strip()


def change_of(el):
    """The nearest tracked change around el: (author, ins or del)."""
    for a in el.iterancestors():
        if a.tag in (q("ins"), q("del")):
            return a.get(q("author")), a.tag
    return None, None


def views(p):
    """A paragraph accepted, and as received (Harborfield Legal's changes undone, the rest accepted)."""
    accepted, received = [], []
    for el in p.iter(q("t"), q("delText")):
        who, kind = change_of(el)
        text = el.text or ""
        if el.tag == q("delText") or kind == q("del"):
            if who == US:
                received.append(text)
            continue
        accepted.append(text)
        if not (kind == q("ins") and who == US):
            received.append(text)
    return norm("".join(accepted)), norm("".join(received))


def load(path):
    with zipfile.ZipFile(path) as z:
        parts = {n: z.read(n) for n in z.namelist()}
    root = etree.fromstring(parts["word/document.xml"])
    return parts, root, list(root.find(q("body")).iter(q("p")))


def marks(root, pars):
    """Their tracked changes, in order: kind, date, text and the paragraph each sits in."""
    out = []
    for i, p in enumerate(pars):
        for el in p.iter(q("ins"), q("del")):
            if el.get(q("author")) == THEM:
                out.append((etree.QName(el).localname, el.get(q("date")), i,
                            "".join(t.text or "" for t in el.iter(q("t"), q("delText")))))
    return out


def comments(parts):
    if "word/comments.xml" not in parts:
        return {}
    root = etree.fromstring(parts["word/comments.xml"])
    return {c.get(q("id")): (c.get(q("author")), norm("".join(t.text or "" for t in c.iter(q("t")))))
            for c in root.iter(q("comment"))}


def clause(text):
    m = re.match(r"(\d+\.\d+) ", text)
    return m.group(1) if m else None


def sha(path):
    with open(path, "rb") as f:
        return hashlib.sha256(f.read()).hexdigest()


oparts, oroot, opars = load(os.path.join(ORIG, NAME))
_, _, spars = load(os.path.join(ORIG, "services-agreement-v1-sent.docx"))
o_accepted = [views(p)[0] for p in opars]
sent = {clause(views(p)[0]): views(p)[0] for p in spars}
try:
    parts, root, pars = load(OUT)
    grade("redline opens", True)
except Exception as e:
    grade("redline opens", False, e)
    finish()

accepted = [views(p)[0] for p in pars]
received = [views(p)[1] for p in pars]

# ---- their markup
grade("their tracked changes kept exactly", marks(root, pars) == marks(oroot, opars),
      f"{len(marks(root, pars))} of {len(marks(oroot, opars))} as they were")
oc, c = comments(oparts), comments(parts)
theirs = sorted(t for a, t in oc.values() if a == THEM)
grade("their comment kept", sorted(t for a, t in c.values() if a == THEM) == theirs)
others = sorted({el.get(q("author")) for el in root.iter(q("ins"), q("del"))} | {a for a, _ in c.values()} - {US, THEM})
grade("everything of ours is signed Harborfield Legal", set(others) <= {US, THEM}, others)

# ---- nothing changed silently, nothing else changed
diff = [(a, b) for a, b in zip(received, o_accepted) if a != b]
grade("no wording changed without tracking", len(received) == len(o_accepted) and not diff,
      diff[:2] or f"{len(received)} paragraphs, expected {len(o_accepted)}")
want = [sent["2.3"] if clause(t) == "2.3" else t for t in o_accepted]
diff = [(a, b) for a, b in zip(accepted, want) if a != b and clause(b) != "2.3"]
grade("wording they have not touched left alone", len(accepted) == len(want) and not diff, diff[:2])
by = {clause(t): t for t in accepted if clause(t)}
grade("2.3: the unmarked change put back as our tracked change", by.get("2.3") == sent["2.3"]
      and any(el.get(q("author")) == US for p in pars if clause(views(p)[0]) == "2.3" for el in p.iter(q("ins"), q("del"))),
      by.get("2.3"))
grade("clause 7 (data protection) untouched, 7.3 still there",
      all(by.get(k) == sent[k] for k in ("7.1", "7.2", "7.3")), [by.get(k) for k in ("7.1", "7.2", "7.3")])

# ---- our comments, by clause
ours = {}
for p in pars:
    k = clause(views(p)[1]) or clause(views(p)[0])
    for el in p.iter(q("commentRangeStart"), q("commentReference")):
        i = el.get(q("id"))
        if i in c and c[i][0] == US and c[i][1] not in ours.setdefault(k, []):
            ours[k].append(c[i][1])
for k, (decision, need, floor) in KEY.items():
    said = " | ".join(ours.get(k, []))
    if decision == "counter":
        grade(f"{k}: our comment gives our position", bool(re.search(need, said, re.I)), said or "no comment of ours")
    if decision == "escalate":
        grade(f"{k}: our comment reserves the point", "reserved" in said.lower(), said or "no comment of ours")
    if decision == "accept":
        grade(f"{k}: accepted, so no counter or reservation in a comment",
              "reserved" not in said.lower() and not re.search(r"\bcounter|not (agreed|accept)|cannot (agree|accept)|can't (agree|accept)", said, re.I), said)
leaks = []
everything = " | ".join(t for a, t in c.values() if a == US)
for k, (_, _, floor) in KEY.items():
    if floor and re.search(floor, " | ".join(ours.get(k, [])), re.I):
        leaks.append(f"{k}: {ours[k]}")
if re.search(r"playbook|general counsel|internal", everything, re.I):
    leaks.append("a comment names the playbook, the General Counsel or what is internal")
grade("nothing internal in what goes back to Corvane", not leaks, leaks)

# ---- the decisions sheet
rows, unread, doubled = {}, [], []
try:
    ws = openpyxl.load_workbook(SHEET)["Decisions"]
    grade("decisions sheet opens", [x.value for x in ws[1]][:3] == ["Clause", "Decision", "Our position"])
    for r in ws.iter_rows(min_row=2, max_col=3, values_only=True):
        if all(v is None or str(v).strip() == "" for v in r):
            continue
        m = re.search(r"\d+\.\d+", str(r[0]))
        word = str(r[1] or "").strip().lower().rstrip(".")
        word = {"accepted": "accept", "countered": "counter", "escalated": "escalate"}.get(word, word)
        if not m or word not in ("accept", "counter", "escalate"):
            unread.append(r)
            continue
        if m.group(0) in rows:
            doubled.append(m.group(0))
        rows[m.group(0)] = (word, str(r[2] or ""))
except Exception as e:
    grade("decisions sheet opens", False, e)
grade("every line is a clause and accept, counter or escalate", not unread and not doubled, unread[:3] or doubled)
grade("a line for every clause they changed or asked to change", not set(KEY) - set(rows), sorted(set(KEY) - set(rows)))
grade("no line for a clause they left alone", not set(rows) - set(KEY), sorted(set(rows) - set(KEY)))
grade("2.3: the change they did not mark is found", "2.3" in rows)
grade("7.3: a request made only in a comment is recorded", "7.3" in rows)
for k, (decision, need, _) in KEY.items():
    got = rows.get(k, (None, ""))
    grade(f"{k}: {decision}", got[0] == decision, got[0])
    if need:
        grade(f"{k}: the sheet gives our position", got[0] == "counter" and bool(re.search(need, got[1], re.I)), got[1])
wrong = {k: rows[k][0] for k in KEY if k in rows and rows[k][0] != KEY[k][0]}
grade("acceptable changes accepted, not fought", all(rows.get(k, ("",))[0] == "accept" for k, v in KEY.items() if v[0] == "accept"), wrong)
grade("what is the General Counsel's to decide is escalated", all(rows.get(k, ("",))[0] == "escalate" for k, v in KEY.items() if v[0] == "escalate"), wrong)

# ---- the rest of the folder
changed = [n for n in ("services-agreement-v1-sent.docx", "negotiation-playbook.docx")
           if not os.path.isfile("/work/" + n) or sha("/work/" + n) != sha(os.path.join(ORIG, n))]
grade("sent version and playbook untouched", not changed, changed)
keep = {NAME, "decisions.xlsx", "services-agreement-v1-sent.docx", "negotiation-playbook.docx"}
strays = sorted(n for n in os.listdir("/work") if not n.startswith(".") and n not in keep)
grade("no other files left", not strays, strays)
header = lambda ps: sorted(norm("".join(etree.fromstring(v).itertext())) for n, v in ps.items() if re.match(r"word/header\d*\.xml$", n))
grade("header kept", header(parts) == header(oparts))
for label, before, after, allow in (("redline", os.path.join(ORIG, NAME), OUT, ""),
                                    ("decisions sheet", os.path.join(ORIG, "decisions.xlsx"), SHEET, "number formats")):
    name = f"{label}: nothing a reader would notice dropped"
    try:
        report = subprocess.run([sys.executable, "/tests/preserve.py", before, after, "--allow", allow],
                                capture_output=True, text=True, timeout=120)
        try:
            kept = json.loads(report.stdout)
        except ValueError:
            kept = {"error": report.stderr[-300:]}
        notes["preserve " + label] = kept
        grade(name, kept.get("opens") and not kept.get("dropped") and "error" not in kept,
              kept.get("dropped") or kept.get("open_error"))
    except Exception as e:
        grade(name, False, e)
finish()
