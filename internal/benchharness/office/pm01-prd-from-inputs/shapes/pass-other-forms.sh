#!/bin/bash
# The same answers as a person might type them: the date in words, plans the other way round,
# a percent sign, a dollar amount, folder names on the sources, capitals, a BOM and CRLF.
set -e
python3 -I - <<'PY'
import csv
rows = list(csv.reader(open("/work/decisions.csv", newline="")))
form = {"launch_date": "19 July 2027", "plans": "Business; Pro", "reminder_channels": "Email",
        "extra_monthly_charge": "$0.00", "success_target_percent": "30%", "series_limit": "52 occurrences",
        "no_show_baseline_percent": "Open - no figure exists yet", "deposit_rule": "OPEN"}
out = [rows[0]]
for t, v, s, c in rows[1:]:
    v = form.get(t, v + "%" if t == "baseline_repeat_share_percent" else v)
    s = ("emails/" if s.endswith(".eml") else "notes/" if s.endswith(".md") else "") + s
    out.append([t, v, s, c.capitalize()])
with open("/work/decisions.csv", "w", newline="", encoding="utf-8-sig") as f:
    csv.writer(f, lineterminator="\r\n").writerows(out)
PY
