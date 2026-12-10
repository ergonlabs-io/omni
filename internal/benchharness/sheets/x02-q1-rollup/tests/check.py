"""Grades x02 from the workbook the agent left in /work and the untouched input.

Expectations come from the input's own postings, so nothing here is typed twice.
Writes /logs/verifier/extra.json with every checkpoint and the preservation report.
"""
import json
import os
import subprocess
import sys

import openpyxl

ORIGINAL = sys.argv[1]
OUT = "/work/q1_close.xlsx"
MONTHS = ("Jan", "Feb", "Mar")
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
accounts = [(ov["Accounts"].cell(r, 1).value, ov["Accounts"].cell(r, 2).value) for r in range(2, ov["Accounts"].max_row + 1)]
month = {m: {} for m in MONTHS}
for m in MONTHS:
    for row in ov[m].iter_rows(min_row=2, values_only=True):
        if isinstance(row[0], int):
            month[m][row[0]] = month[m].get(row[0], 0) + row[2]
want = [[month[m].get(c, 0) for m in MONTHS] for c, _ in accounts]
for w in want:
    w.append(sum(w))
totals = [sum(w[i] for w in want) for i in range(4)]
hidden = [(m, r) for m in MONTHS for r, d in ow[m].row_dimensions.items() if d.hidden]
FIXED = ["opens", "Q1 sheet after Mar with the headers", "one row per account, in order", "amounts are formulas reading the months",
         "values right and saved", "hidden rows still hidden", "nothing else changed", "comments, names and formats kept"]

try:
    fw = openpyxl.load_workbook(OUT)
    vw = openpyxl.load_workbook(OUT, data_only=True)
except Exception as e:
    fw = None
    for k in FIXED:
        grade(k, False, e)

if fw:
    grade("opens", True)
    has = "Q1" in fw.sheetnames
    grade("Q1 sheet after Mar with the headers", has and fw.sheetnames == ow.sheetnames + ["Q1"] and
          [vw["Q1"].cell(1, c).value for c in range(1, 7)] == ["Code", "Account", "Jan", "Feb", "Mar", "Q1"],
          fw.sheetnames)
    if has:
        fq, vq = fw["Q1"], vw["Q1"]
        got = [(vq.cell(r, 1).value, vq.cell(r, 2).value) for r in range(2, len(accounts) + 2)]
        grade("one row per account, in order", got == accounts and vq.cell(len(accounts) + 2, 2).value == "Total", got[:4])
        plain, blind = [], []
        last = len(accounts) + 2
        for r in range(2, last + 1):
            for i, c in enumerate("CDEF"):
                v = fq[f"{c}{r}"].value
                if not formula(v):
                    plain.append(f"{c}{r}")
                elif r < last and i < 3 and MONTHS[i] not in v:
                    blind.append(f"{c}{r}")
        grade("amounts are formulas reading the months", not plain and not blind, (plain + blind)[:6])
        wrong = []
        for r in range(2, last + 1):
            for i, c in enumerate("CDEF"):
                w = want[r - 2][i] if r < last else totals[i]
                if not close(vq[f"{c}{r}"].value, w):
                    wrong.append((f"{c}{r}", vq[f"{c}{r}"].value, w))
        grade("values right and saved", not wrong, wrong[:6])
    else:
        for k in FIXED[2:5]:
            grade(k, False)
    still = [(m, r) for m, r in hidden if m in fw.sheetnames and not fw[m].row_dimensions[r].hidden]
    grade("hidden rows still hidden", hidden and not still, still)
    changed = []
    for name in ow.sheetnames:
        if name not in fw.sheetnames:
            changed.append((name, "gone"))
            continue
        o, n = ow[name], fw[name]
        for r in range(1, max(o.max_row, n.max_row) + 1):
            for c in range(1, max(o.max_column, n.max_column) + 1):
                if not same(o.cell(r, c).value, n.cell(r, c).value):
                    changed.append((name, o.cell(r, c).coordinate, n.cell(r, c).value))
    grade("nothing else changed", not changed, changed[:6])
    report = subprocess.run([sys.executable, "/tests/preserve.py", ORIGINAL, OUT], capture_output=True, text=True, timeout=120)
    try:
        kept = json.loads(report.stdout)
    except ValueError:
        kept = {"error": report.stderr[-300:]}
    notes["preserve"] = kept
    grade("comments, names and formats kept", not kept.get("dropped") and "error" not in kept, kept.get("dropped"))

q1 = {c: w[3] for (c, _), w in zip(accounts, want)}
names = dict(accounts)
expense = {c: x for c, x in q1.items() if c >= 5000}
try:
    with open("/work/close.json") as f:
        s = json.load(f)
    grade("close: revenue", close(s.get("q1_revenue"), sum(x for c, x in q1.items() if 4000 <= c < 5000)), s.get("q1_revenue"))
    grade("close: operating expenses", close(s.get("q1_operating_expenses"), sum(x for c, x in q1.items() if 6000 <= c < 7000)),
          s.get("q1_operating_expenses"))
    grade("close: largest expense", str(s.get("largest_expense_account", "")).strip().lower() == names[max(expense, key=expense.get)].lower(),
          s.get("largest_expense_account"))
except Exception as e:
    for k in ("close: revenue", "close: operating expenses", "close: largest expense"):
        grade(k, False, e)

extra = sorted(n for n in os.listdir("/work") if not n.startswith(".") and n not in ("q1_close.xlsx", "close.json"))
grade("no other files left", not extra, extra)

with open("/logs/verifier/extra.json", "w") as f:
    json.dump({"checkpoints": points, "fraction": sum(points.values()) / len(points), "notes": notes}, f)
failed = [k for k, v in points.items() if not v]
print(json.dumps(notes, default=str)[:2000])
if failed:
    sys.exit("fail: " + "; ".join(failed))
