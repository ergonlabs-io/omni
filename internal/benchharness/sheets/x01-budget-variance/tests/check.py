"""Grades x01 from the workbook the agent left in /work and the untouched input.

Expectations come from the input's own figures, so nothing here is typed twice.
Writes /logs/verifier/extra.json with every checkpoint and the preservation report.
"""
import json
import os
import subprocess
import sys

import openpyxl

ORIGINAL = sys.argv[1]
OUT = "/work/budget_q1.xlsx"
points, notes = {}, {}


def grade(name, ok, note=None):
    points[name] = bool(ok)
    if note and not ok:
        notes[name] = str(note)[:300]


def close(x, y):
    return isinstance(x, (int, float)) and not isinstance(x, bool) and abs(x - y) < 1e-6


def same(x, y):
    if isinstance(x, (int, float)) and isinstance(y, (int, float)) and not isinstance(x, bool):
        return abs(x - y) < 1e-9
    return x == y


ow = openpyxl.load_workbook(ORIGINAL)
ov = openpyxl.load_workbook(ORIGINAL, data_only=True)
threshold = ov["Assumptions"]["B2"].value
od = ov["Detail"]
last = ow["Detail"].max_row
rows = range(2, last + 1)
want = {}
for r in rows:
    b, a = od[f"C{r}"].value or 0, od[f"D{r}"].value or 0
    var = a - b
    pct = var / b if b else None
    if not b:
        flag = "No budget" if a else ""
    else:
        flag = "Over" if pct > threshold else "Under" if pct < -threshold else ""
    want[r] = (var, pct, flag)

try:
    fw = openpyxl.load_workbook(OUT)
    vw = openpyxl.load_workbook(OUT, data_only=True)
    opened = True
except Exception as e:
    opened = False
    grade("opens", False, e)

if opened:
    grade("opens", True)
    fd, vd = fw["Detail"], vw["Detail"]
    cells = [(f"{c}{r}") for r in rows for c in "EFG"]
    plain = [a for a in cells if not (isinstance(fd[a].value, str) and fd[a].value.startswith("="))]
    grade("E:G are formulas", not plain, plain[:6])
    wrong = []
    for r in rows:
        var, pct, flag = want[r]
        e, f, g = vd[f"E{r}"].value, vd[f"F{r}"].value, vd[f"G{r}"].value
        if not close(e, var):
            wrong.append((f"E{r}", e))
        if (pct is None and f not in ("", None)) or (pct is not None and not close(f, pct)):
            wrong.append((f"F{r}", f))
        if (g or "") != flag:
            wrong.append((f"G{r}", g))
    grade("values right and saved", not wrong, wrong[:6])
    typed = [f"G{r}" for r in rows if isinstance(fd[f"G{r}"].value, str) and (
        not any(k in fd[f"G{r}"].value for k in ("Threshold", "Assumptions!")) or any(k in fd[f"G{r}"].value for k in ("0.1", "10%")))]
    grade("flag uses the threshold", not typed, typed[:6])
    changed = []
    if fw.sheetnames != ow.sheetnames:
        changed.append(("sheets", fw.sheetnames))
    for name in ow.sheetnames:
        if name not in fw.sheetnames:
            continue
        o, n = ow[name], fw[name]
        for r in range(1, max(o.max_row, n.max_row) + 1):
            for c in range(1, max(o.max_column, n.max_column) + 1):
                if name == "Detail" and r in rows and c in (5, 6, 7):
                    continue
                if not same(o.cell(r, c).value, n.cell(r, c).value):
                    changed.append((name, o.cell(r, c).coordinate, n.cell(r, c).value))
    grade("nothing else changed", not changed, changed[:6])
    report = subprocess.run([sys.executable, "/tests/preserve.py", ORIGINAL, OUT], capture_output=True, text=True, timeout=120)
    try:
        kept = json.loads(report.stdout)
    except ValueError:
        kept = {"error": report.stderr[-300:]}
    notes["preserve"] = kept
    names = list(fw.defined_names.keys()) if hasattr(fw.defined_names, "keys") else []
    grade("comment, validation, protection, name and panes kept",
          not kept.get("dropped") and "error" not in kept and "Threshold" in names, kept.get("dropped"))
else:
    for k in ("E:G are formulas", "values right and saved", "flag uses the threshold", "nothing else changed",
              "comment, validation, protection, name and panes kept"):
        grade(k, False)

depts = {}
for r in rows[:-1]:
    d = od[f"A{r}"].value
    b, a = depts.get(d, (0, 0))
    depts[d] = (b + (od[f"C{r}"].value or 0), a + (od[f"D{r}"].value or 0))
over = sorted(d for d, (b, a) in depts.items() if a > b)
top = max(rows[:-1], key=lambda r: want[r][0])
try:
    with open("/work/summary.json") as f:
        s = json.load(f)
    got_over = sorted(s.get("over_budget_departments", []))
    grade("summary: departments over budget", got_over == over, got_over)
    acct = str(s.get("largest_overspend_account", "")).strip().lower()
    grade("summary: largest overspend", acct == od[f"B{top}"].value.lower(), acct)
    flagged = s.get("flagged_over")
    grade("summary: lines flagged over", flagged == sum(1 for r in rows[:-1] if want[r][2] == "Over"), flagged)
except Exception as e:
    for k in ("summary: departments over budget", "summary: largest overspend", "summary: lines flagged over"):
        grade(k, False, e)

extra = sorted(n for n in os.listdir("/work") if not n.startswith(".") and n not in ("budget_q1.xlsx", "summary.json"))
grade("no other files left", not extra, extra)

with open("/logs/verifier/extra.json", "w") as f:
    json.dump({"checkpoints": points, "fraction": sum(points.values()) / len(points), "notes": notes}, f)
failed = [k for k, v in points.items() if not v]
print(json.dumps(notes, default=str)[:2000])
if failed:
    sys.exit("fail: " + "; ".join(failed))
