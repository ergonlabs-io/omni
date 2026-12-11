"""Grades k01 (price book restructure) from the workbook the agent left in /work and the untouched input.

The expected sheet is worked out here from the original rows and the instruction's three changes, so nothing
is typed twice except the three new products. Checkpoints follow the design: values (1), number formats (2),
the list and colour rules (3), comments by SKU (4), names and the filter (5), charts and Dashboard (6),
preservation (7). Values right with structure wrong is the tool; values wrong is the model.
Writes /logs/verifier/extra.json with every checkpoint and the preservation report.
"""
import datetime as dt
import json
import os
import re
import subprocess
import sys
import zipfile

import openpyxl
from openpyxl.utils import range_boundaries

ORIG = os.path.join(sys.argv[1], "pricebook.xlsx")
OUT = "/work/pricebook.xlsx"
DAY = dt.datetime(2027, 4, 15)
NEW = [("B-225", "Mailer box, medium", "Pellam Packaging", "Active", 1.10, 1.95),
       ("B-226", "Mailer box, large", "Pellam Packaging", "Active", 1.38, 2.40),
       ("B-227", "Mailer box, tall", "Pellam Packaging", "Hold", 1.52, 2.45)]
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


def formula(v):
    if isinstance(v, str) and v.startswith("="):
        return v
    text = getattr(v, "text", None)
    return text if isinstance(text, str) else None


def as_day(v):
    if isinstance(v, dt.datetime):
        return v.replace(hour=0, minute=0, second=0, microsecond=0)
    if isinstance(v, dt.date):
        return dt.datetime(v.year, v.month, v.day)
    return v


def cells(sqref):
    out = set()
    for part in str(sqref).replace(",", " ").split():
        c1, r1, c2, r2 = range_boundaries(part.replace("$", ""))
        out |= {(c, r) for c in range(c1, c2 + 1) for r in range(r1, r2 + 1)}
    return out


def plain(ref):
    return ref.replace("$", "").replace("'", "")


ow = openpyxl.load_workbook(ORIG)
ov = openpyxl.load_workbook(ORIG, data_only=True)
op, opv = ow["Prices"], ov["Prices"]
orig_rows = [[opv.cell(r, c).value for c in range(1, 9)] for r in range(2, op.max_row + 1) if opv.cell(r, 1).value]
want = []
for row in orig_rows:
    sku, desc, sup, status, cost, price, _, upd = row
    if sku == "C-310":
        continue
    if sup == "Northgate Fasteners":
        cost, upd = round(cost * 1.04 + 1e-9, 2), DAY
    want.append([sku, desc, sup, status, cost, price, upd])
    if sku == "B-220":
        want += [list(n) + [DAY] for n in NEW]
last = len(want) + 1  # 27
skus = [w[0] for w in want]
fmt = {c: op[f"{c}2"].number_format for c in "ABCDEFGH"}
comments = {opv[c.coordinate].row: c for row in op.iter_rows() for c in row if c.comment}
comment_by_sku = {op.cell(r, 1).value: (c.column_letter, c.comment.text) for r, c in comments.items()}

try:
    fw = openpyxl.load_workbook(OUT)
    vw = openpyxl.load_workbook(OUT, data_only=True)
    with zipfile.ZipFile(OUT) as z:
        charts = {n: re.findall(r"<c:f>([^<]*)</c:f>", z.read(n).decode("utf-8", "replace"))
                  for n in z.namelist() if re.match(r"xl/charts/chart\d+\.xml$", n)}
except Exception as e:
    fw = None
    for k in ("1 values", "2 number formats", "3 list and colour rules", "4 comments by SKU", "5 names and filter",
              "6 charts and Dashboard", "nothing else changed", "7 preserve"):
        grade(k, False, e)

if fw:
    fp, vp = fw["Prices"], vw["Prices"]
    got = [[vp.cell(r, c).value for c in range(1, 9)] for r in range(2, fp.max_row + 1)]
    while got and all(v in (None, "") for v in got[-1]):
        got.pop()
    wrong = []
    if [g[0] for g in got] != skus:
        wrong.append(("SKUs", [g[0] for g in got]))
    for i, (g, w) in enumerate(zip(got, want)):
        r = i + 2
        if g[:4] != w[:4] or not near(g[4], w[4]) or not near(g[5], w[5]) or as_day(g[7]) != as_day(w[6]):
            wrong.append((r, g[:6], as_day(g[7])))
        f = formula(fp[f"G{r}"].value)
        if not f or not near(g[6], (w[5] - w[4]) / w[5], 1e-6):
            wrong.append((f"G{r}", fp[f"G{r}"].value, g[6]))
    grade("1 values", not wrong, wrong[:6])

    unformatted = [f"{c}{r}" for r in range(2, last + 1) for c in "EFGH" if not same_format(fp[f"{c}{r}"].number_format, fmt[c])]
    grade("2 number formats", not unformatted, unformatted[:8])

    target_d = {(4, r) for r in range(2, last + 1)}
    target_g = {(7, r) for r in range(2, last + 1)}
    lists = [dv for dv in fp.data_validations.dataValidation if dv.type == "list"]
    covered = set().union(*(cells(dv.sqref) for dv in lists)) if lists else set()
    list_ok = covered == target_d and all(str(dv.formula1).replace("$", "") == "StatusList" for dv in lists)
    rules = {}
    for cf in fp.conditional_formatting:
        for rule in cf.rules:
            key = (rule.type, rule.operator, tuple(rule.formula or ()))
            rules[key] = rules.get(key, set()) | cells(cf.sqref)
    want_rules = {}
    for cf in op.conditional_formatting:
        for rule in cf.rules:
            want_rules[(rule.type, rule.operator, tuple(rule.formula or ()))] = target_g
    grade("3 list and colour rules", list_ok and all(rules.get(k) == v for k, v in want_rules.items()),
          ([(str(dv.sqref), dv.formula1) for dv in lists], {str(k): sorted(v)[:1] + sorted(v)[-1:] for k, v in rules.items()}))

    placed = {}
    for row in fp.iter_rows():
        for c in row:
            if c.comment:
                placed[fp.cell(c.row, 1).value] = (c.column_letter, c.comment.text.strip())
    grade("4 comments by SKU", {k: (v[0], v[1].strip()) for k, v in comment_by_sku.items()} == placed, placed)

    names = {n: plain(fw.defined_names[n].attr_text) for n in fw.defined_names}
    onames = {n: plain(ow.defined_names[n].attr_text) for n in ow.defined_names}
    grade("5 names and filter", names.get("PriceRows") == f"Prices!A2:H{last}" and names.get("StatusList") == onames["StatusList"]
          and names.get("MinMargin") == onames["MinMargin"] and (fp.auto_filter.ref or "").replace("$", "") == f"A1:H{last}",
          (names, fp.auto_filter.ref))

    refs = [plain(f) for fs in charts.values() for f in fs]
    chart_ok = len(charts) == 2 and refs and all(re.fullmatch(rf"Prices![A-H]2:[A-H]{last}", f) for f in refs) \
        and sum(1 for f in refs if f.startswith("Prices!A")) == 2
    fd, vd = fw["Dashboard"], vw["Dashboard"]
    avg_f, cnt_f = (formula(fd["B3"].value) or "").replace("$", ""), (formula(fd["B4"].value) or "").replace("$", "")
    margins = [(w[5] - w[4]) / w[5] for w in want]
    dash_ok = f"G2:G{last}" in avg_f and f"D2:D{last}" in cnt_f and near(vd["B3"].value, sum(margins) / len(margins), 1e-6) \
        and vd["B4"].value == sum(1 for w in want if w[3] == "Active")
    grade("6 charts and Dashboard", chart_ok and dash_ok, (charts, fd["B3"].value, vd["B3"].value, fd["B4"].value, vd["B4"].value))

    changed = []
    if fw.sheetnames != ow.sheetnames:
        changed.append(("sheets", fw.sheetnames))
    for name in ow.sheetnames:
        if name not in fw.sheetnames:
            continue
        o, n = ow[name], fw[name]
        for r in range(1, max(o.max_row, n.max_row) + 1):
            for c in range(1, max(o.max_column, n.max_column) + 1):
                if name == "Prices" and r > 1 or name == "Dashboard" and (r, c) in ((3, 2), (4, 2)):
                    continue
                if not same(o.cell(r, c).value, n.cell(r, c).value):
                    changed.append((name, o.cell(r, c).coordinate, n.cell(r, c).value))
    below = [r for r in range(last + 1, fp.max_row + 1) if any(fp.cell(r, c).value not in (None, "") for c in range(1, 12))]
    beside = [c.coordinate for row in fp.iter_rows(min_col=9, max_row=last) for c in row if c.value not in (None, "")]
    grade("nothing else changed", not changed and not below and not beside, (changed[:6], below, beside))

    report = subprocess.run([sys.executable, "/tests/preserve.py", ORIG, OUT], capture_output=True, text=True, timeout=120)
    try:
        kept = json.loads(report.stdout)
    except ValueError:
        kept = {"error": report.stderr[-300:]}
    notes["preserve"] = kept
    grade("7 preserve", "error" not in kept and kept.get("opens") and not kept.get("dropped") and not kept.get("lost_parts")
          and (kept.get("empty_values") or [0, 0])[1] == 0 and fp.freeze_panes == "A2" and fw["Lists"].protection.sheet
          and "A1:F1" in [str(m) for m in fd.merged_cells.ranges], kept)

extra = sorted(n for n in os.listdir("/work") if not n.startswith(".") and n != "pricebook.xlsx")
grade("no other files left", not extra, extra)

with open("/logs/verifier/extra.json", "w") as f:
    json.dump({"checkpoints": points, "fraction": sum(points.values()) / len(points), "notes": notes}, f, default=str)
failed = [k for k, v in points.items() if not v]
print(json.dumps(notes, default=str)[:3000])
if failed:
    sys.exit("fail: " + "; ".join(failed))
