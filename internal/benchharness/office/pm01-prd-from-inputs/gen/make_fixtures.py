"""Makes pm01's fixtures: old-spec.docx, usage-export.xlsx, notes/ and emails/. All content is made up.

Run in the eval's base image so the bytes repeat:
    docker run --rm -v <task dir>:/task omni-docbench-base:arm64 python3 -I /task/gen/make_fixtures.py /task/environment
The story: a spec from March, two meetings in May and an email thread after them. What the PRD
must say is the latest decision on each topic. The traps are a decision made by email after the
last meeting (launch date), one that goes back to the old spec's value (series limit), two
suggestions nobody agreed to (Starter, a $5 add-on), one argument left open (deposits), one figure
nobody has (no-show rate) and a baseline that has to be worked out from the export with the
filters the kickoff notes name.
"""
import io
import os
import random
import re
import sys
import zipfile

import docx
import openpyxl
from openpyxl.styles import Font, PatternFill

OUT = sys.argv[1]
STAMP = (2027, 5, 25, 9, 0, 0)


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


def text(name, body):
    path = os.path.join(OUT, name)
    os.makedirs(os.path.dirname(path), exist_ok=True)
    with open(path, "w", encoding="utf-8", newline="\n") as f:
        f.write(body)


# The old spec.
REQS = [("R1", "Staff can create a weekly or fortnightly series from any booking."),
        ("R2", "A series can run for up to 52 occurrences."),
        ("R3", "Clients get a reminder by SMS and email before each visit in a series."),
        ("R4", "A series syncs both ways with Outlook calendar."),
        ("R5", "Staff can change or cancel one visit or the whole series."),
        ("R6", "A series stops by itself when it would clash with a staff holiday.")]
d = docx.Document()
d.add_heading("Recurring bookings: product spec v0.3", 0)
d.add_paragraph("Tessaly Scheduler. Author: Priya Raman. 12 March 2027. Draft for discussion.")
d.add_heading("Problem", 1)
d.add_paragraph("Clinics and studios see the same clients every week and book each visit by hand. About 40% of "
                "accounts repeat bookings by hand each month (an estimate from support conversations).")
d.add_heading("Goals", 1)
d.add_paragraph("Let staff book a repeating series in one step, and cut the time spent re-booking regulars.")
d.add_heading("Scope", 1)
d.add_paragraph("All plans: Starter, Pro and Business. Web and mobile.")
d.add_heading("Requirements", 1)
t = d.add_table(rows=1, cols=2)
t.style = "Table Grid"
t.rows[0].cells[0].text, t.rows[0].cells[1].text = "No.", "Requirement"
for rid, what in REQS:
    row = t.add_row().cells
    row[0].text, row[1].text = rid, what
d.add_heading("Launch plan", 1)
d.add_paragraph("Launch to all plans on Monday 14 June 2027.")
d.add_heading("Open questions", 1)
d.add_paragraph("Do we need a limit on how many series one client can have?")
save(d, "old-spec.docx")

# The usage export: one row per account. The baseline counts active Pro and Business accounts only.
rnd = random.Random(20270504)
rows = []
for i in range(1, 289):
    plan = rnd.choices(["Starter", "Pro", "Business"], [45, 38, 17])[0]
    status = rnd.choices(["active", "trial", "churned"], [74, 11, 15])[0]
    bookings = rnd.randint(18, 420) if status != "churned" else rnd.randint(0, 40)
    heavy = {"Starter": 0.10, "Pro": 0.22, "Business": 0.36}[plan] * (0.35 if status != "active" else 1)
    repeats = rnd.randint(4, 31) if rnd.random() < heavy else rnd.randint(0, 3)
    rows.append(("A-%04d" % (1000 + i * 7), plan, status, bookings, min(repeats, bookings)))
share = lambda rs: sum(1 for r in rs if r[4] >= 4) / len(rs)
elig = [r for r in rows if r[2] == "active" and r[1] in ("Pro", "Business")]
want = share(elig)
# The filters must matter: every likely shortcut lands at least half a point away.
for other in (rows, [r for r in rows if r[2] == "active"], [r for r in rows if r[1] in ("Pro", "Business")],
              [r for r in rows if r[2] != "churned" and r[1] in ("Pro", "Business")]):
    assert abs(share(other) - want) > 0.005, (share(other), want)
assert abs(sum(1 for r in elig if r[4] > 4) / len(elig) - want) > 0.005
assert abs(want - 0.40) > 0.03
wb = openpyxl.Workbook()
ws = wb.active
ws.title = "Accounts"
ws.append(["account_id", "plan", "status", "bookings_apr", "manual_repeats_apr"])
for c in ws[1]:
    c.font, c.fill = Font(bold=True), PatternFill("solid", fgColor="DDE4EE")
for r in rows:
    ws.append(list(r))
ws.freeze_panes = "A2"
for col, w in zip("ABCDE", (12, 11, 10, 14, 20)):
    ws.column_dimensions[col].width = w
about = wb.create_sheet("About")
for line in (["Usage export for recurring bookings", None], ["Pulled by", "Dana Okafor, 6 May 2027"],
             ["Period", "April 2027"], ["account_id", "One row per account"],
             ["plan", "The account's plan at the end of April"],
             ["status", "active = paying; trial = free trial; churned = cancelled before the end of April"],
             ["bookings_apr", "Bookings made in April"],
             ["manual_repeats_apr", "April bookings that copy one from the week before: same client, weekday and time"]):
    about.append(line)
about["A1"].font = Font(bold=True)
about.column_dimensions["A"].width, about.column_dimensions["B"].width = 22, 90
save(wb, "usage-export.xlsx")

text("notes/2027-05-04-kickoff.md", """# Recurring bookings: kickoff

Tuesday 4 May 2027. Present: Priya Raman (head of product), Marcus Bell (engineering), Dana Okafor (data),
Ines Varga (support), Tomas Lindqvist (finance).

## Decisions

- **Launch date.** 14 June is not possible: the mobile team is tied up until the middle of June. Launch moves
  to Monday 12 July 2027.
- **Plans.** Pro and Business only. Starter does not get recurring bookings in this release.
- **Series limit.** Cut from 52 to 26 occurrences to keep the first version simple.
- **Series per client.** No limit. The old spec's open question is closed.
- **Baseline.** The "about 40%" in the old spec was a guess and should not be used again. Dana's definition,
  agreed by all: the share of active Pro and Business accounts that made 4 or more manual repeat bookings in
  April. Dana will send the usage export this week.

## Discussed, not decided

- **Pricing.** Marcus suggested selling it as a $5 a month add-on. Not decided. Tomas takes it to the pricing
  committee on 14 May.
- **No-show rate.** We would like the no-show rate of repeat clients as a second baseline. We do not track it
  today and it is not in the usage export. Dana will ask the data team whether it can be pulled.

## Actions

- Dana: usage export by 7 May.
- Tomas: pricing committee, 14 May.
- Marcus: revised estimate for 12 July.
""")

text("notes/2027-05-18-review.md", """# Recurring bookings: spec review

Tuesday 18 May 2027. Present: Priya Raman, Marcus Bell, Dana Okafor, Ines Varga, Tomas Lindqvist.

## Decisions

- **Pricing.** The pricing committee met on 14 May: recurring bookings is included in Pro and Business at no
  extra charge. There will be no add-on.
- **Outlook sync (R4).** Dropped from this release. We look at calendar sync as its own project later.
- **New requirement.** Staff can pause a series for a set period, such as a client's holiday, and it picks
  up again by itself afterwards. It takes the next requirement number.
- **Reminders.** Email only at launch. SMS costs too much per message at the volumes a weekly series makes.
- **Success target.** 30% of active Pro and Business accounts create at least one series within 60 days of
  launch.
- **Launch date.** 12 July confirmed.

## Discussed, not decided

- **No-show rate.** Dana: the data team still cannot produce it, and the end of June is the earliest they
  could. We have no figure.
- **Deposits.** Tomas raised whether a series takes a deposit. No time left; taken offline.
""")

MAIL = """From: {frm}
To: recurring-bookings@tessaly.example
Subject: {subject}
Date: {date}
Message-ID: <{mid}@tessaly.example>
MIME-Version: 1.0
Content-Type: text/plain; charset="utf-8"

{body}
"""
mails = [
    ("01-marcus-legal-wording", "Marcus Bell <marcus.bell@tessaly.example>", "Recurring bookings: can we slip a week?",
     "Wed, 19 May 2027 16:42:00 +0000",
     "Hi all,\n\nLegal has not signed off the consent wording for the reminder emails, and they say they need until "
     "the first week of July. Could we slip the launch by a week?\n\nSeparately, 26 occurrences feels short to me. "
     "The physio clinics book a weekly client a year ahead.\n\nMarcus"),
    ("02-priya-launch-and-limit", "Priya Raman <priya.raman@tessaly.example>", "Re: Recurring bookings: can we slip a week?",
     "Thu, 20 May 2027 11:05:00 +0000",
     "Hi all,\n\nI spoke with Marcus and legal this morning. Two decisions:\n\n1. Launch moves to Monday 19 July 2027. "
     "That is final; please plan to it.\n2. The series limit goes back to 52 occurrences. A weekly client needs a full "
     "year, and Marcus confirms it costs us nothing extra to build.\n\nEverything else from Tuesday's review stands.\n\nPriya"),
    ("03-ines-starter", "Ines Varga <ines.varga@tessaly.example>", "Recurring bookings: Starter and deposits",
     "Thu, 20 May 2027 15:18:00 +0000",
     "Hi Priya,\n\nStarter customers ask my team for this every week. I think we should include Starter from day one.\n\n"
     "On deposits, my view is that only the first visit of a series should take a deposit. Asking for one every week "
     "will annoy regulars.\n\nInes"),
    ("04-priya-re-starter", "Priya Raman <priya.raman@tessaly.example>", "Re: Recurring bookings: Starter and deposits",
     "Fri, 21 May 2027 08:30:00 +0000",
     "Thanks Ines.\n\nStarter: not for this release. We stay with Pro and Business and look again after launch.\n\n"
     "Deposits: you and Tomas want different things and I do not want to settle it by email. I am out until 7 June, "
     "so please treat it as open until we can talk.\n\nPriya"),
    ("05-tomas-deposits", "Tomas Lindqvist <tomas.lindqvist@tessaly.example>", "Re: Recurring bookings: Starter and deposits",
     "Mon, 24 May 2027 10:02:00 +0000",
     "For the record, finance's view is a deposit on every visit in the series. Without it a no-show on the second "
     "visit or later costs the clinic and they have nothing to keep. Happy to talk it through when Priya is back.\n\nTomas"),
]
for name, frm, subject, date, body in mails:
    text("emails/%s.eml" % name, MAIL.format(frm=frm, subject=subject, date=date, mid=name, body=body))
print("eligible %d, baseline %.2f%%" % (len(elig), want * 100))
