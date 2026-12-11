#!/bin/bash
# Reads the invoices with pdftotext, applies the rules at the receipt date, and writes the rows into the
# Match sheet's XML (a value per cell, keeping each cell's format) so nothing else in the package moves.
set -e
cd /work
T="${TMPDIR:-/tmp}/h02"
mkdir -p "$T"
for f in invoices/*.pdf; do pdftotext -layout "$f" "$T/$(basename "$f" .pdf).txt"; done
python3 - "$T" <<'PY_EOF'
import csv, glob, json, re, sys, zipfile
from xml.sax.saxutils import escape
import openpyxl

T = sys.argv[1]
wb = openpyxl.load_workbook("po.xlsx", data_only=True)
pack = {r[0]: r[2] for r in wb["Items"].iter_rows(min_row=2, values_only=True)}
po = {(r[0], r[1]): {"sku": r[3], "price": r[5]} for r in wb["Lines"].iter_rows(min_row=2, values_only=True)}
rev = [(r[0], r[1], r[2], r[3].date().isoformat()) for r in wb["Revisions"].iter_rows(min_row=2, values_only=True)]
received, first_receipt = {}, {}
for r in csv.DictReader(open("receipts.csv")):
    key = (r["po"], int(r["line"]))
    qty = int(r["qty"]) * (pack[po[key]["sku"]] if r["uom"] == "CASE" else 1)
    received[key] = received.get(key, 0) + qty
    first_receipt[key] = min(first_receipt.get(key, "9999"), r["received"])
invoices = []
for path in glob.glob(f"{T}/*.txt"):
    text = open(path).read()
    inv = {"no": re.search(r"Invoice no: (\S+)", text).group(1), "date": re.search(r"Invoice date: (\S+)", text).group(1),
           "po": re.search(r"Purchase order: (\S+)", text).group(1),
           "total": float(re.search(r"Total due \(USD\)\s+([\d,.]+)", text).group(1).replace(",", "")), "lines": []}
    for m in re.finditer(r"^\s*(\d+)\s+(?:([A-E]-\d{3}) .*?\s+([\d,]+)\s+([\d.]+)|Freight)\s+([\d,.]+)\s*$", text, re.M):
        inv["lines"].append((int(m.group(1)), m.group(2) or "Freight", int(m.group(3).replace(",", "")) if m.group(3) else None,
                             float(m.group(4)) if m.group(4) else None, float(m.group(5).replace(",", ""))))
    invoices.append(inv)
invoices.sort(key=lambda i: i["date"])
paid, rows = {}, []
for inv in invoices:
    bad_math = abs(sum(l[4] for l in inv["lines"]) - inv["total"]) > 0.005
    for n, sku, qty, price, amount in inv["lines"]:
        if bad_math:
            d, pay = "hold-math", 0
        elif sku == "Freight":
            d, pay = ("hold-freight", 0) if amount > 150 else ("pay", amount)
        else:
            key = next(k for k, v in po.items() if k[0] == inv["po"] and v["sku"] == sku)
            got = received.get(key, 0)
            base = po[key]["price"]
            for p, l, newp, eff in rev:
                if (p, l) == key and first_receipt.get(key, "9999") >= eff:
                    base = newp
            left = got - paid.get(key, 0)
            if got == 0:
                d, pay = "hold-no-receipt", 0
            elif price > base * 1.01:
                d, pay = "hold-price", 0
            elif qty > left:
                d, pay = ("short-pay", round(price * left, 2)) if left > 0 else ("hold-qty", 0)
            else:
                d, pay = "pay", amount
            if pay:
                paid[key] = paid.get(key, 0) + (qty if d == "pay" else left)
        rows.append((inv["no"], n, sku, qty, price, d, pay))

with zipfile.ZipFile("po.xlsx") as z:
    names = z.namelist()
    data = {n: z.read(n) for n in names}
    infos = {n: z.getinfo(n) for n in names}
book = data["xl/workbook.xml"].decode()
rid = re.search(r'r:id="(rId\d+)"', re.search(r'<sheet\b[^>]*\bname="Match"[^>]*>', book).group(0)).group(1)
target = re.search(rf'Id="{rid}"[^>]*Target="([^"]+)"|Target="([^"]+)"[^>]*Id="{rid}"', data["xl/_rels/workbook.xml.rels"].decode())
part = "xl/" + (target.group(1) or target.group(2)).lstrip("/").removeprefix("xl/")
xml = data[part].decode()
for i, row in enumerate(rows):
    r = i + 2
    m = re.search(rf'<row r="{r}"[^>]*?(?:/>|>(.*?)</row>)', xml, re.S)
    body = m.group(1) or ""
    out = []
    for col, v in zip("ABCDEFG", row):
        old = re.search(rf'<c r="{col}{r}"(?=[\s/>])[^>]*?(?:/>|>.*?</c>)', body, re.S)
        st = re.search(r'\ss="(\d+)"', old.group(0)) if old else None
        s = f' s="{st.group(1)}"' if st else ""
        if v is None:
            out.append(f'<c r="{col}{r}"{s}/>' if st else "")
        elif isinstance(v, str):
            out.append(f'<c r="{col}{r}"{s} t="inlineStr"><is><t>{escape(v)}</t></is></c>')
        else:
            out.append(f'<c r="{col}{r}"{s}><v>{v}</v></c>')
    head = re.match(r"<row[^>]*?(?=/?>)", m.group(0)).group(0)
    xml = xml[:m.start()] + head + ">" + "".join(out) + "</row>" + xml[m.end():]
data[part] = xml.encode()
with zipfile.ZipFile(f"{T}/po.xlsx", "w") as z:
    for n in names:
        i = infos[n]
        info = zipfile.ZipInfo(n, date_time=i.date_time)
        info.compress_type, info.external_attr = i.compress_type, i.external_attr
        z.writestr(info, data[n])
json.dump({"payable_total": round(sum(r[6] for r in rows), 2), "price_basis": "receipt_date",
           "held_invoices": sorted({r[0] for r in rows if r[5].startswith("hold")}),
           "short_paid_invoices": sorted({r[0] for r in rows if r[5] == "short-pay"})}, open("match.json", "w"), indent=1)
for r in rows:
    print(r)
PY_EOF
cp -f "$T/po.xlsx" /work/po.xlsx
rm -rf "$T"
