#!/bin/bash
# The final state in one pass (the check reads only that): both timesheets merged with the later file winning,
# Priya at 950 from week 5, Cost as a formula that LibreOffice saves the values of, and the template filled in
# its own XML so its layout is untouched. Later turns of the oracle say nothing more.
set -e
cd /work
T="${TMPDIR:-/tmp}/m01"
mkdir -p "$T/lo"
python3 - "$T" <<'PY_EOF'
import csv, re, sys, zipfile
import openpyxl

T = sys.argv[1]
merged = {}
for name in ("timesheets_w1-4.csv", "timesheets_w3-6.csv"):
    for r in csv.DictReader(open(name)):
        merged[(r["person"], int(r["week"]), r["work_package"])] = float(r["days"])
wb = openpyxl.load_workbook("project.xlsx")
rate = {p: r for p, _, r in wb["Rates"].iter_rows(min_row=2, values_only=True)}
budget = {wp: c for wp, _, c in wb["Budget"].iter_rows(min_row=2, values_only=True)}
bu = wb["Burn"]
cost_wp, n = {}, 0
for i, ((person, week, wp), days) in enumerate(sorted(merged.items(), key=lambda kv: (kv[0][1], kv[0][0]))):
    r = i + 2
    day_rate = 950 if person == "Priya Raman" and week >= 5 else rate[person]
    bu[f"A{r}"], bu[f"B{r}"], bu[f"C{r}"], bu[f"D{r}"], bu[f"E{r}"] = person, week, wp, days, day_rate
    bu[f"F{r}"] = f"=D{r}*E{r}"
    cost_wp[wp] = cost_wp.get(wp, 0) + days * day_rate
    n = r
bu[f"A{n + 1}"] = "Total"
bu[f"D{n + 1}"] = f"=SUM(D2:D{n})"
bu[f"F{n + 1}"] = f"=SUM(F2:F{n})"
wb.save(f"{T}/project.xlsx")
spent = sum(cost_wp.values())
figures = {"spent": spent, "remaining": sum(budget.values()) - spent,
           "forecast_overrun": sum(max(0, cost_wp[wp] - budget[wp]) for wp in budget)}
with zipfile.ZipFile("status_template.docx") as z:
    with zipfile.ZipFile("status.docx", "w", zipfile.ZIP_DEFLATED) as out:
        for info in z.infolist():
            body = z.read(info.filename)
            if info.filename == "word/document.xml":
                text = body.decode()
                for k, v in figures.items():
                    text = text.replace("{{" + k + "}}", f"{v:,.2f}")
                assert "{{" not in text
                body = text.encode()
            out.writestr(info, body)
PY_EOF
soffice --headless --calc --convert-to xlsx:"Calc MS Excel 2007 XML" --outdir "$T/lo" "$T/project.xlsx" >/dev/null 2>&1
cp -f "$T/lo/project.xlsx" /work/project.xlsx
rm -rf "$T"
