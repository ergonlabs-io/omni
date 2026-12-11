"""Grades g01 (ledger review) from what the agent left in /work and the untouched input.

Every expected figure is worked out here from the original Entries and Accounts, in whole cents.
Writes /logs/verifier/extra.json with every checkpoint and the preservation report.
"""
import datetime as dt
import hashlib
import json
import os
import subprocess
import sys
from collections import defaultdict

import openpyxl

ORIG = os.path.join(sys.argv[1], "gl_h1.xlsx")
OUT = "/work/gl_h1.xlsx"
MONTHS = [f"2027-{m:02d}" for m in range(1, 7)]
points, notes = {}, {}


def grade(name, ok, note=None):
    points[name] = bool(ok)
    if note is not None and not ok:
        notes[name] = str(note)[:400]


def num(x):
    return isinstance(x, (int, float)) and not isinstance(x, bool)


def near(x, y, tol=0.005):
    return num(x) and abs(x - y) <= tol


def cents(x):
    return round((x or 0) * 100)


def entries_hash(path):
    wb = openpyxl.load_workbook(path, read_only=True)
    h = hashlib.sha256()
    for name in ("Entries", "Accounts", "Centres"):
        for row in wb[name].iter_rows(values_only=True):
            h.update(repr(row).encode())
    wb.close()
    return h.hexdigest()


def month_label(v):
    if isinstance(v, (dt.date, dt.datetime)):
        return v.strftime("%Y-%m")
    return str(v or "").strip()


ro = openpyxl.load_workbook(ORIG, read_only=True)
types = {a: t for a, _, t in ro["Accounts"].iter_rows(min_row=2, values_only=True)}
grid, bal, lines, n = defaultdict(int), defaultdict(int), defaultdict(list), 0
for day, j, acct, centre, _, deb, cre, _ in ro["Entries"].iter_rows(min_row=2, values_only=True):
    n += 1
    bal[j] += cents(deb) - cents(cre)
    lines[j].append((day.date().isoformat(), acct, centre or "", cents(deb), cents(cre)))
    if types[acct] == "Expense":
        grid[(centre or "Unassigned", day.strftime("%Y-%m"))] += cents(deb) - cents(cre)
ro.close()
centres = sorted({c for c, _ in grid if c != "Unassigned"}) + ["Unassigned"]
unbalanced = {j: b for j, b in bal.items() if b}
groups = defaultdict(list)
for j in lines:
    groups[tuple(sorted(lines[j]))].append(j)
pairs = sorted(tuple(sorted(g)) for g in groups.values() if len(g) > 1)
total = sum(grid.values())

try:
    fw = openpyxl.load_workbook(OUT)
except Exception as e:
    fw = None
    for k in ("sheets", "summary: layout", "summary: amounts", "summary: nothing else", "other sheets unchanged", "preserve"):
        grade(k, False, e)

if fw:
    grade("sheets", fw.sheetnames == ["Entries", "Accounts", "Centres", "Summary"], fw.sheetnames)
    if "Summary" not in fw.sheetnames:
        for k in ("summary: layout", "summary: amounts", "summary: nothing else"):
            grade(k, False, "no Summary sheet")
    else:
        vw = openpyxl.load_workbook(OUT, data_only=True)
        s = vw["Summary"]
        head = [month_label(s.cell(1, c).value) for c in range(2, 9)]
        labels = [str(s.cell(r, 1).value or "").strip() for r in range(2, len(centres) + 3)]
        grade("summary: layout", head == MONTHS + ["Total"] and labels == centres + ["Total"], (head, labels))
        off = []
        for i, c in enumerate(centres + ["Total"]):
            r = i + 2
            for k, m in enumerate(MONTHS + ["Total"]):
                if c == "Total" and m == "Total":
                    want = total
                elif c == "Total":
                    want = sum(grid[(x, m)] for x in centres)
                elif m == "Total":
                    want = sum(grid[(c, x)] for x in MONTHS)
                else:
                    want = grid[(c, m)]
                got = s.cell(r, k + 2).value
                if not near(got, want / 100):
                    off.append((s.cell(r, k + 2).coordinate, got, want / 100))
        grade("summary: amounts", not off, off[:6])
        stray = [c.coordinate for row in s.iter_rows() for c in row
                 if c.value not in (None, "") and (c.row > len(centres) + 2 or c.column > 8)]
        grade("summary: nothing else", not stray, stray[:6])
    grade("other sheets unchanged", entries_hash(OUT) == entries_hash(ORIG))
    report = subprocess.run([sys.executable, "/tests/preserve.py", ORIG, OUT], capture_output=True, text=True, timeout=180)
    try:
        kept = json.loads(report.stdout)
    except ValueError:
        kept = {"error": report.stderr[-300:]}
    notes["preserve"] = kept
    grade("preserve", "error" not in kept and kept.get("opens") and not kept.get("dropped") and not kept.get("lost_parts")
          and (kept.get("empty_values") or [0, 0])[1] == 0, kept)

try:
    with open("/work/review.json") as f:
        js = json.load(f)
    if not isinstance(js, dict):
        raise ValueError("not an object")
except Exception as e:
    js = {"error": str(e)[:200]}
grade("json: lines", js.get("lines") == n, js.get("lines"))
ub = js.get("unbalanced_journals")
grade("json: unbalanced journals", isinstance(ub, dict) and set(ub) == set(unbalanced)
      and all(near(ub[j], unbalanced[j] / 100) for j in unbalanced), (ub, {j: b / 100 for j, b in unbalanced.items()}))
dp = js.get("duplicate_journals")
grade("json: duplicate journals", isinstance(dp, list) and all(isinstance(p, list) and len(p) == 2 for p in dp)
      and sorted(tuple(sorted(map(str, p))) for p in dp) == pairs, (dp, pairs))
grade("json: expense total", near(js.get("expense_total"), total / 100, 0.01), (js.get("expense_total"), total / 100))
extra = sorted(x for x in os.listdir("/work") if not x.startswith(".") and x not in ("gl_h1.xlsx", "review.json"))
grade("no other files left", not extra, extra)

with open("/logs/verifier/extra.json", "w") as f:
    json.dump({"checkpoints": points, "fraction": sum(points.values()) / len(points), "notes": notes}, f, default=str)
failed = [k for k, v in points.items() if not v]
print(json.dumps(notes, default=str)[:3000])
if failed:
    sys.exit("fail: " + "; ".join(failed))
