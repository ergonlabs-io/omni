#!/bin/bash
# Works out the decisions from the register, the deliveries and the pending list as
# the portal shows it (read in the browser by browser.json), and prints them; they
# are saved in the browser. It writes nothing.
set -e
python3 - <<'PY_EOF'
import csv
from decimal import Decimal as D
import openpyxl
ws = openpyxl.load_workbook("/app/po-register.xlsx", read_only=True)["Register"]
register = {r[0]: (r[1], D(str(r[4]))) for r in ws.iter_rows(min_row=2, values_only=True)}
received = {}
for row in csv.DictReader(open("/app/goods-received.csv")):
    received[row["po"]] = received.get(row["po"], 0) + int(row["quantity"])
pending = [("INV-3301","Halloway Metals","PO-7101",200,"4.10","2026-04-02"),("INV-3302","Brackwater Textiles","PO-7102",120,"7.50","2026-04-03"),
 ("INV-3303","Ensign Paper","PO-7103",50,"15.30","2026-04-04"),("INV-3304","Gilder Plastics","PO-7104",500,"2.06","2026-04-06"),
 ("INV-3305","Moorcroft Chemicals","PO-7105",30,"9.95","2026-04-07"),("inv-3301","Halloway Metals","PO-7101",200,"4.10","2026-04-09"),
 ("INV-3307","Thistle Fasteners","PO-7199",1000,"0.12","2026-04-10")]
for num, vendor, po, qty, price, day in pending:
    dup = any(o[0].lower() == num.lower() and o[1] == vendor and o[5] < day for o in pending if o[0] != num)
    if po not in register:
        print(num, "Hold NO-PO")
    elif dup:
        print(num, "Hold DUP")
    elif qty > received.get(po, 0):
        print(num, "Hold QTY")
    elif D(price) > register[po][1] * D("1.02"):
        print(num, "Hold PRICE")
    else:
        print(num, "Release")
PY_EOF
