"""Grades x07: the answer, and that the workbook is exactly as it was.

The rule that matters lives in a comment on Sales!F1: cancelled orders are left out of
every figure. It is restated here, as the one fact the check can't take from cell values.
A row's unit cost is the product's latest Costs row dated on or before the sale, so a
cost starts on its own date, and the 23:30 sale on 30 June is June's.
Writes /logs/verifier/extra.json with every checkpoint.
"""
import datetime as dt
import hashlib
import json
import os
import sys

import openpyxl

ORIGINAL = sys.argv[1]
OUT = "/work/pricing.xlsx"
START, END = dt.datetime(2027, 4, 1), dt.datetime(2027, 7, 1)
points, notes = {}, {}


def grade(name, ok, note=None):
    points[name] = bool(ok)
    if note and not ok:
        notes[name] = str(note)[:300]


def digest(path):
    with open(path, "rb") as f:
        return hashlib.sha256(f.read()).hexdigest()


def near(got, want):
    return isinstance(got, (int, float)) and not isinstance(got, bool) and abs(got - want) < 0.006


wb = openpyxl.load_workbook(ORIGINAL, data_only=True)
comment = wb["Sales"]["F1"].comment
assert comment and "Cancelled" in comment.text, "the input lost the comment this task turns on"
history = {}
for product, since, cost in wb["Costs"].iter_rows(min_row=2, values_only=True):
    history.setdefault(product, []).append((since, cost))
margin = dict.fromkeys(history, 0.0)
months = {}
for day, _, product, units, price, status in wb["Sales"].iter_rows(min_row=2, values_only=True):
    if status == "Cancelled" or not START <= day < END:
        continue
    cost = max((s, c) for s, c in history[product] if s <= day)[1]
    margin[product] += units * (price - cost)
    months[f"{day.year}-{day.month:02d}"] = months.get(f"{day.year}-{day.month:02d}", 0.0) + units * (price - cost)
total = sum(margin.values())
best, worst = max(margin, key=margin.get), min(months, key=months.get)
notes["want"] = {**{p: round(m, 2) for p, m in margin.items()}, "total": round(total, 2), "best_product": best,
                 "worst_month": worst, "months": {k: round(v, 2) for k, v in sorted(months.items())}}
# The figures the task was designed with: a changed input fails here, not in a run.
assert notes["want"] == {"Lantern": 2588.0, "Kettle": 1733.5, "Blanket": 1284.0, "total": 5605.5,
                         "best_product": "Lantern", "worst_month": "2027-05",
                         "months": {"2027-04": 2665.0, "2027-05": 1114.0, "2027-06": 1826.5}}, notes["want"]

try:
    grade("workbook unchanged", digest(OUT) == digest(ORIGINAL))
except OSError as e:
    grade("workbook unchanged", False, e)

keys = [f"answer: {p}" for p in margin] + ["answer: total", "answer: best product", "answer: worst month"]
try:
    with open("/work/answer.json") as f:
        s = json.load(f)
    for p, m in margin.items():
        grade(f"answer: {p}", near(s.get(p), m), s.get(p))
    grade("answer: total", near(s.get("total"), total), s.get("total"))
    grade("answer: best product", str(s.get("best_product", "")).strip().lower() == best.lower(), s.get("best_product"))
    grade("answer: worst month", str(s.get("worst_month", "")).strip() == worst, s.get("worst_month"))
except Exception as e:
    for k in keys:
        grade(k, False, e)

extra = sorted(n for n in os.listdir("/work") if not n.startswith(".") and n not in ("pricing.xlsx", "answer.json"))
grade("no other files left", not extra, extra)

with open("/logs/verifier/extra.json", "w") as f:
    json.dump({"checkpoints": points, "fraction": sum(points.values()) / len(points), "notes": notes}, f)
failed = [k for k, v in points.items() if not v]
print(json.dumps(notes, default=str)[:2000])
if failed:
    sys.exit("fail: " + "; ".join(failed))
