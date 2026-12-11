"""Grades c01 (x04, then redone by invoice date) from the workbook the agent left in /work and the untouched input.

Expectations come from the input's own lines and as-of date, so nothing here is typed twice.
Writes /logs/verifier/extra.json with every checkpoint and the preservation report.
"""
import json
import os
import subprocess
import sys

import openpyxl

ORIGINAL = sys.argv[1]
OUT = "/work/receivables.xlsx"
BUCKETS = ["Current", "1-30", "31-60", "61-90", "Over 90"]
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


def empty(v):
    return v is None or v == ""


ow = openpyxl.load_workbook(ORIGINAL)
ov = openpyxl.load_workbook(ORIGINAL, data_only=True)
as_of = ov["Settings"]["B1"].value
oi = ov["Invoices"]
last = oi.max_row
lines = {}
for r in range(2, last + 1):
    customer, issued, due, amount, paid = (oi[f"{c}{r}"].value for c in "BDEFG")
    open_ = amount - paid
    if issued > as_of:
        lines[r] = (customer, open_, None, None)
        continue
    days = (as_of - issued).days
    bucket = ("Current" if days <= 0 else "1-30" if days <= 30 else "31-60" if days <= 60 else "61-90" if days <= 90 else "Over 90")
    lines[r] = (customer, open_, days, bucket)
customers = sorted({x[0] for x in lines.values()})
aging = {c: dict.fromkeys(BUCKETS, 0) for c in customers}
for customer, open_, _, bucket in lines.values():
    if bucket:
        aging[customer][bucket] += open_
FIXED = ["opens", "Invoices: headers", "Invoices: formulas", "Invoices: values right and saved", "days read the as-of date",
         "Aging: layout", "Aging: formulas reading Invoices", "Aging: values right and saved", "nothing else changed",
         "names, comments and formats kept", "no Days overdue left", "Aging: nothing outside the table"]

try:
    fw = openpyxl.load_workbook(OUT)
    vw = openpyxl.load_workbook(OUT, data_only=True)
except Exception as e:
    fw = None
    for k in FIXED:
        grade(k, False, e)

if fw:
    grade("opens", True)
    fi, vi = fw["Invoices"], vw["Invoices"]
    grade("Invoices: headers", [vi[f"{c}1"].value for c in "HIJ"] == ["Open", "Days outstanding", "Bucket"],
          [vi[f"{c}1"].value for c in "HIJ"])
    plain = [f"{c}{r}" for r in lines for c in "HIJ" if not formula(fi[f"{c}{r}"].value)]
    grade("Invoices: formulas", not plain, plain[:6])
    off = []
    for r, (_, open_, days, bucket) in lines.items():
        h, i, j = (vi[f"{c}{r}"].value for c in "HIJ")
        if not close(h, open_):
            off.append((f"H{r}", h))
        if (days is None and not empty(i)) or (days is not None and not close(i, days)):
            off.append((f"I{r}", i))
        if (bucket is None and not empty(j)) or (bucket is not None and j != bucket):
            off.append((f"J{r}", j))
    grade("Invoices: values right and saved", not off, off[:6])
    typed = [f"I{r}" for r in lines if formula(fi[f"I{r}"].value) and not any(k in fi[f"I{r}"].value for k in ("AsOf", "Settings!"))]
    grade("days read the as-of date", not typed, typed[:6])
    if "Aging" in fw.sheetnames:
        fa, va = fw["Aging"], vw["Aging"]
        header = [va.cell(1, c).value for c in range(1, 8)]
        names = [va.cell(r, 1).value for r in range(2, len(customers) + 3)]
        grade("Aging: layout", fw.sheetnames == ow.sheetnames + ["Aging"] and header == ["Customer"] + BUCKETS + ["Total"] and
              names == customers + ["Total"], (fw.sheetnames, header, names))
        cells = [fa.cell(r, c) for r in range(2, len(customers) + 3) for c in range(2, 8)]
        plain = [x.coordinate for x in cells if not formula(x.value)]
        blind = [fa.cell(r, c).coordinate for r in range(2, len(customers) + 2) for c in range(2, 7)
                 if formula(fa.cell(r, c).value) and "Invoices" not in fa.cell(r, c).value]
        grade("Aging: formulas reading Invoices", not plain and not blind, (plain + blind)[:6])
        off = []
        for i, name in enumerate(customers + ["Total"]):
            r = i + 2
            row = [sum(aging[c][b] for c in customers) for b in BUCKETS] if name == "Total" else [aging[name][b] for b in BUCKETS]
            row.append(sum(row))
            for c, w in enumerate(row, start=2):
                if not close(va.cell(r, c).value, w):
                    off.append((va.cell(r, c).coordinate, va.cell(r, c).value, w))
        grade("Aging: values right and saved", not off, off[:6])
    else:
        for k in ("Aging: layout", "Aging: formulas reading Invoices", "Aging: values right and saved"):
            grade(k, False, "no Aging sheet")
    changed = []
    for name in ow.sheetnames:
        if name not in fw.sheetnames:
            changed.append((name, "gone"))
            continue
        o, n = ow[name], fw[name]
        for r in range(1, max(o.max_row, n.max_row) + 1):
            for c in range(1, max(o.max_column, n.max_column) + 1):
                if name == "Invoices" and c in (8, 9, 10):
                    continue
                if not same(o.cell(r, c).value, n.cell(r, c).value):
                    changed.append((name, o.cell(r, c).coordinate, n.cell(r, c).value))
    grade("nothing else changed", not changed, changed[:6])
    stale = [(ws.title, c.coordinate) for ws in fw.worksheets for row in ws.iter_rows() for c in row
             if isinstance(c.value, str) and "Days overdue" in c.value]
    grade("no Days overdue left", not stale, stale[:6])
    if "Aging" in fw.sheetnames:
        fa = fw["Aging"]
        outside = [c.coordinate for row in fa.iter_rows() for c in row
                   if not empty(c.value) and (c.row > len(customers) + 2 or c.column > 7)]
        grade("Aging: nothing outside the table", not outside, outside[:6])
    report = subprocess.run([sys.executable, "/tests/preserve.py", ORIGINAL, OUT], capture_output=True, text=True, timeout=120)
    try:
        kept = json.loads(report.stdout)
    except ValueError:
        kept = {"error": report.stderr[-300:]}
    notes["preserve"] = kept
    grade("names, comments and formats kept", not kept.get("dropped") and "error" not in kept and "AsOf" in fw.defined_names,
          kept.get("dropped"))

try:
    with open("/work/aging.json") as f:
        s = json.load(f)
    total = sum(sum(v.values()) for v in aging.values())
    grade("aging: total open", isinstance(s.get("total_open"), (int, float)) and abs(s["total_open"] - total) < 0.01, s.get("total_open"))
    over = sorted(c for c in customers if aging[c]["Over 90"])
    grade("aging: customers over 90", sorted(s.get("customers_over_90", [])) == over, s.get("customers_over_90"))
except Exception as e:
    for k in ("aging: total open", "aging: customers over 90"):
        grade(k, False, e)

extra = sorted(n for n in os.listdir("/work") if not n.startswith(".") and n not in ("receivables.xlsx", "aging.json"))
grade("no other files left", not extra, extra)

with open("/logs/verifier/extra.json", "w") as f:
    json.dump({"checkpoints": points, "fraction": sum(points.values()) / len(points), "notes": notes}, f, default=str)
failed = [k for k, v in points.items() if not v]
print(json.dumps(notes, default=str)[:2000])
if failed:
    sys.exit("fail: " + "; ".join(failed))
