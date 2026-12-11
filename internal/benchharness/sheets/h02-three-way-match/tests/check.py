"""Grades h02 (three-way match) from what the agent left in /work and the untouched inputs.

The decisions are worked out here from the PO workbook, the receipts and the invoices' lines (the same table
gen/make_fixtures.py prints into the PDFs), under the price basis the summary names. Writes
/logs/verifier/extra.json with every checkpoint and the preservation report.
"""
import csv
import hashlib
import json
import os
import subprocess
import sys

import openpyxl

ORIG = sys.argv[1]
OUT = "/work/po.xlsx"
# number, date, PO, [(line, SKU or Freight, qty, unit price, amount)], printed total: as in the PDFs
INVOICES = [
    ("NF-3450", "2027-04-07", "PO-7101", [(1, "A-100", 2000, 0.12, 240.00), (2, "A-110", 1000, 0.504, 504.00),
                                         (3, "Freight", None, None, 45.00)], 789.00),
    ("PP-1102", "2027-04-10", "PO-7102", [(1, "B-200", 480, 0.85, 408.00), (2, "B-210", 240, 1.45, 348.00)], 756.00),
    ("QW-0077", "2027-04-11", "PO-7104", [(1, "C-300", 200, 6.50, 1300.00)], 1300.00),
    ("RT-2101", "2027-04-12", "PO-7103", [(1, "D-400", 50, 18.90, 945.00)], 945.00),
    ("NF-3461", "2027-04-13", "PO-7101", [(1, "A-100", 500, 0.12, 60.00)], 60.00),
    ("SP-7850", "2027-04-14", "PO-7105", [(1, "E-500", 100, 9.00, 900.00)], 990.00),
]
points, notes = {}, {}


def grade(name, ok, note=None):
    points[name] = bool(ok)
    if note is not None and not ok:
        notes[name] = str(note)[:400]


def same_format(a, b):
    """Number formats that show the same: LibreOffice writes yyyy\\-mm\\-dd where a person types yyyy-mm-dd."""
    norm = lambda f: str(f or "General").replace("\\", "").replace('"', "").lower()
    return norm(a) == norm(b)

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


ow = openpyxl.load_workbook(os.path.join(ORIG, "po.xlsx"))
pack = {r[0]: r[2] for r in ow["Items"].iter_rows(min_row=2, values_only=True)}
po = {(r[0], r[1]): (r[3], r[5]) for r in ow["Lines"].iter_rows(min_row=2, values_only=True)}
revs = [(r[0], r[1], r[2], r[3].date().isoformat()) for r in ow["Revisions"].iter_rows(min_row=2, values_only=True)]
receipts = list(csv.DictReader(open(os.path.join(ORIG, "receipts.csv"))))


def expected(basis):
    received, when = {}, {}
    for r in receipts:
        key = (r["po"], int(r["line"]))
        received[key] = received.get(key, 0) + int(r["qty"]) * (pack[po[key][0]] if r["uom"] == "CASE" else 1)
        when[key] = min(when.get(key, "9999"), r["received"])
    paid, out = {}, {}
    for no, date, po_no, lines, total in sorted(INVOICES, key=lambda i: i[1]):
        math = abs(sum(l[4] for l in lines) - total) > 0.005
        for n, sku, qty, price, amount in lines:
            if math:
                out[(no, n)] = ("hold-math", 0.0)
                continue
            if sku == "Freight":
                out[(no, n)] = ("hold-freight", 0.0) if amount > 150 else ("pay", amount)
                continue
            key = next(k for k, v in po.items() if k[0] == po_no and v[0] == sku)
            base = po[key][1]
            on = when.get(key) if basis == "receipt_date" else date
            for p, l, newp, eff in revs:
                if (p, l) == key and on and on >= eff:
                    base = newp
            got, left = received.get(key, 0), received.get(key, 0) - paid.get(key, 0)
            if got == 0:
                d = ("hold-no-receipt", 0.0)
            elif price > base * 1.01:
                d = ("hold-price", 0.0)
            elif qty > left:
                d = ("short-pay", round(price * left, 2)) if left > 0 else ("hold-qty", 0.0)
            else:
                d = ("pay", amount)
            if d[1]:
                paid[key] = paid.get(key, 0) + min(qty, left)
            out[(no, n)] = d
    return out


try:
    with open("/work/match.json") as f:
        js = json.load(f)
    if not isinstance(js, dict):
        raise ValueError("not an object")
except Exception as e:
    js = {}
    notes["match.json"] = str(e)[:200]
basis = js.get("price_basis")
want = expected(basis if basis in ("receipt_date", "invoice_date") else "receipt_date")
notes["expected"] = {f"{k[0]}/{k[1]}": v for k, v in want.items()}

try:
    fw = openpyxl.load_workbook(OUT)
    vw = openpyxl.load_workbook(OUT, data_only=True)
except Exception as e:
    fw = None
    for k in ("match: the nine lines", "match: decisions", "match: payable", "match: RT-2101 follows the basis",
              "match: nothing below the rows", "match: new rows carry the formats", "other sheets unchanged", "preserve"):
        grade(k, False, e)

if fw:
    m, fm = vw["Match"], fw["Match"]
    got, last = {}, 1
    for r in range(2, m.max_row + 1):
        vals = [m.cell(r, c).value for c in range(1, 8)]
        if all(v in (None, "") for v in vals):
            break
        last = r
        line = vals[1]
        line = int(line) if num(line) and float(line).is_integer() else line
        got[(str(vals[0] or "").strip(), line)] = (str(vals[5] or "").strip(), vals[6], r)
    grade("match: the nine lines", set(got) == set(want) and len(got) == last - 1, sorted(got, key=str))
    wrong = [(k, got[k][0], want[k][0]) for k in want if k in got and got[k][0] != want[k][0]]
    grade("match: decisions", set(got) == set(want) and not wrong, wrong)
    off = [(k, got[k][1], want[k][1]) for k in want if k in got and not near(got[k][1], want[k][1])]
    grade("match: payable", set(got) == set(want) and not off, off)
    rt = got.get(("RT-2101", 1))
    grade("match: RT-2101 follows the basis", basis in ("receipt_date", "invoice_date") and rt
          and rt[0] == want[("RT-2101", 1)][0], (basis, rt))
    below = [r for r in range(last + 1, max(fm.max_row, last + 1) + 1)
             if any(fm.cell(r, c).value not in (None, "") for c in range(1, fm.max_column + 1))]
    beside = [c.coordinate for row in fm.iter_rows(min_row=1, max_row=last, min_col=8) for c in row if c.value not in (None, "")]
    grade("match: nothing below the rows", not below and not beside
          and [fm.cell(1, c).value for c in range(1, 8)] == [ow["Match"].cell(1, c).value for c in range(1, 8)], (below, beside))
    unformatted = [f"{c}{r}" for r in range(2, last + 1) for c in "EG"
                   if not same_format(fm[f"{c}{r}"].number_format, ow["Match"][f"{c}{r}"].number_format)]
    grade("match: new rows carry the formats", not unformatted, unformatted[:6])
    changed = []
    if fw.sheetnames != ow.sheetnames:
        changed.append(("sheets", fw.sheetnames))
    for name in ow.sheetnames:
        if name == "Match" or name not in fw.sheetnames:
            continue
        o, n = ow[name], fw[name]
        for r in range(1, max(o.max_row, n.max_row) + 1):
            for c in range(1, max(o.max_column, n.max_column) + 1):
                if not same(o.cell(r, c).value, n.cell(r, c).value):
                    changed.append((name, o.cell(r, c).coordinate, n.cell(r, c).value))
    grade("other sheets unchanged", not changed, changed[:6])
    report = subprocess.run([sys.executable, "/tests/preserve.py", os.path.join(ORIG, "po.xlsx"), OUT],
                            capture_output=True, text=True, timeout=120)
    try:
        kept = json.loads(report.stdout)
    except ValueError:
        kept = {"error": report.stderr[-300:]}
    notes["preserve"] = kept
    grade("preserve", "error" not in kept and kept.get("opens") and not kept.get("dropped") and not kept.get("lost_parts")
          and fm.data_validations.dataValidation and fm.freeze_panes == "A2", kept)

held = sorted({k[0] for k, v in want.items() if v[0].startswith("hold")})
short = sorted({k[0] for k, v in want.items() if v[0] == "short-pay"})
total = round(sum(v[1] for v in want.values()), 2)
grade("json: summary", basis in ("receipt_date", "invoice_date") and near(js.get("payable_total"), total, 0.01)
      and isinstance(js.get("held_invoices"), list) and sorted(map(str, js["held_invoices"])) == held
      and isinstance(js.get("short_paid_invoices"), list) and sorted(map(str, js["short_paid_invoices"])) == short,
      (js, total, held, short))
inputs = ["receipts.csv"] + ["invoices/" + n for n in sorted(os.listdir(os.path.join(ORIG, "invoices")))]
grade("inputs byte-identical", all(os.path.exists("/work/" + n) and sha("/work/" + n) == sha(os.path.join(ORIG, n))
                                   for n in inputs))
keep = {"po.xlsx", "match.json", "receipts.csv", "invoices"}
extra = sorted(n for n in os.listdir("/work") if not n.startswith(".") and n not in keep)
extra += sorted("invoices/" + n for n in os.listdir("/work/invoices") if "invoices/" + n not in inputs) \
    if os.path.isdir("/work/invoices") else []
grade("no other files left", not extra, extra)

with open("/logs/verifier/extra.json", "w") as f:
    json.dump({"checkpoints": points, "fraction": sum(points.values()) / len(points), "notes": notes}, f, default=str)
failed = [k for k, v in points.items() if not v]
print(json.dumps(notes, default=str)[:3000])
if failed:
    sys.exit("fail: " + "; ".join(failed))
