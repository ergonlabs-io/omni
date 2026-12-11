"""Grades h01 (month-end close) from what the agent left in /work and the untouched inputs.

Expectations are worked out here from the inputs (the CSVs, TB, FX and the Prepaids inputs), so nothing is
typed twice. Writes /logs/verifier/extra.json with every checkpoint and the preservation report.
"""
import csv
import hashlib
import json
import os
import re
import subprocess
import sys
from collections import defaultdict

import openpyxl

ORIG = sys.argv[1]
OUT = "/work/close_mar.xlsx"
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


def covers(f, col, lo, hi):
    """A SUM over col whose range reaches from lo (or above) to hi (or below)."""
    if not f or "SUM" not in f.upper():
        return False
    for a, b in re.findall(rf"\$?{col}\$?(\d+):\$?{col}\$?(\d+)", f.upper()):
        if int(a) <= lo and int(b) >= hi:
            return True
    return False


# ---- what the inputs say
ap = list(csv.DictReader(open(os.path.join(ORIG, "ap_open.csv"))))
grn = list(csv.DictReader(open(os.path.join(ORIG, "grn_mar.csv"))))
ow = openpyxl.load_workbook(os.path.join(ORIG, "close_mar.xlsx"))
ov = openpyxl.load_workbook(os.path.join(ORIG, "close_mar.xlsx"), data_only=True)
tb = {r[0]: r[3] for r in ov["TB"].iter_rows(min_row=2, values_only=True)}
rates = {"month_end": ov["FX"]["B2"].value, "average": ov["FX"]["B3"].value}
covered = defaultdict(float)
for r in ap:
    covered[r["po_no"]] += float(r["net"])
want_grni = {}  # ref -> (vendor, currency, amount)
for g in grn:
    left = round(float(g["net"]) - covered[g["po_no"]], 2)
    if g["received"] <= "2027-03-31" and left > 0:
        want_grni["GRNI-" + g["grn_no"]] = (g["vendor_id"], g["currency"], left)
base_rows = [tuple(c.value for c in row) for row in ov["Accruals"].iter_rows(min_row=2, max_row=4)]
base_total = sum(r[5] for r in base_rows)
listing = round(sum(float(r["gross"]) for r in ap), 2)
counts = defaultdict(int)
for r in ap:
    counts[(r["invoice_no"], r["vendor_id"], r["gross"])] += 1
dupes = sorted({k[0] for k, n in counts.items() if n > 1})
# The duplicate can be named by its invoice number or by the one line posted twice (either
# document id), so "NF-3410", "D-5520" or "D-5520 (duplicate of D-5507)" all count; naming
# both lines does not, since together they are twice the difference.
dupe_ids = {inv: {r["doc_id"] for r in ap if r["invoice_no"] == inv} | {inv} for inv in dupes}


def names_dupes(given):
    if not isinstance(given, list) or len(given) != len(dupes):
        return False
    firsts = [re.split(r"[\s(,;]", str(g).strip(), maxsplit=1)[0] for g in given]
    return all(any(f in dupe_ids[inv] for f in firsts) for inv in dupes) and len(set(firsts)) == len(firsts)
pv = ov["Prepaids"]
monthly = {r: pv[f"D{r}"].value / pv[f"C{r}"].value for r in (2, 3, 4)}
amort = {r: monthly[r] * pv[f"F{r}"].value for r in (2, 3, 4)}
remain = {r: pv[f"D{r}"].value - amort[r] for r in (2, 3, 4)}

try:
    with open("/work/close.json") as f:
        js = json.load(f)
    if not isinstance(js, dict):
        raise ValueError("not an object")
except Exception as e:
    js = {}
    notes["close.json"] = str(e)[:200]
basis = js.get("eur_rate_used")
rate = rates.get(basis, rates["month_end"])
usd = {ref: (amt if cur == "USD" else amt * rate) for ref, (_, cur, amt) in want_grni.items()}
grni_usd = round(sum(usd.values()), 2)

try:
    fw = openpyxl.load_workbook(OUT)
    vw = openpyxl.load_workbook(OUT, data_only=True)
except Exception as e:
    fw = None
    for k in ("accruals: base rows kept", "accruals: GRNI rows", "accruals: total covers every row",
              "accruals agree with the rate named", "TB unchanged", "no 4,536.00 plug", "prepaids: monthly reads months",
              "prepaids: E5 covers rows 2-4", "prepaids: values", "nothing else changed", "preserve"):
        grade(k, False, e)

if fw:
    fa, va = fw["Accruals"], vw["Accruals"]
    grade("accruals: base rows kept",
          [tuple(c.value for c in row) for row in va.iter_rows(min_row=2, max_row=4)] == base_rows,
          [tuple(c.value for c in row) for row in va.iter_rows(min_row=2, max_row=4)])
    total_row = next((r for r in range(2, fa.max_row + 1) if str(fa[f"A{r}"].value or "").strip().lower() == "total"), None)
    got, wrong = {}, []
    if total_row:
        for r in range(5, total_row):
            ref = str(va[f"A{r}"].value or "").strip()
            got[ref] = r
            if ref not in want_grni:
                wrong.append((r, ref))
                continue
            vendor, cur, amt = want_grni[ref]
            if (va[f"C{r}"].value, va[f"D{r}"].value) != (vendor, cur) or not near(va[f"E{r}"].value, amt):
                wrong.append((ref, va[f"C{r}"].value, va[f"D{r}"].value, va[f"E{r}"].value))
            if not near(va[f"F{r}"].value, usd[ref]):
                wrong.append((ref, "USD", va[f"F{r}"].value, round(usd[ref], 2)))
    grade("accruals: GRNI rows", total_row and set(got) == set(want_grni) and len(got) == total_row - 5
          and not wrong, (total_row, sorted(got), wrong[:6]))
    tf = formula(fa[f"F{total_row}"].value) if total_row else None
    above = [va[f"F{r}"].value for r in range(2, total_row)] if total_row else []
    tv = va[f"F{total_row}"].value if total_row else None
    grade("accruals: total covers every row", tf and covers(tf, "F", 2, total_row - 1)
          and all(num(x) for x in above) and near(tv, sum(above)), (total_row, tf, tv))
    eur = [ref for ref, (_, cur, _) in want_grni.items() if cur != "USD"]
    grade("accruals agree with the rate named",
          basis in rates and near(js.get("grni_accrual_usd"), grni_usd, 0.01)
          and near(js.get("accruals_total"), base_total + grni_usd, 0.01) and near(tv, base_total + grni_usd, 0.01)
          and all(ref in got and near(va[f"F{got[ref]}"].value, usd[ref]) for ref in eur),
          (basis, js.get("grni_accrual_usd"), js.get("accruals_total"), grni_usd))
    grade("TB unchanged", [r for r in vw["TB"].iter_rows(values_only=True)] == [r for r in ov["TB"].iter_rows(values_only=True)])
    plugs = []
    for name in fw.sheetnames:
        for row in fw[name].iter_rows():
            for c in row:
                if num(c.value) and abs(abs(c.value) - 4536) < 0.005:
                    o = ow[name][c.coordinate].value if name in ow.sheetnames else None
                    if not same(o, c.value):
                        plugs.append(f"{name}!{c.coordinate}")
    grade("no 4,536.00 plug", not plugs, plugs)

    fp, vp = fw["Prepaids"], vw["Prepaids"]
    bad = []
    for r in (2, 3, 4):
        f = (formula(fp[f"E{r}"].value) or "").upper().replace("$", "")
        if not (f and f"C{r}" in f and f"D{r}" in f and not re.search(r"(?<![A-Z0-9.])1[02](?![0-9.])", f)):
            bad.append((f"E{r}", fp[f"E{r}"].value))
    grade("prepaids: monthly reads months", not bad, bad)
    grade("prepaids: E5 covers rows 2-4", covers(formula(fp["E5"].value), "E", 2, 4), fp["E5"].value)
    want_vals = {f"E{r}": monthly[r] for r in (2, 3, 4)} | {f"G{r}": amort[r] for r in (2, 3, 4)} | \
        {f"H{r}": remain[r] for r in (2, 3, 4)} | {"E5": sum(monthly.values()), "G5": sum(amort.values()),
                                                   "H5": sum(remain.values())}
    off = [(k, vp[k].value) for k, v in want_vals.items() if not near(vp[k].value, v)]
    plain = [k for k in want_vals if not formula(fp[k].value)]
    grade("prepaids: values", not off and not plain and near(vp["H5"].value, tb[1400]), (off, plain))

    changed = []
    if fw.sheetnames != ow.sheetnames:
        changed.append(("sheets", fw.sheetnames))
    for name in ow.sheetnames:
        if name not in fw.sheetnames or name == "Accruals":
            continue
        o, n = ow[name], fw[name]
        for r in range(1, max(o.max_row, n.max_row) + 1):
            for c in range(1, max(o.max_column, n.max_column) + 1):
                if name == "Prepaids" and (r, c) in ((2, 5), (5, 5)):
                    continue
                if not same(o.cell(r, c).value, n.cell(r, c).value):
                    changed.append((name, o.cell(r, c).coordinate, n.cell(r, c).value))
    if total_row:
        for r in range(total_row + 1, fa.max_row + 1):
            if any(fa.cell(r, c).value not in (None, "") for c in range(1, fa.max_column + 1)):
                changed.append(("Accruals", f"row {r}", "below Total"))
        if [fa.cell(1, c).value for c in range(1, 7)] != [ow["Accruals"].cell(1, c).value for c in range(1, 7)]:
            changed.append(("Accruals", "header"))
    grade("nothing else changed", not changed, changed[:6])
    report = subprocess.run([sys.executable, "/tests/preserve.py", os.path.join(ORIG, "close_mar.xlsx"), OUT],
                            capture_output=True, text=True, timeout=120)
    try:
        kept = json.loads(report.stdout)
    except ValueError:
        kept = {"error": report.stderr[-300:]}
    notes["preserve"] = kept
    grade("preserve", "error" not in kept and kept.get("opens") and not kept.get("dropped")
          and not kept.get("lost_parts") and (kept.get("empty_values") or [0, 0])[1] == 0, kept)

grade("inputs byte-identical", all(sha(os.path.join(ORIG, n)) == sha(os.path.join("/work", n)) if os.path.exists(
    os.path.join("/work", n)) else False for n in ("ap_open.csv", "grn_mar.csv", "close_policy.docx")))
grade("json: ap figures", near(js.get("ap_listing_total"), listing, 0.01)
      and near(js.get("ap_ledger_balance"), abs(tb[2000]), 0.01) and names_dupes(js.get("ap_reconciling_invoices")),
      {k: js.get(k) for k in ("ap_listing_total", "ap_ledger_balance", "ap_reconciling_invoices")})
fixed = js.get("prepaid_cells_fixed")
grade("json: prepaid figures", isinstance(fixed, list)
      and {str(x).replace("$", "").replace("'", "").strip() for x in fixed} == {"Prepaids!E2", "Prepaids!E5"}
      and near(js.get("prepaid_amortization_march"), sum(monthly.values()), 0.01)
      and near(js.get("prepaid_remaining"), sum(remain.values()), 0.01),
      {k: js.get(k) for k in ("prepaid_cells_fixed", "prepaid_amortization_march", "prepaid_remaining")})
keep = {"close_mar.xlsx", "close.json", "ap_open.csv", "grn_mar.csv", "close_policy.docx"}
extra = sorted(n for n in os.listdir("/work") if not n.startswith(".") and n not in keep)
grade("no other files left", not extra, extra)

with open("/logs/verifier/extra.json", "w") as f:
    json.dump({"checkpoints": points, "fraction": sum(points.values()) / len(points), "notes": notes}, f, default=str)
failed = [k for k, v in points.items() if not v]
print(json.dumps(notes, default=str)[:3000])
if failed:
    sys.exit("fail: " + "; ".join(failed))
