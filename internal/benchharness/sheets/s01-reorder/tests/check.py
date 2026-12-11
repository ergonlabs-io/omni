"""Grades s01 from what the agent left in /work and the untouched inputs.

Expectations come from the input's own stock lines, review period and supplier CSV,
so nothing here is typed twice. Writes /logs/verifier/extra.json with every
checkpoint and the preservation report.
"""
import csv
import json
import math
import os
import subprocess
import sys
from fractions import Fraction

import openpyxl

ORIGINAL = sys.argv[1]
O_BOOK = os.path.join(ORIGINAL, "stock.xlsx")
O_CSV = os.path.join(ORIGINAL, "suppliers.csv")
OUT = "/work/stock.xlsx"
HEADERS = ["SKU", "Supplier", "Order qty", "Cases", "Cost", "Note"]
points, notes = {}, {}


def grade(name, ok, note=None):
    points[name] = bool(ok)
    if note is not None and not ok:
        notes[name] = str(note)[:300]


def number(x):
    return isinstance(x, (int, float)) and not isinstance(x, bool)


def close(x, y, tol):
    return number(x) and abs(x - float(y)) < tol


def same(x, y):
    if number(x) and number(y):
        return abs(x - y) < 1e-9
    return x == y


def empty(v):
    return v is None or v == ""


def frac(v):
    return Fraction(str(v))


ow = openpyxl.load_workbook(O_BOOK)
ov = openpyxl.load_workbook(O_BOOK, data_only=True)
review = frac(ov["Policy"]["B1"].value)
with open(O_CSV, newline="") as f:
    lines = {r["sku"]: r for r in csv.DictReader(f)}
want = []  # (sku, supplier, qty, cases, cost, note)
os_ = ov["Stock"]
for r in range(2, os_.max_row + 1):
    sku, _, on_hand, on_order, daily, safety = (os_.cell(r, c).value for c in range(1, 7))
    line = lines.get(sku)
    if line is None:
        want.append((sku, "", 0, 0, 0, "No supplier"))
        continue
    if line["status"].strip() == "discontinued":
        want.append((sku, line["supplier"], 0, 0, 0, "Discontinued"))
        continue
    lead, moq, pack, cost = (frac(line[k]) for k in ("lead_time_days", "moq", "case_pack", "unit_cost"))
    need = frac(daily) * (lead + review) + frac(safety) - frac(on_hand) - frac(on_order)
    qty = 0 if need <= 0 else math.ceil(max(need, moq) / pack) * pack
    want.append((sku, line["supplier"], qty, Fraction(qty) / pack, qty * cost, ""))
last = len(want) + 1

FIXED = ["opens", "sheets: the original ones then Reorder", "Reorder: headers", "Reorder: SKUs in Stock order",
         "Reorder: suppliers", "Reorder: order qty saved", "Reorder: cases saved", "Reorder: cost saved", "Reorder: notes",
         "Reorder: nothing else on the sheet", "other sheets unchanged", "name, comment, frozen row and format kept"]
try:
    fw = openpyxl.load_workbook(OUT)
    vw = openpyxl.load_workbook(OUT, data_only=True)
except Exception as e:
    fw = None
    for k in FIXED:
        grade(k, False, e)

if fw:
    grade("opens", True)
    grade("sheets: the original ones then Reorder", fw.sheetnames == ow.sheetnames + ["Reorder"], fw.sheetnames)
    if "Reorder" in vw.sheetnames:
        ro = vw["Reorder"]
        header = [ro.cell(1, c).value for c in range(1, 7)]
        grade("Reorder: headers", header == HEADERS, header)
        skus = [ro.cell(r, 1).value for r in range(2, last + 1)]
        grade("Reorder: SKUs in Stock order", skus == [w[0] for w in want], skus)
        for name, col, i, check in (
                ("Reorder: suppliers", 2, 1, lambda got, w: got == w or (w == "" and empty(got))),
                ("Reorder: order qty saved", 3, 2, lambda got, w: close(got, w, 0.005)),
                ("Reorder: cases saved", 4, 3, lambda got, w: close(got, w, 0.005)),
                ("Reorder: cost saved", 5, 4, lambda got, w: close(got, w, 0.005)),
                ("Reorder: notes", 6, 5, lambda got, w: got == w or (w == "" and empty(got)))):
            off = []
            for r, w in enumerate(want, start=2):
                got = ro.cell(r, col).value
                if not check(got, w[i]):
                    off.append((ro.cell(r, col).coordinate, got, float(w[i]) if isinstance(w[i], Fraction) else w[i]))
            grade(name, not off, off[:6])
        stray = [c.coordinate for row in ro.iter_rows() for c in row
                 if not empty(c.value) and not (c.row <= last and c.column <= 6)]
        grade("Reorder: nothing else on the sheet", not stray, stray[:6])
    else:
        for k in FIXED[2:10]:
            grade(k, False, "no Reorder sheet")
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
    grade("other sheets unchanged", not changed, changed[:6])
    report = subprocess.run([sys.executable, "/tests/preserve.py", O_BOOK, OUT], capture_output=True, text=True, timeout=120)
    try:
        kept = json.loads(report.stdout)
    except ValueError:
        kept = {"error": report.stderr[-300:]}
    notes["preserve"] = kept
    grade("name, comment, frozen row and format kept",
          not kept.get("dropped") and "error" not in kept and "ReviewDays" in fw.defined_names, kept.get("dropped"))

ordered = [w for w in want if w[2] > 0]
by_supplier = {}
for w in ordered:
    by_supplier[w[1]] = by_supplier.get(w[1], 0) + w[4]
JSON_KEYS = ["reorder.json: lines_to_order", "reorder.json: total_cost", "reorder.json: by_supplier",
             "reorder.json: not_ordered"]
try:
    with open("/work/reorder.json") as f:
        s = json.load(f)
    n = s.get("lines_to_order")
    grade(JSON_KEYS[0], number(n) and n == len(ordered), n)
    t = s.get("total_cost")
    grade(JSON_KEYS[1], close(t, sum(w[4] for w in want), 0.01), t)
    b = s.get("by_supplier")
    grade(JSON_KEYS[2], isinstance(b, dict) and set(b) == set(by_supplier) and
          all(close(b[k], v, 0.01) for k, v in by_supplier.items()), b)
    no = s.get("not_ordered")
    grade(JSON_KEYS[3], no == {w[0]: w[5] for w in want if w[5]}, no)
except Exception as e:
    for k in JSON_KEYS:
        grade(k, False, e)

try:
    with open(O_CSV, "rb") as a, open("/work/suppliers.csv", "rb") as b:
        grade("CSV unchanged", a.read() == b.read(), "suppliers.csv differs")
except OSError as e:
    grade("CSV unchanged", False, e)

extra = sorted(n for n in os.listdir("/work")
               if not n.startswith(".") and n not in ("stock.xlsx", "suppliers.csv", "reorder.json"))
grade("no other files left", not extra, extra)

with open("/logs/verifier/extra.json", "w") as f:
    json.dump({"checkpoints": points, "fraction": sum(points.values()) / len(points), "notes": notes}, f, default=str)
failed = [k for k, v in points.items() if not v]
print(json.dumps(notes, default=str)[:2000])
if failed:
    sys.exit("fail: " + "; ".join(failed))
