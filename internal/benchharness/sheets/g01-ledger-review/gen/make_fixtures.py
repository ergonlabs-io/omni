"""Makes g01's gl_h1.xlsx: six months of a made-up general ledger, 6,000 lines in 1,412 journals.

Run in the eval's base image so the bytes repeat:
    docker run --rm -v <task dir>:/task omni-docbench-base:arm64 python3 -I /task/gen/make_fixtures.py /task/environment
Seeded (20270630). Planted: J-0417, J-0903 and J-1288 don't balance (by 90.00, 0.01 and -1,200.00, debits minus
credits); J-0656 posts J-0655 again (same date and lines); 40 lines of account 6100 have no cost centre.
Every other journal balances. Amounts are whole cents throughout.
"""
import datetime as dt
import io
import os
import random
import re
import sys
import zipfile

import openpyxl
from openpyxl.styles import Font, PatternFill

OUT = sys.argv[1]
STAMP = (2027, 7, 5, 9, 0, 0)
rng = random.Random(20270630)
JOURNALS, LINES = 1412, 6000
ACCOUNTS = [(1000, "Cash at bank", "Asset"), (1100, "Trade receivables", "Asset"), (1200, "Prepayments", "Asset"),
            (2000, "Trade payables", "Liability"), (2100, "Accruals", "Liability"), (4000, "Sales", "Revenue"),
            (4100, "Service revenue", "Revenue"), (5000, "Cost of goods sold", "Cost of sales"),
            (6000, "Salaries", "Expense"), (6100, "Travel", "Expense"), (6200, "Rent", "Expense"),
            (6300, "Software", "Expense"), (6400, "Marketing", "Expense"), (6500, "Office supplies", "Expense")]
CENTRES = [("Admin", "R. Okafor"), ("Engineering", "M. Lindqvist"), ("Finance", "P. Duarte"),
           ("Marketing", "S. Haddad"), ("Operations", "T. Nakamura"), ("Sales", "A. Brennan")]
EXPENSE = [a for a, _, t in ACCOUNTS if t == "Expense"]
USERS = ["akim", "bnoor", "cfell", "dyates"]
UNBALANCED = {417: 9000, 903: 1, 1288: -120000}  # cents
DUPLICATE = (655, 656)
EMPTY_CENTRE = 40

# Lines per journal: 2-8, summing to 6,000 over 1,412 journals.
counts = [rng.randint(2, 6) for _ in range(JOURNALS)]
while sum(counts) != LINES:
    i = rng.randrange(JOURNALS)
    if sum(counts) < LINES and counts[i] < 8:
        counts[i] += 1
    elif sum(counts) > LINES and counts[i] > 2:
        counts[i] -= 1
counts[DUPLICATE[1] - 1] = counts[DUPLICATE[0] - 1]
while sum(counts) != LINES:  # the copy changed one count: even it out elsewhere
    i = rng.randrange(JOURNALS)
    if i + 1 in DUPLICATE:
        continue
    if sum(counts) < LINES and counts[i] < 8:
        counts[i] += 1
    elif sum(counts) > LINES and counts[i] > 2:
        counts[i] -= 1
start = dt.date(2027, 1, 1)
days = sorted(start + dt.timedelta(days=rng.randrange(181)) for _ in range(JOURNALS))


def journal(n, k):
    """k lines that balance: expense or cost debits against cash or payables, or a sale."""
    kind = rng.random()
    lines = []
    if kind < 0.7:  # costs
        for _ in range(k - 1):
            acct = rng.choice(EXPENSE + [5000])
            centre = rng.choice(CENTRES)[0]
            amount = rng.randint(1500, 480000)
            if rng.random() < 0.06:  # a refund or correction
                lines.append((acct, centre, 0, amount))
            else:
                lines.append((acct, centre, amount, 0))
        net = sum(d - c for _, _, d, c in lines)
        acct = rng.choice([1000, 2000, 2100])
        lines.append((acct, "", 0, net) if net >= 0 else (acct, "", -net, 0))
    elif kind < 0.9:  # sales
        for _ in range(k - 1):
            lines.append((rng.choice([4000, 4100]), "", 0, rng.randint(5000, 900000)))
        lines.append((rng.choice([1000, 1100]), "", sum(c for *_, c in lines), 0))
    else:  # balance sheet moves
        for _ in range(k - 1):
            lines.append((rng.choice([1200, 2000, 2100]), "", rng.randint(1000, 200000), 0))
        lines.append((1000, "", 0, sum(d for _, _, d, _ in lines)))
    rng.shuffle(lines)
    return lines


entries = {}
for n in range(1, JOURNALS + 1):
    entries[n] = journal(n, counts[n - 1])
entries[DUPLICATE[1]] = list(entries[DUPLICATE[0]])
days[DUPLICATE[1] - 1] = days[DUPLICATE[0] - 1]
# A journal of costs for the duplicate, so it shows on the Summary as well.
while not any(a in EXPENSE for a, *_ in entries[DUPLICATE[0]]):
    entries[DUPLICATE[0]] = journal(DUPLICATE[0], counts[DUPLICATE[0] - 1])
    entries[DUPLICATE[1]] = list(entries[DUPLICATE[0]])
for n, cents in UNBALANCED.items():
    lines = entries[n]
    i = next(i for i, l in enumerate(lines) if l[2] > abs(cents))  # a debit large enough to move
    a, c, d, cr = lines[i]
    lines[i] = (a, c, d + cents, cr)
# 40 lines of 6100 lose their cost centre, none in the planted journals.
travel = [(n, i) for n in entries if n not in UNBALANCED and n not in DUPLICATE
          for i, l in enumerate(entries[n]) if l[0] == 6100 and l[1]]
for n, i in rng.sample(travel, EMPTY_CENTRE):
    a, _, d, c = entries[n][i]
    entries[n][i] = (a, "", d, c)

DESC = {1000: "Bank", 1100: "Invoice", 1200: "Prepaid", 2000: "Supplier", 2100: "Accrual", 4000: "Goods sold",
        4100: "Services", 5000: "Stock used", 6000: "Payroll", 6100: "Travel claim", 6200: "Office rent",
        6300: "Licence", 6400: "Campaign", 6500: "Supplies"}
wb = openpyxl.Workbook()
e = wb.active
e.title = "Entries"
e.append(["Date", "Journal", "Account", "Cost centre", "Description", "Debit", "Credit", "User"])
for c in e[1]:
    c.font, c.fill = Font(bold=True), PatternFill("solid", fgColor="DDE4EE")
for n in range(1, JOURNALS + 1):
    user = rng.choice(USERS)
    for acct, centre, d, c in entries[n]:
        e.append([days[n - 1], f"J-{n:04d}", acct, centre or None, DESC[acct], d / 100 if d else None, c / 100 if c else None,
                  user])
assert e.max_row == LINES + 1
for row in e.iter_rows(min_row=2):
    row[0].number_format = "yyyy-mm-dd"
    row[5].number_format = row[6].number_format = "#,##0.00"
for col, w in zip("ABCDEFGH", (11, 9, 9, 12, 14, 12, 12, 8)):
    e.column_dimensions[col].width = w
e.freeze_panes = "A2"
e.auto_filter.ref = f"A1:H{LINES + 1}"
a = wb.create_sheet("Accounts")
a.append(["Account", "Name", "Type"])
for row in ACCOUNTS:
    a.append(list(row))
c = wb.create_sheet("Centres")
c.append(["Cost centre", "Manager"])
for row in CENTRES:
    c.append(list(row))
for ws in (a, c):
    for cell in ws[1]:
        cell.font = Font(bold=True)
    ws.column_dimensions["B"].width = 20
wb.properties.creator = "Finance"
wb.properties.created = wb.properties.modified = dt.datetime(*STAMP)
buf = io.BytesIO()
wb.save(buf)
buf2 = io.BytesIO()  # a date cell leaves openpyxl's default format unused in the styles: save once more without it
openpyxl.load_workbook(buf).save(buf2)
src, out = zipfile.ZipFile(buf2), io.BytesIO()
with zipfile.ZipFile(out, "w", zipfile.ZIP_DEFLATED) as z:
    for info in src.infolist():
        body = src.read(info.filename)
        if info.filename == "docProps/core.xml":
            body = re.sub(rb"(<dcterms:(?:created|modified)[^>]*>)[^<]*", rb"\g<1>2027-07-05T09:00:00Z", body)
        zi = zipfile.ZipInfo(info.filename, STAMP)
        zi.compress_type, zi.external_attr = zipfile.ZIP_DEFLATED, 0o644 << 16
        z.writestr(zi, body)
with open(os.path.join(OUT, "gl_h1.xlsx"), "wb") as f:
    f.write(out.getvalue())

# What the planted facts come to, checked from the file as written.
v = openpyxl.load_workbook(os.path.join(OUT, "gl_h1.xlsx"), read_only=True)
bal, lines_of, total = {}, {}, 0
for d, j, acct, centre, _, deb, cre, _ in v["Entries"].iter_rows(min_row=2, values_only=True):
    bal[j] = bal.get(j, 0) + round((deb or 0) * 100) - round((cre or 0) * 100)
    lines_of.setdefault(j, []).append((acct, centre, deb, cre))
    total += 1
print("lines", total, "journals", len(bal), "unbalanced", {j: b / 100 for j, b in bal.items() if b})
print("J-0655 == J-0656", sorted(lines_of["J-0655"], key=str) == sorted(lines_of["J-0656"], key=str), "size", os.path.getsize(os.path.join(OUT, "gl_h1.xlsx")))
