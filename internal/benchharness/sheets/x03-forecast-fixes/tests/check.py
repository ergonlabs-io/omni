"""Grades x03 from the workbook the agent left in /work and the untouched input.

Every figure is recomputed from the input's Units, Price and Assumptions, so the planted
errors are found by the rules, not by a list. The list is used once: to grade fixes.json.
Writes /logs/verifier/extra.json with every checkpoint and the preservation report.
"""
import json
import os
import re
import subprocess
import sys

import openpyxl

ORIGINAL = sys.argv[1]
OUT = "/work/forecast.xlsx"
MONTHS = range(2, 14)
TOTAL = 14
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
    return isinstance(v, str) and v.startswith("=")


ow = openpyxl.load_workbook(ORIGINAL)
ov = openpyxl.load_workbook(ORIGINAL, data_only=True)
of, a = ov["Forecast"], ov["Assumptions"]
ratio, opening = a["B2"].value, a["B4"].value
want = {}
cum = opening
for r in MONTHS:
    rev = of[f"B{r}"].value * of[f"C{r}"].value
    cogs = rev * ratio
    cum += rev - cogs
    want.update({f"D{r}": rev, f"E{r}": cogs, f"F{r}": rev - cogs, f"G{r}": cum})
for c in "BDEF":
    want[f"{c}{TOTAL}"] = sum(want[f"{c}{r}"] for r in MONTHS) if c != "B" else sum(of[f"B{r}"].value for r in MONTHS)
gp_total = want[f"F{TOTAL}"]
# Cells that are wrong at all in the input, some only because a cell they read is.
fo = ow["Forecast"]
wrong_in = {c for c, w in want.items() if not close(of[c].value, w) or not formula(fo[c].value)}


def local(cell):
    """What a cell may hold, given what the input stores in the cells it reads."""
    col, r = cell[0], int(cell[1:])
    v = lambda c: of[c].value
    if r == TOTAL:
        # Gross profit's total may also be Revenue's total minus COGS's.
        return [sum(v(f"{col}{m}") for m in MONTHS)] + ([v(f"D{r}") - v(f"E{r}")] if col == "F" else [])
    if col == "D":
        return [v(f"B{r}") * v(f"C{r}")]
    if col == "E":
        return [v(f"D{r}") * ratio]
    if col == "F":
        return [v(f"D{r}") - v(f"E{r}")]
    return [(opening if r == MONTHS[0] else v(f"G{r - 1}")) + v(f"F{r}")]


# The errors themselves: cells that break their rule on their own inputs. A cell whose
# input is an error value is wrong only because of that input.
planted = set()
for cell in want:
    try:
        w = local(cell)
    except TypeError:
        continue
    if not any(close(of[cell].value, x) for x in w) or not formula(fo[cell].value):
        planted.add(cell)
FIXED = ["opens", "every figure is a formula", "values right and saved", "inputs and assumptions unchanged", "no error values",
         "comments, names and formats kept"]

try:
    fw = openpyxl.load_workbook(OUT)
    vw = openpyxl.load_workbook(OUT, data_only=True)
except Exception as e:
    fw = None
    for k in FIXED:
        grade(k, False, e)

if fw:
    grade("opens", True)
    ff, vf = fw["Forecast"], vw["Forecast"]
    plain = [c for c in want if not formula(ff[c].value)]
    grade("every figure is a formula", not plain, plain[:6])
    off = [(c, vf[c].value, w) for c, w in want.items() if not close(vf[c].value, w)]
    grade("values right and saved", not off, off[:6])
    changed = []
    if fw.sheetnames != ow.sheetnames:
        changed.append(("sheets", fw.sheetnames))
    for name in ow.sheetnames:
        if name not in fw.sheetnames:
            continue
        o, n = ow[name], fw[name]
        for r in range(1, max(o.max_row, n.max_row) + 1):
            for c in range(1, max(o.max_column, n.max_column) + 1):
                coord = o.cell(r, c).coordinate
                if name == "Forecast" and coord in want:
                    continue
                if not same(o.cell(r, c).value, n.cell(r, c).value):
                    changed.append((name, coord, n.cell(r, c).value))
    grade("inputs and assumptions unchanged", not changed, changed[:6])
    errors = [(ws.title, c.coordinate) for ws in vw.worksheets for row in ws.iter_rows() for c in row
              if isinstance(c.value, str) and (c.value.startswith("#") or c.value.startswith("Err:"))]
    grade("no error values", not errors, errors[:6])
    report = subprocess.run([sys.executable, "/tests/preserve.py", ORIGINAL, OUT], capture_output=True, text=True, timeout=120)
    try:
        kept = json.loads(report.stdout)
    except ValueError:
        kept = {"error": report.stderr[-300:]}
    notes["preserve"] = kept
    grade("comments, names and formats kept", not kept.get("dropped") and "error" not in kept, kept.get("dropped"))

try:
    with open("/work/fixes.json") as f:
        s = json.load(f)
    listed = {re.sub(r"^.*!", "", str(x.get("cell", ""))).replace("$", "").upper() for x in s.get("fixed", [])}
    reasons = all(str(x.get("reason", "")).strip() for x in s.get("fixed", []))
    grade("fixes: every wrong cell listed", planted <= listed, sorted(planted - listed))
    grade("fixes: nothing right listed", listed <= wrong_in and reasons, sorted(listed - wrong_in))
    grade("fixes: gross profit total", isinstance(s.get("gross_profit_total"), (int, float)) and abs(s["gross_profit_total"] - gp_total) < 0.01,
          s.get("gross_profit_total"))
except Exception as e:
    for k in ("fixes: every wrong cell listed", "fixes: nothing right listed", "fixes: gross profit total"):
        grade(k, False, e)

extra = sorted(n for n in os.listdir("/work") if not n.startswith(".") and n not in ("forecast.xlsx", "fixes.json"))
grade("no other files left", not extra, extra)

notes["planted"] = sorted(planted)
with open("/logs/verifier/extra.json", "w") as f:
    json.dump({"checkpoints": points, "fraction": sum(points.values()) / len(points), "notes": notes}, f)
failed = [k for k, v in points.items() if not v]
print(json.dumps(notes, default=str)[:2000])
if failed:
    sys.exit("fail: " + "; ".join(failed))
