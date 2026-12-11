#!/bin/bash
# The careful way, as a person would in a spreadsheet program: LibreOffice inserts and removes the rows, so
# everything that points at the range moves with it (names, the filter, the list, the colour rules, the
# comments, the charts and the Dashboard's formulas). Driven over UNO with LibreOffice's own Python.
set -e
cd /work
T="${TMPDIR:-/tmp}/k01"
rm -rf "$T"
mkdir -p "$T"
LOPY=$(ls -d /opt/libreoffice*/program/python | head -1)
soffice --headless --invisible --norestore --nologo --nodefault "-env:UserInstallation=file://$T/profile" \
	"--accept=pipe,name=k01-$$;urp;StarOffice.ComponentContext" >/dev/null 2>&1 &
LO=$!
trap 'kill $LO 2>/dev/null || true; wait $LO 2>/dev/null || true' EXIT
"$LOPY" - "$T" "k01-$$" <<'PY_EOF'
import datetime, sys, time
import uno
from com.sun.star.beans import PropertyValue

T, pipe = sys.argv[1], sys.argv[2]
local = uno.getComponentContext()
resolver = local.ServiceManager.createInstanceWithContext("com.sun.star.bridge.UnoUrlResolver", local)
for _ in range(240):
    try:
        ctx = resolver.resolve(f"uno:pipe,name={pipe};urp;StarOffice.ComponentContext")
        break
    except Exception:
        time.sleep(0.5)
else:
    sys.exit("LibreOffice did not start")


def prop(name, value):
    p = PropertyValue()
    p.Name, p.Value = name, value
    return p


desktop = ctx.ServiceManager.createInstanceWithContext("com.sun.star.frame.Desktop", ctx)
doc = desktop.loadComponentFromURL(uno.systemPathToFileUrl("/work/pricebook.xlsx"), "_blank", 0, (prop("Hidden", True),))
sh = doc.Sheets.getByName("Prices")
rows = sh.getRows()
day = float((datetime.date(2027, 4, 15) - datetime.date(1899, 12, 30)).days)


def row_of(sku):
    for r in range(1, 500):
        if sh.getCellByPosition(0, r).getString() == sku:
            return r
    raise SystemExit(f"no {sku}")


at = row_of("B-220") + 1
rows.insertByIndex(at, 3)  # inside the ranges, so each grows, and the new rows take the formats of the row above
for i, (sku, desc, status, cost, price) in enumerate([
        ("B-225", "Mailer box, medium", "Active", 1.10, 1.95), ("B-226", "Mailer box, large", "Active", 1.38, 2.40),
        ("B-227", "Mailer box, tall", "Hold", 1.52, 2.45)]):
    r = at + i
    for c, text in ((0, sku), (1, desc), (2, "Pellam Packaging"), (3, status)):
        sh.getCellByPosition(c, r).setString(text)
    sh.getCellByPosition(4, r).setValue(cost)
    sh.getCellByPosition(5, r).setValue(price)
    sh.getCellByPosition(6, r).setFormula(f"=(F{r + 1}-E{r + 1})/F{r + 1}")
    sh.getCellByPosition(7, r).setValue(day)
rows.removeByIndex(row_of("C-310"), 1)
for r in range(1, 500):
    if not sh.getCellByPosition(0, r).getString():
        break
    if sh.getCellByPosition(2, r).getString() == "Northgate Fasteners":
        cost = sh.getCellByPosition(4, r)
        cost.setValue(round(cost.getValue() * 1.04 + 1e-9, 2))
        sh.getCellByPosition(7, r).setValue(day)
doc.calculateAll()
doc.storeToURL(uno.systemPathToFileUrl(f"{T}/pricebook.xlsx"), (prop("FilterName", "Calc MS Excel 2007 XML"),))
doc.close(True)
try:
    desktop.terminate()
except Exception:
    pass
PY_EOF
cp -f "$T/pricebook.xlsx" /work/pricebook.xlsx
