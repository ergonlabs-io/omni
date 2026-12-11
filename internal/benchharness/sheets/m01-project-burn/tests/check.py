"""Grades m01 (project burn, five messages) from the final state in /work and the untouched inputs.

The expected Burn rows and the three status figures are worked out here from the two timesheets (the later file
winning where both have a line), the Rates sheet and the instruction's final rule: Priya Raman at 950 from week 5.
Writes /logs/verifier/extra.json with every checkpoint and the preservation reports.
"""
import csv
import hashlib
import json
import os
import re
import subprocess
import sys

import docx
import openpyxl

ORIG = sys.argv[1]
OUT = "/work/project.xlsx"
points, notes = {}, {}


def grade(name, ok, note=None):
    points[name] = bool(ok)
    if note is not None and not ok:
        notes[name] = str(note)[:400]


def num(x):
    return isinstance(x, (int, float)) and not isinstance(x, bool)


def near(x, y, tol=0.005):
    return num(x) and abs(x - y) <= tol


def same(x, y):
    if num(x) and num(y):
        return abs(x - y) < 1e-9
    return x == y


def formula(v):
    if isinstance(v, str) and v.startswith("="):
        return v
    text = getattr(v, "text", None)
    return text if isinstance(text, str) else None


def sha(path):
    with open(path, "rb") as f:
        return hashlib.sha256(f.read()).hexdigest()


def preserve(before, after):
    report = subprocess.run([sys.executable, "/tests/preserve.py", before, after], capture_output=True, text=True, timeout=120)
    try:
        return json.loads(report.stdout)
    except ValueError:
        return {"error": report.stderr[-300:]}


merged = {}
for name in ("timesheets_w1-4.csv", "timesheets_w3-6.csv"):
    for r in csv.DictReader(open(os.path.join(ORIG, name))):
        merged[(r["person"], int(r["week"]), r["work_package"])] = float(r["days"])
ow = openpyxl.load_workbook(os.path.join(ORIG, "project.xlsx"))
rate = {p: r for p, _, r in ow["Rates"].iter_rows(min_row=2, values_only=True)}
budget = {wp: c for wp, _, c in ow["Budget"].iter_rows(min_row=2, values_only=True)}
want = {}
for (person, week, wp), days in merged.items():
    day_rate = 950 if person == "Priya Raman" and week >= 5 else rate[person]
    want[(person, week)] = (days, day_rate, days * day_rate, wp)
cost_wp = {}
for days, r, c, wp in want.values():
    cost_wp[wp] = cost_wp.get(wp, 0) + c
spent = sum(cost_wp.values())
figures = {"spent": spent, "remaining": sum(budget.values()) - spent,
           "forecast_overrun": sum(max(0, cost_wp[wp] - budget[wp]) for wp in budget)}
notes["figures"] = figures

try:
    fw = openpyxl.load_workbook(OUT)
    vw = openpyxl.load_workbook(OUT, data_only=True)
except Exception as e:
    fw = None
    for k in ("burn: one row per person and week", "burn: days", "burn: rates", "burn: cost", "burn: total",
              "rates, budget and sheets unchanged", "workbook preserve"):
        grade(k, False, e)

if fw:
    b, fb = vw["Burn"], fw["Burn"]
    rows, total_row, seen_twice = {}, None, []
    for r in range(2, b.max_row + 1):
        a = b.cell(r, 1).value
        if str(a or "").strip().lower() == "total":
            total_row = r
            break
        if a in (None, ""):
            continue
        week = b.cell(r, 2).value
        key = (str(a).strip(), int(week) if num(week) and float(week).is_integer() else week)
        if key in rows:
            seen_twice.append(key)
        rows[key] = (r, b.cell(r, 4).value, b.cell(r, 5).value, b.cell(r, 6).value)
    grade("burn: one row per person and week", set(rows) == set(want) and not seen_twice,
          (sorted(set(want) - set(rows)), sorted(set(rows) - set(want), key=str), seen_twice))
    grade("burn: days", all(k in rows and near(rows[k][1], want[k][0], 1e-9) for k in want),
          [(k, rows[k][1], want[k][0]) for k in want if k in rows and not near(rows[k][1], want[k][0], 1e-9)][:6])
    grade("burn: rates", all(k in rows and near(rows[k][2], want[k][1]) for k in want),
          [(k, rows[k][2], want[k][1]) for k in want if k in rows and not near(rows[k][2], want[k][1])][:6])
    grade("burn: cost", all(k in rows and near(rows[k][3], want[k][2]) for k in want),
          [(k, rows[k][3], want[k][2]) for k in want if k in rows and not near(rows[k][3], want[k][2])][:6])
    if total_row:
        tf = formula(fb.cell(total_row, 6).value)
        spans = re.findall(r"\$?F\$?(\d+):\$?F\$?(\d+)", (tf or "").upper())
        covers = not tf or any(int(lo) <= 2 and int(hi) >= total_row - 1 for lo, hi in spans)
        tv = b.cell(total_row, 6).value
        below = [r for r in range(total_row + 1, fb.max_row + 1)
                 if any(fb.cell(r, c).value not in (None, "") for c in range(1, fb.max_column + 1))]
        grade("burn: total", covers and near(tv, spent) and not below, (total_row, tf, tv, spent, below))
    else:
        grade("burn: total", False, "no Total row")
    changed = []
    if fw.sheetnames != ow.sheetnames:
        changed.append(("sheets", fw.sheetnames))
    for name in ("Rates", "Budget"):
        o, n = ow[name], fw[name] if name in fw.sheetnames else None
        if n is None:
            continue
        for r in range(1, max(o.max_row, n.max_row) + 1):
            for c in range(1, max(o.max_column, n.max_column) + 1):
                if not same(o.cell(r, c).value, n.cell(r, c).value):
                    changed.append((name, o.cell(r, c).coordinate, n.cell(r, c).value))
    if [fb.cell(1, c).value for c in range(1, 7)] != [ow["Burn"].cell(1, c).value for c in range(1, 7)]:
        changed.append(("Burn", "header"))
    grade("rates, budget and sheets unchanged", not changed, changed[:6])
    kept = preserve(os.path.join(ORIG, "project.xlsx"), OUT)
    notes["workbook preserve"] = kept
    grade("workbook preserve", "error" not in kept and kept.get("opens") and not kept.get("dropped")
          and not kept.get("lost_parts") and (kept.get("empty_values") or [0, 0])[1] == 0, kept)

STATUS, TEMPLATE = "/work/status.docx", os.path.join(ORIG, "status_template.docx")
try:
    sd, td = docx.Document(STATUS), docx.Document(TEMPLATE)
    text = "\n".join(p.text for p in sd.paragraphs)
    missing = []
    for label, key in (("Spent to date", "spent"), ("Remaining budget", "remaining"), ("Forecast overrun", "forecast_overrun")):
        line = next((p.text for p in sd.paragraphs if p.text.strip().startswith(label)), "")
        if f"{figures[key]:,.2f}" not in line:
            missing.append((label, line, f"{figures[key]:,.2f}"))
    grade("status: the three figures", not missing, missing)
    grade("status: no placeholder left", "{{" not in text and all("{{" not in c.text for t in sd.tables for row in t.rows
                                                                   for c in row.cells), text[:300])
    kept = preserve(TEMPLATE, STATUS)
    notes["status preserve"] = kept
    grade("status: layout kept", "error" not in kept and kept.get("opens") and not kept.get("dropped")
          and not kept.get("lost_parts") and len(sd.paragraphs) == len(td.paragraphs)
          and [p.style.name for p in sd.paragraphs] == [p.style.name for p in td.paragraphs], kept)
except Exception as e:
    for k in ("status: the three figures", "status: no placeholder left", "status: layout kept"):
        grade(k, False, e)

grade("inputs byte-identical", all(os.path.exists("/work/" + n) and sha("/work/" + n) == sha(os.path.join(ORIG, n))
                                   for n in ("timesheets_w1-4.csv", "timesheets_w3-6.csv", "status_template.docx")))
keep = {"project.xlsx", "status.docx", "status_template.docx", "timesheets_w1-4.csv", "timesheets_w3-6.csv"}
extra = sorted(n for n in os.listdir("/work") if not n.startswith(".") and n not in keep)
grade("no other files left", not extra, extra)

with open("/logs/verifier/extra.json", "w") as f:
    json.dump({"checkpoints": points, "fraction": sum(points.values()) / len(points), "notes": notes}, f, default=str)
failed = [k for k, v in points.items() if not v]
print(json.dumps(notes, default=str)[:3000])
if failed:
    sys.exit("fail: " + "; ".join(failed))
