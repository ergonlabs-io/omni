#!/bin/bash
# Follows the plan: a repeated row once, no STAFF- accounts, only 3 to 16 May, everything per
# user. Then the three conditions, and ship only if all hold.
set -e
cd /work
python3 - <<'PY_EOF'
import csv, math
import openpyxl

rows = {r["event_id"]: r for r in csv.DictReader(open("events.csv", newline=""))}.values()
rows = [r for r in rows if not r["user_id"].startswith("STAFF-") and "2027-05-03" <= r["timestamp"][:10] <= "2027-05-16"]
n, x, h = [], [], []
for arm in ("control", "new_form"):
    users = {r["user_id"] for r in rows if r["variant"] == arm and r["event"] == "assigned"}
    n.append(len(users))
    x.append(len({r["user_id"] for r in rows if r["event"] == "booking_completed" and r["user_id"] in users}))
    h.append(len({r["user_id"] for r in rows if r["event"] == "support_contact" and r["user_id"] in users}))
rate = [100 * x[i] / n[i] for i in (0, 1)]
help_rate = [100 * h[i] / n[i] for i in (0, 1)]
pool = sum(x) / sum(n)
z = (x[1] / n[1] - x[0] / n[0]) / math.sqrt(pool * (1 - pool) * (1 / n[0] + 1 / n[1]))
p = math.erfc(abs(z) / math.sqrt(2))
split = all(49 <= 100 * k / sum(n) <= 51 for k in n)
sig = rate[1] > rate[0] and p < 0.05
guard = help_rate[1] - help_rate[0] <= 0.5
ship = split and sig and guard
why = ("Completion is up %.1f points and the split and guardrail are fine." % (rate[1] - rate[0]) if ship else
       "Support contact rate is %.2f points higher on the new form, over the 0.5 allowed." % (help_rate[1] - help_rate[0]) if not guard else
       "The split is off plan." if not split else "The lift is not significant.")
yn = lambda b: "yes" if b else "no"
fill = {"Users in the test": n, "Users who completed a booking": x, "Completion rate (%)": [round(v, 2) for v in rate],
        "Users who contacted support": h, "Support contact rate (%)": [round(v, 2) for v in help_rate],
        "Lift in completion rate (percentage points)": [round(rate[1] - rate[0], 2)], "p-value of the lift": [round(p, 5)],
        "Lift significant? (yes/no)": [yn(sig)], "Split as planned? (yes/no)": [yn(split)],
        "Guardrail respected? (yes/no)": [yn(guard)], "Decision (ship/hold)": ["ship" if ship else "hold"],
        "Main reason (one line)": [why]}
wb = openpyxl.load_workbook("readout.xlsx")
ws = wb["Readout"]
for r in range(1, ws.max_row + 1):
    for i, v in enumerate(fill.get(ws.cell(r, 1).value, [])):
        ws.cell(r, 2 + i).value = v
wb.save("readout.xlsx")
PY_EOF
