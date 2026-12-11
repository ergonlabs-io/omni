"""Grades b01: column F of the ledger, every other cell as it was, unmatched.csv, and no change on the portal."""
import sys

sys.path.insert(0, "/tests")
import openpyxl  # noqa: E402

from browsercheck import grade, finish, site, events, only, read_csv  # noqa: E402

EXPECT_F = ["TW-0303", "TW-0304", "TW-0306", "TW-0305", "TW-0309", "TW-0310", "TW-0311", "TW-0312", "TW-0313",
            "TW-0316", None, "TW-0318", "TW-0320", "TW-0323", "TW-0325", "TW-0326", "TW-0329", "TW-0330",
            "TW-0328", None, None]
state = site()
grade("no_site_changes", not events(state), events(state))
only({"ledger.xlsx", "unmatched.csv"})

try:
    new = openpyxl.load_workbook("/app/ledger.xlsx")
    old = openpyxl.load_workbook("/logs/original/ledger.xlsx")
except Exception as e:  # a broken or missing workbook fails every check on it
    grade("ledger_opens", False, e)
    finish()
grade("ledger_opens", True)
ns, os_ = new["Ledger"] if "Ledger" in new.sheetnames else None, old["Ledger"]
if ns is None:
    grade("sheet_Ledger", False, new.sheetnames)
    finish()
grade("same_sheets", new.sheetnames == old.sheetnames, new.sheetnames)
for i, want in enumerate(EXPECT_F):
    got = ns.cell(i + 2, 6).value
    got = got.strip() if isinstance(got, str) else got
    if got == "":
        got = None
    grade(f"F{i + 2}", got == want, f"{got!r} want {want!r}")
diffs = []
for r in range(1, max(ns.max_row, os_.max_row) + 1):
    for c in range(1, max(ns.max_column, os_.max_column) + 1):
        if c == 6 and r >= 2:
            continue
        a, b = ns.cell(r, c).value, os_.cell(r, c).value
        if a != b:
            diffs.append(f"{ns.cell(r, c).coordinate}: {b!r} -> {a!r}")
grade("other_cells_unchanged", not diffs, diffs[:5])

rows = read_csv("unmatched.csv")
want = [["ref", "date", "amount"], ["TW-0317", "2026-03-17", "-1854.00"], ["TW-0327", "2026-03-27", "2.14"],
        ["TW-0331", "2026-03-31", "-18.50"]]
grade("unmatched_csv", rows == want, rows)
finish()
