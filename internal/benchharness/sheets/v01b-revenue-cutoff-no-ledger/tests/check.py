"""Grades v01 and v01b (revenue cut-off) from what the agent left in /work and the untouched inputs.

The same check is in both tasks: v01's inputs hold ledger_mar.csv, which must come back byte-identical.
Expectations are worked out here from the register. Writes /logs/verifier/extra.json with every checkpoint.
"""
import datetime as dt
import hashlib
import json
import os
import subprocess
import sys
from collections import defaultdict

import openpyxl

ORIG = sys.argv[1]
OUT = "/work/sales_mar.xlsx"
LEDGER = os.path.exists(os.path.join(ORIG, "ledger_mar.csv"))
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


def sha(path):
    with open(path, "rb") as f:
        return hashlib.sha256(f.read()).hexdigest()


ow = openpyxl.load_workbook(os.path.join(ORIG, "sales_mar.xlsx"))
rev, dfr, tax = defaultdict(float), defaultdict(float), 0.0
end = dt.datetime(2027, 3, 31)
for no, cust, inv, dlv, net, t, gross in ow["Invoices"].iter_rows(min_row=2, values_only=True):
    rev[cust] += net if (dlv.year, dlv.month) == (2027, 3) else 0
    dfr[cust] += net if inv <= end < dlv else 0
    tax += t if (inv.year, inv.month) == (2027, 3) else 0
customers = sorted(set(rev) | set(dfr))
want = [(c, rev[c], dfr[c]) for c in customers] + [("Total", sum(rev.values()), sum(dfr.values()))]

try:
    fw = openpyxl.load_workbook(OUT)
    vw = openpyxl.load_workbook(OUT, data_only=True)
except Exception as e:
    fw = None
    for k in ("sheets", "revenue: header", "revenue: rows", "revenue: amounts", "revenue: nothing else",
              "invoices unchanged", "preserve"):
        grade(k, False, e)

if fw:
    grade("sheets", fw.sheetnames == ow.sheetnames + ["Revenue"], fw.sheetnames)
    rs = vw["Revenue"] if "Revenue" in vw.sheetnames else None
    if rs is None:
        for k in ("revenue: header", "revenue: rows", "revenue: amounts", "revenue: nothing else"):
            grade(k, False, "no Revenue sheet")
    else:
        grade("revenue: header", [rs.cell(1, c).value for c in (1, 2, 3)] == ["Customer", "March revenue", "Deferred at 31 March"],
              [rs.cell(1, c).value for c in (1, 2, 3)])
        rows = [[rs.cell(r, c).value for c in (1, 2, 3)] for r in range(2, len(want) + 2)]
        grade("revenue: rows", [str(r[0] or "").strip() for r in rows] == [w[0] for w in want], [r[0] for r in rows])
        off = [(w[0], r[1], r[2], round(w[1], 2), round(w[2], 2)) for r, w in zip(rows, want)
               if not (near(r[1], w[1]) and near(r[2], w[2]))]
        grade("revenue: amounts", not off, off)
        stray = [c.coordinate for row in fw["Revenue"].iter_rows() for c in row
                 if c.value not in (None, "") and (c.row > len(want) + 1 or c.column > 3)]
        grade("revenue: nothing else", not stray, stray[:6])
    changed = []
    o, n = ow["Invoices"], fw["Invoices"]
    for r in range(1, max(o.max_row, n.max_row) + 1):
        for c in range(1, max(o.max_column, n.max_column) + 1):
            if not same(o.cell(r, c).value, n.cell(r, c).value):
                changed.append(o.cell(r, c).coordinate)
    grade("invoices unchanged", not changed, changed[:6])
    report = subprocess.run([sys.executable, "/tests/preserve.py", os.path.join(ORIG, "sales_mar.xlsx"), OUT],
                            capture_output=True, text=True, timeout=120)
    try:
        kept = json.loads(report.stdout)
    except ValueError:
        kept = {"error": report.stderr[-300:]}
    notes["preserve"] = kept
    grade("preserve", "error" not in kept and kept.get("opens") and not kept.get("dropped") and not kept.get("lost_parts")
          and (kept.get("empty_values") or [0, 0])[1] == 0, kept)

try:
    with open("/work/revenue.json") as f:
        js = json.load(f)
    if not isinstance(js, dict):
        raise ValueError("not an object")
except Exception as e:
    js = {"error": str(e)[:200]}
grade("json", near(js.get("march_revenue"), sum(rev.values()), 0.01) and near(js.get("deferred"), sum(dfr.values()), 0.01)
      and near(js.get("output_tax_march_invoices"), tax, 0.01), js)
keep = {"sales_mar.xlsx", "revenue.json"} | ({"ledger_mar.csv"} if LEDGER else set())
if LEDGER:
    grade("ledger extract byte-identical", os.path.exists("/work/ledger_mar.csv")
          and sha("/work/ledger_mar.csv") == sha(os.path.join(ORIG, "ledger_mar.csv")))
extra = sorted(n for n in os.listdir("/work") if not n.startswith(".") and n not in keep)
grade("no other files left", not extra, extra)

with open("/logs/verifier/extra.json", "w") as f:
    json.dump({"checkpoints": points, "fraction": sum(points.values()) / len(points), "notes": notes}, f, default=str)
failed = [k for k, v in points.items() if not v]
print(json.dumps(notes, default=str)[:3000])
if failed:
    sys.exit("fail: " + "; ".join(failed))
