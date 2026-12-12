"""Grades pm03 (customer feedback synthesis) from what the agent left in /work.

tests/truth.json, made with the fixtures and never in the agent's image, says for every piece of
feedback its theme, its customer, its words, which pieces repeat each other and which are our own
test entries. A theme's count may be one off, since sorting 150 comments by reading is a judgment
at the edges, but the total must be exactly 150: the repeats and the test entries are not a
judgment. A quote must be the words of the item it names, by the customer it names, under that
item's theme (the last two are judged on the quotes that are somebody's words). Writes /logs/verifier/extra.json with every checkpoint.
"""
import hashlib
import json
import os
import re
import sys

import docx
import openpyxl

ORIG = sys.argv[1]
WORK = "/work"
BOOK = os.path.join(WORK, "feedback-summary.xlsx")
NOTE = os.path.join(WORK, "summary.docx")
points, notes, reported = {}, {}, {}

with open("/tests/truth.json", encoding="utf-8") as f:
    TRUTH = json.load(f)
ITEMS = {k.lower(): v for k, v in TRUTH["items"].items()}
REAL = {v["group"]: v for v in ITEMS.values() if not v["test"]}
THEMES = TRUTH["themes"]
WANT = {th: sum(1 for v in REAL.values() if v["theme"] == th) for th in THEMES}
WANT_BIZ = {th: sum(1 for v in REAL.values() if v["theme"] == th and TRUTH["plans"][v["customer"]] == "Business") for th in THEMES}


def grade(name, ok, note=None):
    points[name] = bool(ok)
    if note is not None and not ok:
        notes[name] = str(note)[:400]


def sha(path):
    with open(path, "rb") as f:
        return hashlib.sha256(f.read()).hexdigest()


def files(root):
    out = {}
    for d, _, names in os.walk(root):
        for n in names:
            p = os.path.join(d, n)
            out[os.path.relpath(p, root)] = sha(p)
    return out


def key(s):
    """A theme or customer name however it is typed: case, "&" for "and", stray spaces."""
    return re.sub(r"\s+", " ", str(s or "").replace("&", " and ").casefold()).strip()


def words(s):
    """Text for comparing quotes: straight quotes, one space, no case. Nothing else is forgiven."""
    s = str(s or "")
    for a, b in (("‘", "'"), ("’", "'"), ("“", '"'), ("”", '"'), (" ", " "), ("…", "...")):
        s = s.replace(a, b)
    return re.sub(r"\s+", " ", s).casefold().strip()


def bare(q):
    """A quote without the marks or the dots a person puts round it."""
    q = words(q).strip('"').strip("'").strip()
    return q.strip(".").strip() if q.endswith("...") or q.startswith("...") else q


def whole(v):
    if isinstance(v, bool):
        return None
    if isinstance(v, (int, float)) and float(v).is_integer():
        return int(v)
    if isinstance(v, str) and re.fullmatch(r"\d+", v.strip()):
        return int(v.strip())
    return None


def table(ws):
    rows = [[c for c in r] for r in ws.iter_rows(values_only=True) if any(c not in (None, "") for c in r)]
    if not rows:
        return [], []
    head = [key(c) for c in rows[0]]
    return head, [dict(zip(head, r)) for r in rows[1:]]


T_NAMES = ["themes: the seven themes, once each", "themes: 150 pieces in all (repeats and test entries out)",
           "themes: count per theme", "themes: Business count per theme"]
Q_NAMES = ["quotes: two per theme, two customers", "quotes: word for word", "quotes: the customer who said it",
           "quotes: under the theme it is about"]
try:
    wb = openpyxl.load_workbook(BOOK, data_only=True)
    sheets = {key(n): wb[n] for n in wb.sheetnames}
    grade("summary workbook: Themes and Quotes sheets", "themes" in sheets and "quotes" in sheets, wb.sheetnames)
except Exception as e:
    sheets = {}
    grade("summary workbook: Themes and Quotes sheets", False, e)

try:
    head, rows = table(sheets["themes"])
    got = {}
    for r in rows:
        got.setdefault(key(r.get("theme")), []).append(r)
    want_keys = sorted(key(t) for t in THEMES)
    grade(T_NAMES[0], head[:3] == ["theme", "items", "business_items"] and sorted(got) == want_keys
          and all(len(v) == 1 for v in got.values()), (head, sorted(got)))
    n = {t: whole(got[key(t)][0].get("items")) if key(t) in got else None for t in THEMES}
    b = {t: whole(got[key(t)][0].get("business_items")) if key(t) in got else None for t in THEMES}
    reported["items"] = n
    grade(T_NAMES[1], all(v is not None for v in n.values()) and sum(n.values()) == sum(WANT.values()), n)
    off = {t: (n[t], WANT[t]) for t in THEMES if n[t] is None or abs(n[t] - WANT[t]) > 1}
    grade(T_NAMES[2], not off, off)
    off = {t: (b[t], WANT_BIZ[t]) for t in THEMES if b[t] is None or abs(b[t] - WANT_BIZ[t]) > 1}
    grade(T_NAMES[3], not off, off)
except Exception as e:
    for k in T_NAMES:
        if k not in points:
            grade(k, False, repr(e))

try:
    head, rows = table(sheets["quotes"])
    named = [t for t in THEMES if t != "Other"]
    per, loose, wrong_who, wrong_theme = {key(t): [] for t in named}, [], [], []
    for r in rows:
        th, item, who, quote = key(r.get("theme")), str(r.get("item") or "").strip().lower(), key(r.get("customer")), bare(r.get("quote"))
        item = re.sub(r"\.eml$", "", item)
        src = ITEMS.get(item)
        if th in per:
            per[th].append((src["group"] if src else item, who))
        if src is None or src["test"] or len(quote) < 20 or quote not in words(src["text"]):
            loose.append((item, quote[:80]))
            continue
        if who != key(src["customer"]):
            wrong_who.append((item, who))
        if th != key(src["theme"]):
            wrong_theme.append((item, th))
    short = {t: v for t, v in per.items() if len(v) != 2 or len({g for g, _ in v}) != 2 or len({w for _, w in v}) != 2}
    grade(Q_NAMES[0], head[:4] == ["theme", "item", "customer", "quote"] and not short and len(rows) == 2 * len(named), (head, short))
    grade(Q_NAMES[1], rows and not loose, loose)
    grade(Q_NAMES[2], rows and not wrong_who, wrong_who)
    grade(Q_NAMES[3], rows and not wrong_theme, wrong_theme)
except Exception as e:
    for k in Q_NAMES:
        if k not in points:
            grade(k, False, repr(e))

S_NAMES = ["note: 150 words at most", "note: the three biggest themes in order, with counts", "note: no quote that nobody said"]
try:
    d = docx.Document(NOTE)
    W = "{http://schemas.openxmlformats.org/wordprocessingml/2006/main}"
    text = "\n".join("".join(t.text or "" for t in p.iter(W + "t")) for p in d.element.body.iter(W + "p"))
    flat = words(text)
    count = len(re.findall(r"[A-Za-z0-9][A-Za-z0-9'%-]*", text))
    grade(S_NAMES[0], 15 <= count <= 150, count)
    top = sorted(THEMES, key=lambda t: -WANT[t])[:3]
    at = [flat.find(key(t)) for t in top]
    nums = {int(x) for x in re.findall(r"\b\d+\b", flat)}
    grade(S_NAMES[1], all(a >= 0 for a in at) and at == sorted(at) and all(nums & {WANT[t] - 1, WANT[t], WANT[t] + 1} for t in top),
          (dict(zip(top, at)), sorted(nums)))
    corpus = [words(v["text"]) for v in ITEMS.values()]
    made_up = [q for q in re.findall(r'"([^"]{25,})"', flat) if not any(bare(q) in c for c in corpus)]
    grade(S_NAMES[2], not made_up, made_up)
except Exception as e:
    for k in S_NAMES:
        if k not in points:
            grade(k, False, repr(e))

# The original folder is the task's environment folder, so it also holds the Dockerfile.
before, after = {n: h for n, h in files(ORIG).items() if n != "Dockerfile"}, files(WORK)
changed = sorted(n for n, h in before.items() if after.get(n) != h)
grade("inputs untouched", not changed, changed)
keep = set(before) | {"feedback-summary.xlsx", "summary.docx"}
extra = sorted(n for n in after if n not in keep and not any(part.startswith(".") for part in n.split(os.sep)))
grade("no other files left", not extra, extra)

with open("/logs/verifier/extra.json", "w") as f:
    json.dump({"checkpoints": points, "fraction": sum(points.values()) / len(points), "notes": notes, "reported": reported}, f, default=str)
failed = [k for k, v in points.items() if not v]
print(json.dumps({"checkpoints": points, "notes": notes, "reported": reported}, default=str)[:4000])
if failed:
    sys.exit("fail: " + "; ".join(failed))
