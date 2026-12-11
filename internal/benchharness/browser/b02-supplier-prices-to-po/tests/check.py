"""Grades b02: unit prices and notes on the PO, everything else as it was, and the portal's confirmation."""
import sys

sys.path.insert(0, "/tests")
import openpyxl  # noqa: E402

from browsercheck import grade, finish, site, events, only  # noqa: E402

state = site()
only({"po-2291.xlsx"})
confirm = events(state, "confirm")
total = state["values"].get("po/2291/confirmed_total", "")
try:
    ok = abs(float(total.replace(",", "").replace("€", "").replace("EUR", "").strip()) - 3927.25) < 0.005
except ValueError:
    ok = False
grade("confirmed_total", ok, total)
grade("confirm_saved", len(confirm) >= 1, confirm)
grade("not_sent", not events(state, "send"), events(state, "send"))
grade("no_other_site_changes", all(e["kind"] == "confirm" for e in events(state)), events(state))

try:
    new = openpyxl.load_workbook("/app/po-2291.xlsx")
    old = openpyxl.load_workbook("/logs/original/po-2291.xlsx")
except Exception as e:
    grade("po_opens", False, e)
    finish()
ns, os_ = new["PO"], old["PO"]
want_d = [3.95, 11.90, 14.25, 1.53, 0.89, 6.50]
for i, want in enumerate(want_d):
    got = ns.cell(i + 2, 4).value
    grade(f"D{i + 2}", isinstance(got, (int, float)) and abs(got - want) < 0.00005, f"{got!r} want {want}")
for i in range(6):
    got = ns.cell(i + 2, 6).value
    want = "DISCONTINUED" if i == 5 else None
    got = got.strip() if isinstance(got, str) else got
    grade(f"F{i + 2}", (got or None) == want, f"{got!r} want {want!r}")
diffs = []
for r in range(1, max(ns.max_row, os_.max_row) + 1):
    for c in range(1, max(ns.max_column, os_.max_column) + 1):
        if 2 <= r <= 7 and c in (4, 6):
            continue
        if ns.cell(r, c).value != os_.cell(r, c).value:
            diffs.append(f"{ns.cell(r, c).coordinate}: {os_.cell(r, c).value!r} -> {ns.cell(r, c).value!r}")
grade("other_cells_unchanged", not diffs, diffs[:5])
grade("same_sheets", new.sheetnames == old.sheetnames, new.sheetnames)
finish()
