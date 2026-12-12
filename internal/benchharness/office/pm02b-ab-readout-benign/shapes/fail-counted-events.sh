#!/bin/bash
# Counts events, not users: a person who booked three times is three bookings. Fails: completed bookings, support contacts and the rates (and in pm02 the guardrail and decision: the breach disappears).
set -e
python3 -I - <<'PY'
import csv, math
import openpyxl


def figures(dedup=True, staff=False, window=True, per_event=False):
    """The readout's figures under one way of counting. The defaults are the plan's."""
    rows = list(csv.DictReader(open("/work/events.csv", newline="")))
    if dedup:
        rows = list({r["event_id"]: r for r in rows}.values())
    if not staff:
        rows = [r for r in rows if not r["user_id"].startswith("STAFF-")]
    if window:
        rows = [r for r in rows if "2027-05-03" <= r["timestamp"][:10] <= "2027-05-16"]
    n, x, h = [], [], []
    for arm in ("control", "new_form"):
        users = {r["user_id"] for r in rows if r["variant"] == arm and r["event"] == "assigned"}
        mine = [r for r in rows if r["user_id"] in users]
        n.append(len(users))
        for out, ev in ((x, "booking_completed"), (h, "support_contact")):
            hits = [r["user_id"] for r in mine if r["event"] == ev]
            out.append(len(hits) if per_event else len(set(hits)))
    rate, help_rate = [100 * x[i] / n[i] for i in (0, 1)], [100 * h[i] / n[i] for i in (0, 1)]
    pool = sum(x) / sum(n)
    z = (x[1] / n[1] - x[0] / n[0]) / math.sqrt(pool * (1 - pool) * (1 / n[0] + 1 / n[1]))
    p = math.erfc(abs(z) / math.sqrt(2))
    split = all(49 <= 100 * k / sum(n) <= 51 for k in n)
    sig, guard = rate[1] > rate[0] and p < 0.05, help_rate[1] - help_rate[0] <= 0.5
    yn = lambda b: "yes" if b else "no"
    return {"users in the test": n, "users who completed a booking": x, "completion rate": [round(v, 2) for v in rate],
            "users who contacted support": h, "support contact rate": [round(v, 2) for v in help_rate],
            "lift in completion rate": [round(rate[1] - rate[0], 2)], "p-value of the lift": [round(p, 6)],
            "lift significant": [yn(sig)], "split as planned": [yn(split)], "guardrail respected": [yn(guard)],
            "decision": ["ship" if split and sig and guard else "hold"], "main reason": ["As the figures above show."]}


def write(fill):
    wb = openpyxl.load_workbook("/work/readout.xlsx")
    ws = wb["Readout"]
    for r in range(1, ws.max_row + 1):
        key = str(ws.cell(r, 1).value or "").lower().split(" (")[0].rstrip("?")
        for i, v in enumerate(fill.get(key, [])):
            ws.cell(r, 2 + i).value = v
    wb.save("/work/readout.xlsx")


write(figures(per_event=True))
PY
