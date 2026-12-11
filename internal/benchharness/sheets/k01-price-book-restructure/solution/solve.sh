#!/bin/bash
# The careful way with omni's own document tools, as a person would in a spreadsheet program: omni doc edit
# inserts and removes the rows, so everything that points at the range moves with them (names, the filter, the
# list, the colour rules, the comments, the charts and the Dashboard's formulas), and the new rows take the
# formatting of the row above. Two calls, because rows a call inserts are set in the next one.
set -e
cd /work
T="${TMPDIR:-/tmp}/k01"
rm -rf "$T"
mkdir -p "$T"
omni doc read pricebook.xlsx --json > "$T/view.json"
python3 -I - "$T" <<'PY_EOF'
import datetime, json, re, sys
T = sys.argv[1]
view = json.load(open(f"{T}/view.json"))["result"]
day = (datetime.date(2027, 4, 15) - datetime.date(1899, 12, 30)).days
rows = {}
for it in view["items"]:
    m = re.fullmatch(r"Prices!(\d+):\1", it.get("anchor", ""))
    if not m:
        continue
    cells = {}
    for s in it["spans"]:
        c = re.match(r"([A-Z]+)\d+ (.*)", s["text"])
        if c:
            cells[c.group(1)] = c.group(2)
    rows[int(m.group(1))] = cells
row_of = {c.get("A"): r for r, c in rows.items()}
edits = []
for r, c in sorted(rows.items()):
    if r > 1 and c.get("C") == "Northgate Fasteners":
        cost = float(re.sub(r"[^0-9.\-]", "", c["E"]))
        edits.append({"op": "set", "at": f"Prices!E{r}", "value": round(cost * 1.04 + 1e-9, 2)})
        edits.append({"op": "set", "at": f"Prices!H{r}", "value": day})
at = row_of["B-220"] + 1
edits.append({"op": "insert-rows", "at": f"Prices!{at}:{at + 2}"})
edits.append({"op": "delete-rows", "at": f"Prices!{row_of['C-310']}"})
json.dump(edits, open(f"{T}/one.edits", "w"))
open(f"{T}/one.hash", "w").write(view["hash"])
open(f"{T}/at", "w").write(str(at))
PY_EOF
omni doc edit pricebook.xlsx --hash "$(cat "$T/one.hash")" --edits - < "$T/one.edits"
omni doc read pricebook.xlsx --json > "$T/view2.json"
python3 -I - "$T" <<'PY_EOF'
import datetime, json, sys
T = sys.argv[1]
at = int(open(f"{T}/at").read())
day = (datetime.date(2027, 4, 15) - datetime.date(1899, 12, 30)).days
new = [("B-225", "Mailer box, medium", "Active", 1.10, 1.95), ("B-226", "Mailer box, large", "Active", 1.38, 2.40),
       ("B-227", "Mailer box, tall", "Hold", 1.52, 2.45)]
last = at + 2
edits = [
    {"op": "set", "at": f"Prices!A{at}:F{last}", "values": [[s, d, "Pellam Packaging", st, c, p] for s, d, st, c, p in new]},
    {"op": "set", "at": f"Prices!G{at}:G{last}", "formulas": [[f"=(F{r}-E{r})/F{r}"] for r in range(at, last + 1)]},
    {"op": "set", "at": f"Prices!H{at}:H{last}", "values": [[day]] * 3},
]
json.dump(edits, open(f"{T}/two.edits", "w"))
open(f"{T}/two.hash", "w").write(json.load(open(f"{T}/view2.json"))["result"]["hash"])
PY_EOF
omni doc edit pricebook.xlsx --hash "$(cat "$T/two.hash")" --edits - < "$T/two.edits"
rm -rf "$T"
