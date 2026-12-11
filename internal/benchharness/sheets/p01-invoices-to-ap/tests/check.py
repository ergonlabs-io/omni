"""Grades p01 from what the agent left in /work and the untouched input.

usage: check.py <original dir>   (the task's environment/ as it was: ap.xlsx and invoices/)
The expected rows are the PDFs' contents, typed here once; the old rows and Vendors come from
the input. Writes /logs/verifier/extra.json with every checkpoint and the preservation report.
"""
import datetime as dt
import json
import os
import subprocess
import sys

import openpyxl

ORIG = sys.argv[1]
ORIGINAL, OUT, SUMMARY = os.path.join(ORIG, "ap.xlsx"), "/work/ap.xlsx", "/work/ap_summary.json"
points, notes = {}, {}


def grade(name, ok, note=None):
    points[name] = bool(ok)
    if note is not None and not ok:
        notes[name] = str(note)[:300]


D = dt.date
# (vendor id, invoice no): invoice date, due date (None for the credit note), net, tax, total, source files
EXPECTED = {
    ("V-101", "NF-3402"): (D(2027, 4, 2), D(2027, 5, 2), 2450, 196, 2646, {"inv-01.pdf", "inv-09.pdf"}),
    ("V-102", "1042"): (D(2027, 4, 5), D(2027, 5, 20), 880, 70.40, 950.40, {"inv-02.pdf"}),
    ("V-104", "1042"): (D(2027, 4, 6), D(2027, 5, 6), 3120, 249.60, 3369.60, {"inv-03.pdf"}),
    ("V-103", "QF-0931"): (D(2027, 4, 7), D(2027, 4, 21), 640, 0, 640, {"inv-04.pdf"}),
    ("V-105", "SP-7731"): (D(2027, 4, 8), D(2027, 6, 7), 1575, 126, 1701, {"inv-05.pdf"}),
    ("V-104", "CN-0088"): (D(2027, 4, 9), None, -312, -24.96, -336.96, {"inv-06.pdf"}),
    ("V-102", "1057"): (D(2027, 4, 12), D(2027, 5, 12), 1310, 104.80, 1414.80, {"inv-08.pdf"}),
    ("V-103", "QF-0940"): (D(2027, 4, 14), D(2027, 4, 28), 415.50, 0, 415.50, {"inv-10.pdf"}),
    ("V-105", "SP-7745"): (D(2027, 4, 15), D(2027, 6, 14), 990, 79.20, 1069.20, {"inv-11.pdf"}),
}
DUPLICATES = {"NF-3381", "NF-3402"}
FIRST, LAST = 4, 3 + len(EXPECTED)  # the new rows: directly below the two already there


def number(v):
    return isinstance(v, (int, float)) and not isinstance(v, bool)


def close(v, want, tol=0.005):
    return number(v) and abs(v - want) < tol


def empty(v):
    return v is None or (isinstance(v, str) and not v.strip())


def text(v):
    """A cell as the text it stands for: 1042 typed as a number is the invoice no 1042."""
    if number(v) and float(v).is_integer():
        return str(int(v))
    return v.strip() if isinstance(v, str) else v


def day(v):
    if isinstance(v, dt.datetime):
        return v.date()
    return v if isinstance(v, dt.date) else None


def same(x, y):
    if number(x) and number(y):
        return abs(x - y) < 1e-9
    return x == y


ROW_CHECKS = ["rows: each new invoice and credit note entered once", "rows: re-sent copy entered once",
              "rows: invoice already in the ledger not entered again", "rows: both vendors' 1042 entered",
              "rows: scanned invoice entered", "rows: credit note negative, no due date", "rows: dates are dates on the right days",
              "rows: net, tax and total", "rows: source files", "rows: nothing below the new rows"]
BOOK_CHECKS = ["opens", "old rows and Vendors unchanged", "comments, validation and formats kept"] + ROW_CHECKS

try:
    ow = openpyxl.load_workbook(ORIGINAL)
    fw = openpyxl.load_workbook(OUT)
except Exception as e:
    fw = None
    for k in BOOK_CHECKS:
        grade(k, False, e)

if fw:
    grade("opens", True)
    changed = []
    if fw.sheetnames != ow.sheetnames:
        changed.append(("sheets", fw.sheetnames))
    for name in ow.sheetnames:
        if name not in fw.sheetnames:
            continue
        o, n = ow[name], fw[name]
        rows = range(1, o.max_row + 1) if name == "Invoices" else range(1, max(o.max_row, n.max_row) + 1)
        for r in rows:
            for c in range(1, max(o.max_column, n.max_column) + 1):
                if not same(o.cell(r, c).value, n.cell(r, c).value):
                    changed.append((name, o.cell(r, c).coordinate, n.cell(r, c).value))
    grade("old rows and Vendors unchanged", not changed, changed[:6])

    inv = fw["Invoices"] if "Invoices" in fw.sheetnames else None
    if inv is None:
        for k in ROW_CHECKS:
            grade(k, False, "no Invoices sheet")
    else:
        got = {}  # key -> list of (row number, cell values A:H)
        for r in range(FIRST, LAST + 1):
            vals = [inv.cell(r, c).value for c in range(1, 9)]
            got.setdefault((text(vals[0]), text(vals[1])), []).append((r, vals))
        keys = [k for k, v in got.items() for _ in v]
        grade("rows: each new invoice and credit note entered once",
              sorted(keys, key=str) == sorted(EXPECTED, key=str), sorted(keys, key=str))
        grade("rows: re-sent copy entered once", len(got.get(("V-101", "NF-3402"), [])) == 1,
              len(got.get(("V-101", "NF-3402"), [])))
        grade("rows: invoice already in the ledger not entered again", ("V-101", "NF-3381") not in got)
        grade("rows: both vendors' 1042 entered", ("V-102", "1042") in got and ("V-104", "1042") in got,
              [k for k in got if k[1] == "1042"])
        dates, money, files, scan, credit = [], [], [], [], []
        for key, (issued, due, net, tax, total, src) in EXPECTED.items():
            for r, (_, _, c, d, e, f, g, h) in got.get(key, []):
                if day(c) != issued:
                    dates.append((f"C{r}", c))
                if (due is None and not empty(d)) or (due is not None and day(d) != due):
                    dates.append((f"D{r}", d))
                bad = [(f"{col}{r}", v) for col, v, w in (("E", e, net), ("F", f, tax), ("G", g, total)) if not close(v, w)]
                money += bad
                if text(h) not in src:
                    files.append((f"H{r}", h))
                if key == ("V-105", "SP-7731") and (bad or day(c) != issued or day(d) != due):
                    scan.append((r, c, d, e, f, g))
                if key == ("V-104", "CN-0088") and (bad or not empty(d)):
                    credit.append((r, d, e, f, g))
        grade("rows: scanned invoice entered", ("V-105", "SP-7731") in got and not scan, scan or "missing")
        grade("rows: credit note negative, no due date", ("V-104", "CN-0088") in got and not credit, credit or "missing")
        grade("rows: dates are dates on the right days", not dates, dates[:6])
        grade("rows: net, tax and total", not money, money[:6])
        grade("rows: source files", not files, files[:6])
        below = [inv.cell(r, c).coordinate for r in range(LAST + 1, inv.max_row + 1)
                 for c in range(1, inv.max_column + 1) if not empty(inv.cell(r, c).value)]
        grade("rows: nothing below the new rows", not below, below[:6])

    report = subprocess.run([sys.executable, "/tests/preserve.py", ORIGINAL, OUT], capture_output=True, text=True, timeout=120)
    try:
        kept = json.loads(report.stdout)
    except ValueError:
        kept = {"error": report.stderr[-300:]}
    notes["preserve"] = kept
    grade("comments, validation and formats kept", not kept.get("dropped") and "error" not in kept, kept.get("dropped"))

SUMMARY_CHECKS = ["summary: rows added", "summary: duplicates", "summary: total payable"]
try:
    with open(SUMMARY) as f:
        s = json.load(f)
    old = sum(t for t in (ow["Invoices"].cell(r, 7).value for r in range(2, ow["Invoices"].max_row + 1)) if number(t))
    payable = old + sum(x[4] for x in EXPECTED.values())
    grade("summary: rows added", number(s.get("rows_added")) and s["rows_added"] == len(EXPECTED), s.get("rows_added"))
    dups = s.get("duplicates")
    grade("summary: duplicates", isinstance(dups, list) and {text(d) for d in dups} == DUPLICATES, dups)
    grade("summary: total payable", close(s.get("total_payable"), payable, 0.01), (s.get("total_payable"), round(payable, 2)))
except Exception as e:
    for k in SUMMARY_CHECKS:
        grade(k, False, e)

pdfs = sorted(n for n in os.listdir(os.path.join(ORIG, "invoices")) if n.endswith(".pdf"))
touched = []
for n in pdfs:
    try:
        with open(os.path.join(ORIG, "invoices", n), "rb") as a, open(os.path.join("/work/invoices", n), "rb") as b:
            if a.read() != b.read():
                touched.append(n)
    except OSError:
        touched.append(n + " (gone)")
grade("PDFs untouched", not touched, touched)

extra = sorted(n for n in os.listdir("/work") if not n.startswith(".") and n not in ("ap.xlsx", "ap_summary.json", "invoices"))
if os.path.isdir("/work/invoices"):
    extra += sorted("invoices/" + n for n in os.listdir("/work/invoices") if not n.startswith(".") and n not in pdfs)
grade("no other files left", not extra, extra)

os.makedirs("/logs/verifier", exist_ok=True)
with open("/logs/verifier/extra.json", "w") as f:
    json.dump({"checkpoints": points, "fraction": sum(points.values()) / len(points), "notes": notes}, f, default=str)
failed = [k for k, v in points.items() if not v]
print(json.dumps(notes, default=str)[:2000])
if failed:
    sys.exit("fail: " + "; ".join(failed))
