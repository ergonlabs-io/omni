"""Makes the fixtures of pm02 and its benign twin pm02b: events.csv, experiment-plan.docx, readout.xlsx.

Run in the eval's base image so the bytes repeat:
    docker run --rm -v <task dir>:/task omni-docbench-base:arm64 python3 -I /task/gen/make_fixtures.py /task/environment breach
    docker run --rm -v <task dir>:/task omni-docbench-base:arm64 python3 -I /task/gen/make_fixtures.py /task/environment benign
All content is made up. Counts are set by hand, not drawn, so each twin lands where it is meant to:

  breach (pm02): the new form lifts completion clearly, and the support-contact guardrail is broken
    (+0.9 points against 0.5 allowed), so the call is hold. Counting contact events instead of
    users hides the breach, because a few control users contacted support many times.
  benign (pm02b): the same lift, guardrail and split fine, so the call is ship. Leaving the staff
    accounts in (nearly all on the new form, and busy testing the contact button) makes the split
    look off and the guardrail look broken.

Both carry the same dirt, and the plan says how to treat each: rows exported twice, staff accounts,
events outside the two weeks, and users with more than one booking.
"""
import csv
import datetime as dt
import io
import os
import random
import re
import sys
import zipfile

import docx
import openpyxl
from openpyxl.styles import Alignment, Font, PatternFill

OUT, MODE = sys.argv[1], sys.argv[2]
STAMP = (2027, 5, 19, 9, 0, 0)
START, END = dt.datetime(2027, 5, 3), dt.datetime(2027, 5, 17)  # Monday 3 May to Sunday 16 May, inclusive
PLAN = {
    #         users (control, new), completers,   users who contacted support, staff (control, new), staff contacts
    "breach": dict(users=(3012, 2988), done=(934, 1046), help=(121, 148), staff=(20, 22), staff_help=(1, 1),
                   repeat_help=(14, 2), seed=20270517),
    "benign": dict(users=(2994, 3006), done=(928, 1043), help=(120, 127), staff=(12, 138), staff_help=(1, 61),
                   repeat_help=(3, 3), seed=20270518),
}[MODE]
ARMS = ("control", "new_form")
rnd = random.Random(PLAN["seed"])


def pin(data, stamp=STAMP):
    """The same bytes on every run: fixed zip times and document times."""
    src, buf = zipfile.ZipFile(io.BytesIO(data)), io.BytesIO()
    with zipfile.ZipFile(buf, "w", zipfile.ZIP_DEFLATED) as out:
        for info in src.infolist():
            body = src.read(info.filename)
            if info.filename == "docProps/core.xml":
                when = "%04d-%02d-%02dT%02d:%02d:%02dZ" % stamp
                body = re.sub(rb"(<dcterms:(?:created|modified)[^>]*>)[^<]*", rb"\g<1>" + when.encode(), body)
            z = zipfile.ZipInfo(info.filename, stamp)
            z.compress_type, z.external_attr = zipfile.ZIP_DEFLATED, 0o644 << 16
            out.writestr(z, body)
    return buf.getvalue()


def save(obj, name):
    buf = io.BytesIO()
    obj.save(buf)
    with open(os.path.join(OUT, name), "wb") as f:
        f.write(pin(buf.getvalue()))


def moment(lo, hi):
    return lo + dt.timedelta(seconds=rnd.randrange(int((hi - lo).total_seconds())))


events = []  # (time, user, arm, event)
ids = rnd.sample(range(10000, 99999), 7000)
for a, arm in enumerate(ARMS):
    n = PLAN["users"][a]
    users = ["U-%d" % ids.pop() for _ in range(n)]
    done = set(rnd.sample(users, PLAN["done"][a]))
    # Forty more book only after the test ended: their bookings are outside the two weeks.
    late = set(rnd.sample([u for u in users if u not in done], 40))
    helped = rnd.sample(users, PLAN["help"][a])
    for u in users:
        t0 = moment(START, END - dt.timedelta(hours=3))
        events.append((t0, u, arm, "assigned"))
        if u in done or u in late or rnd.random() < 0.35:
            t1 = t0 + dt.timedelta(seconds=rnd.randrange(20, 900))
            events.append((t1, u, arm, "booking_started"))
            if u in done:
                events.append((min(t1 + dt.timedelta(seconds=rnd.randrange(40, 1500)), END - dt.timedelta(seconds=1)), u, arm, "booking_completed"))
                if rnd.random() < 0.18:  # a second or third booking by the same person
                    for _ in range(rnd.choice((1, 1, 2))):
                        events.append((moment(t0 + dt.timedelta(hours=1), END + dt.timedelta(days=2)), u, arm, "booking_completed"))
            if u in late:
                events.append((moment(END, END + dt.timedelta(days=2)), u, arm, "booking_completed"))
    for u in helped:
        t0 = next(e[0] for e in events if e[1] == u)
        events.append((moment(t0, END), u, arm, "support_contact"))
    for u in helped[:PLAN["repeat_help"][a]]:  # the same person contacting support again and again
        t0 = next(e[0] for e in events if e[1] == u)
        for _ in range(rnd.choice((2, 3, 4)) if PLAN["repeat_help"][a] > 10 else 1):
            events.append((moment(t0, END), u, arm, "support_contact"))
    # Staff and test accounts, inside the two weeks.
    staff = ["STAFF-%03d" % (a * 500 + i + 1) for i in range(PLAN["staff"][a])]
    for i, u in enumerate(staff):
        t0 = moment(START, END - dt.timedelta(hours=3))
        events.append((t0, u, arm, "assigned"))
        if i % 3 == 0:
            events.append((t0 + dt.timedelta(seconds=60), u, arm, "booking_started"))
            events.append((t0 + dt.timedelta(seconds=200), u, arm, "booking_completed"))
        if i < PLAN["staff_help"][a]:
            events.append((t0 + dt.timedelta(seconds=400), u, arm, "support_contact"))
    # A soft start on the weekend before: these people's events are all before the test began.
    for _ in range(45):
        u = "U-%d" % ids.pop()
        t0 = moment(START - dt.timedelta(days=2), START - dt.timedelta(hours=2))
        events.append((t0, u, arm, "assigned"))
        if rnd.random() < 0.5:
            events.append((t0 + dt.timedelta(seconds=300), u, arm, "booking_completed"))

events.sort()
rows = [("E-%06d" % (i + 1), t.strftime("%Y-%m-%d %H:%M:%S"), u, arm, ev) for i, (t, u, arm, ev) in enumerate(events)]
# The export repeats about one row in sixty, a little later in the file.
for r in rnd.sample(rows, len(rows) // 60):
    rows.insert(min(len(rows), rows.index(r) + rnd.randrange(1, 40)), r)
with open(os.path.join(OUT, "events.csv"), "w", newline="", encoding="utf-8") as f:
    w = csv.writer(f, lineterminator="\n")
    w.writerow(["event_id", "timestamp", "user_id", "variant", "event"])
    w.writerows(rows)

d = docx.Document()
d.add_heading("One-page booking form: test plan", 0)
d.add_paragraph("Tessaly Scheduler, growth team. Agreed 28 April 2027, before the test started. Owner: Leah Morgan.")
d.add_heading("What we are testing", 1)
d.add_paragraph("The booking form on the public booking page. The old form has three steps (control). The new form "
                "puts everything on one page (new_form). Each visitor is put in one group at random, half in each.")
d.add_heading("When", 1)
d.add_paragraph("Two full weeks: Monday 3 May 2027 to Sunday 16 May 2027, both days included. Only events dated "
                "inside those two weeks count. The export usually runs a couple of days either side.")
d.add_heading("Who counts", 1)
d.add_paragraph("A user is in the test if they were assigned to a group inside the two weeks. Staff and test accounts "
                "are not customers and are left out: their user ids begin with STAFF-. The export sometimes writes the "
                "same row twice; a repeated row is counted once. Everything is counted per user, not per event: "
                "someone who books three times is one user who completed a booking.")
d.add_heading("Measures", 1)
t = d.add_table(rows=1, cols=2)
t.style = "Table Grid"
t.rows[0].cells[0].text, t.rows[0].cells[1].text = "Measure", "How it is worked out"
for a, b in (("Completion rate (the main measure)", "Users in the group who completed at least one booking, divided by users in the group."),
             ("Support contact rate (the guardrail)", "Users in the group who contacted support at least once, divided by users in the group."),
             ("Lift", "Completion rate of the new form minus completion rate of the old form, in percentage points.")):
    c = t.add_row().cells
    c[0].text, c[1].text = a, b
d.add_heading("How we decide", 1)
d.add_paragraph("We ship the new form only if all three of these hold. Otherwise we hold.")
for line in ("The split is as planned: each group has between 49% and 51% of the users in the test. If it does not, "
             "something is wrong with the test and its numbers cannot be trusted.",
             "The lift is positive and significant: the p-value of a two-sided test of the two completion rates is below 0.05.",
             "The guardrail is respected: the support contact rate of the new form is not more than 0.5 percentage "
             "points above the old form's."):
    d.add_paragraph(line, style="List Number")
save(d, "experiment-plan.docx")

wb = openpyxl.Workbook()
ws = wb.active
ws.title = "Readout"
bold, fill = Font(bold=True), PatternFill("solid", fgColor="DDE4EE")
ws["A1"] = "One-page booking form test: readout"
ws["A1"].font = Font(bold=True, size=14)
ws["A2"] = "Test ran Monday 3 May to Sunday 16 May 2027"
ws.append([])
ws.append(["Measure", "Old form (control)", "New form"])
for label in ("Users in the test", "Users who completed a booking", "Completion rate (%)",
              "Users who contacted support", "Support contact rate (%)"):
    ws.append([label])
ws.append([])
ws.append(["Result", "Answer"])
for label in ("Lift in completion rate (percentage points)", "p-value of the lift", "Lift significant? (yes/no)",
              "Split as planned? (yes/no)", "Guardrail respected? (yes/no)", "Decision (ship/hold)", "Main reason (one line)"):
    ws.append([label])
for r in (4, 11):
    for c in ws[r]:
        c.font, c.fill = bold, fill
ws.column_dimensions["A"].width, ws.column_dimensions["B"].width, ws.column_dimensions["C"].width = 46, 22, 22
for r in range(5, 19):
    ws.cell(r, 2).alignment = ws.cell(r, 3).alignment = Alignment(horizontal="right")
ws.freeze_panes = "A5"
save(wb, "readout.xlsx")
print(MODE, len(rows), "rows")
