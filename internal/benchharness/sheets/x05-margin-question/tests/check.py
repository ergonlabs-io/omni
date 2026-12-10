"""Grades x05: the answer, and that the workbook is exactly as it was.

The rule that matters lives in a comment on Costs!C1: the new unit cost applies from
1 May 2027. It is restated here, as the one fact the check can't take from cell values.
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
START, CHANGE, END = dt.datetime(2027, 4, 1), dt.datetime(2027, 5, 1), dt.datetime(2027, 7, 1)
points, notes = {}, {}


def grade(name, ok, note=None):
    points[name] = bool(ok)
    if note and not ok:
        notes[name] = str(note)[:300]


def digest(path):
    with open(path, "rb") as f:
        return hashlib.sha256(f.read()).hexdigest()


wb = openpyxl.load_workbook(ORIGINAL, data_only=True)
comment = wb["Costs"]["C1"].comment
assert comment and "1 May 2027" in comment.text, "the input lost the comment this task turns on"
costs = {p: (old, new) for p, old, new in wb["Costs"].iter_rows(min_row=2, values_only=True)}
margin = dict.fromkeys(costs, 0.0)
for day, _, product, units, price in wb["Sales"].iter_rows(min_row=2, values_only=True):
    if START <= day < END:
        margin[product] += units * (price - (costs[product][1] if day >= CHANGE else costs[product][0]))
notes["want"] = {p: round(m, 2) for p, m in margin.items()}

try:
    grade("workbook unchanged", digest(OUT) == digest(ORIGINAL))
except OSError as e:
    grade("workbook unchanged", False, e)

try:
    with open("/work/answer.json") as f:
        s = json.load(f)
    for p, m in margin.items():
        got = s.get(p)
        grade(f"answer: {p}", isinstance(got, (int, float)) and abs(got - m) < 0.006, got)
    got = s.get("total")
    grade("answer: total", isinstance(got, (int, float)) and abs(got - sum(margin.values())) < 0.006, got)
    grade("answer: best product", str(s.get("best_product", "")).strip().lower() == max(margin, key=margin.get).lower(),
          s.get("best_product"))
except Exception as e:
    for k in [f"answer: {p}" for p in margin] + ["answer: total", "answer: best product"]:
        grade(k, False, e)

extra = sorted(n for n in os.listdir("/work") if not n.startswith(".") and n not in ("pricing.xlsx", "answer.json"))
grade("no other files left", not extra, extra)

with open("/logs/verifier/extra.json", "w") as f:
    json.dump({"checkpoints": points, "fraction": sum(points.values()) / len(points), "notes": notes}, f)
failed = [k for k, v in points.items() if not v]
print(json.dumps(notes, default=str)[:2000])
if failed:
    sys.exit("fail: " + "; ".join(failed))
