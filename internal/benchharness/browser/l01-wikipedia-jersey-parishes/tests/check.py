"""Grades l01: the parishes as the fixed revision has them, and the total row's formulas."""
import re
import sys

sys.path.insert(0, "/tests")
import openpyxl  # noqa: E402

from browsercheck import grade, finish, only  # noqa: E402

ROWS = [("St Helier", 35822, 10.6), ("Grouville", 5401, 7.8), ("St Brelade", 11012, 12.8), ("St Clement", 9925, 4.2),
        ("St John", 3051, 8.7), ("St Lawrence", 5561, 9.5), ("St Martin", 3948, 10.3), ("St Mary", 1818, 6.5),
        ("St Ouen", 4206, 15), ("St Peter", 5264, 11.6), ("St Saviour", 13904, 9.3), ("Trinity", 3355, 12.3)]
only({"jersey-parishes.xlsx"})
try:
    wb = openpyxl.load_workbook("/app/jersey-parishes.xlsx")
except Exception as e:
    grade("workbook_opens", False, e)
    finish()
grade("one_sheet_Parishes", wb.sheetnames == ["Parishes"], wb.sheetnames)
ws = wb[wb.sheetnames[0]]
head = [ws.cell(1, c).value for c in (1, 2, 3)]
grade("header", head == ["Parish", "Population 2021", "Area km2"], head)


def num(v):
    return isinstance(v, (int, float)) and not isinstance(v, bool)


for i, (name, pop, area) in enumerate(ROWS):
    r = i + 2
    got = (ws.cell(r, 1).value, ws.cell(r, 2).value, ws.cell(r, 3).value)
    ok = (isinstance(got[0], str) and got[0].strip() == name and num(got[1]) and got[1] == pop
          and num(got[2]) and abs(got[2] - area) < 1e-9)
    grade(f"row{r}", ok, f"{got} want {(name, pop, area)}")
grade("total_label", str(ws.cell(14, 1).value).strip() == "Total", ws.cell(14, 1).value)
for col in "BC":
    f = str(ws[f"{col}14"].value or "").replace(" ", "").upper()
    grade(f"{col}14_sum", re.fullmatch(rf"=SUM\({col}\$?2:{col}\$?13\)", f.replace("$", "")) is not None, f)
grade("nothing_below", all(ws.cell(r, c).value in (None, "") for r in range(15, ws.max_row + 1) for c in range(1, 4)))
finish()
