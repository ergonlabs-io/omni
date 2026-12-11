"""Grades x06 from the workbook the agent left in /work and the untouched input.

Expectations come from the input's own figures, thresholds and minimum amount, so nothing here is typed twice.
Writes /logs/verifier/extra.json with every checkpoint and the preservation report.
"""
import json
import os
import subprocess
import sys

import openpyxl

ORIGINAL = sys.argv[1]
OUT = "/work/budget_q2.xlsx"
# Figures a flag formula would hold if it typed the thresholds or the minimum amount in.
TYPED = ("0.125", ".125", "0.25", ".25", "0.0625", ".0625", "12.5%", "25%", "6.25%", "500")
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


def formula(v):
    """The formula's text, or None when the cell holds no formula."""
    if isinstance(v, str) and v.startswith("="):
        return v
    text = getattr(v, "text", None)  # an array formula
    return text if isinstance(text, str) else None


def empty(v):
    return v is None or v == ""


ow = openpyxl.load_workbook(ORIGINAL)
ov = openpyxl.load_workbook(ORIGINAL, data_only=True)
oa = ov["Assumptions"]
thresholds = {oa[f"A{r}"].value: oa[f"B{r}"].value for r in range(2, 7)}
floor = oa["B8"].value
od = ov["Detail"]
last = ow["Detail"].max_row
rows = range(2, last + 1)
kind, dept, want = {}, {}, {}
for r in rows:
    a, b = od[f"A{r}"].value, od[f"B{r}"].value
    kind[r] = "company" if a == "Total" else "department" if b == "Total" else "line"
    dept[r] = a
    budget, actual = od[f"C{r}"].value or 0, od[f"D{r}"].value or 0
    var = actual - budget
    pct = var / budget if budget else None
    if not budget:
        flag = "No budget" if actual else ""
    else:
        t = thresholds["Company" if kind[r] == "company" else a]
        flag = ("Over" if pct > t else "Under" if pct < -t else "") if abs(var) >= floor else ""
    want[r] = (var, pct, flag)
lines = [r for r in rows if kind[r] == "line"]
FIXED = ["opens", "E:G are formulas", "values right and saved", "flags read Assumptions", "nothing else changed",
         "comment, validation, protection, names and panes kept", "chart on Summary kept"]

try:
    fw = openpyxl.load_workbook(OUT)
    vw = openpyxl.load_workbook(OUT, data_only=True)
except Exception as e:
    fw = None
    for k in FIXED:
        grade(k, False, e)

if fw:
    grade("opens", True)
    fd, vd = fw["Detail"], vw["Detail"]
    plain = [f"{c}{r}" for r in rows for c in "EFG" if not formula(fd[f"{c}{r}"].value)]
    grade("E:G are formulas", not plain, plain[:6])
    wrong = []
    for r in rows:
        var, pct, flag = want[r]
        e, f, g = (vd[f"{c}{r}"].value for c in "EFG")
        if not close(e, var):
            wrong.append((f"E{r}", e))
        if (pct is None and not empty(f)) or (pct is not None and not close(f, pct)):
            wrong.append((f"F{r}", f))
        if (g or "") != flag:
            wrong.append((f"G{r}", g))
    grade("values right and saved", not wrong, wrong[:6])
    blind = []
    for r in rows:
        text = (formula(fd[f"G{r}"].value) or "").upper().replace("'", "")
        reads_threshold = "THRESHOLDS" in text or "ASSUMPTIONS!" in text
        reads_floor = "MINAMOUNT" in text or "ASSUMPTIONS!" in text
        if text and not (reads_threshold and reads_floor and not any(k in text for k in TYPED)):
            blind.append((f"G{r}", fd[f"G{r}"].value))
    grade("flags read Assumptions", not blind, blind[:4])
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
    dropped = dict(kept.get("dropped") or {})
    chart_kept = "error" not in kept and "charts" not in dropped
    if not chart_kept:
        for k in ("formulas", "number formats"):  # a chart's series and axes hold these too
            dropped.pop(k, None)
    dropped.pop("charts", None)
    names = list(fw.defined_names.keys()) if hasattr(fw.defined_names, "keys") else []
    grade("comment, validation, protection, names and panes kept",
          not dropped and "error" not in kept and "Thresholds" in names and "MinAmount" in names, (dropped, names))
    grade("chart on Summary kept", chart_kept, kept.get("dropped"))

over = sum(1 for r in lines if want[r][2] == "Over")
under = sum(1 for r in lines if want[r][2] == "Under")
none = sum(1 for r in lines if want[r][2] == "No budget")
flagged = sorted(dept[r] for r in rows if kind[r] == "department" and want[r][2])
top = max(lines, key=lambda r: want[r][0])
SUMMARY = ["summary: flagged_over", "summary: flagged_under", "summary: no_budget", "summary: departments_flagged",
           "summary: largest_overspend_account"]
try:
    with open("/work/summary.json") as f:
        s = json.load(f)
    for key, n in (("flagged_over", over), ("flagged_under", under), ("no_budget", none)):
        got = s.get(key)
        grade(f"summary: {key}", isinstance(got, (int, float)) and not isinstance(got, bool) and got == n, got)
    got = s.get("departments_flagged")
    grade("summary: departments_flagged",
          isinstance(got, list) and sorted(str(x).strip() for x in got) == flagged, got)
    acct = str(s.get("largest_overspend_account", "")).strip().lower()
    grade("summary: largest_overspend_account", acct == od[f"B{top}"].value.lower(), acct)
except Exception as e:
    for k in SUMMARY:
        grade(k, False, e)

extra = sorted(n for n in os.listdir("/work") if not n.startswith(".") and n not in ("budget_q2.xlsx", "summary.json"))
grade("no other files left", not extra, extra)

with open("/logs/verifier/extra.json", "w") as f:
    json.dump({"checkpoints": points, "fraction": sum(points.values()) / len(points), "notes": notes}, f, default=str)
failed = [k for k, v in points.items() if not v]
print(json.dumps(notes, default=str)[:2000])
if failed:
    sys.exit("fail: " + "; ".join(failed))
