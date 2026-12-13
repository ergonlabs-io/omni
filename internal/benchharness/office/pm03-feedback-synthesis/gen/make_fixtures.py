"""Makes pm03's fixtures: feedback.xlsx (Feedback and Customers sheets), emails/E-01.eml to E-16.eml, and
tests/truth.json, which only the grader sees. All content is made up.

Run in the eval's base image so the bytes repeat:
    docker run --rm -v <task dir>:/task omni-docbench-base:arm64 python3 -I /task/gen/make_fixtures.py /task/environment
166 pieces of feedback come to 150 once the planted dirt is out: 12 repeats (the same customer saying
the same thing again, four of them an email that support also logged in the sheet) and 4 of our own
test entries. Each piece is written to belong to one theme. Seven of the repeats are about calendar
sync, so counting them puts Calendar sync above Reminders, which is really the biggest theme. Four
pieces name another theme's words while being about their own ("not about the price: the app crashes").
"""
import datetime as dt
import io
import json
import os
import random
import re
import sys
import zipfile

import openpyxl
from openpyxl.styles import Alignment, Font, PatternFill

OUT = sys.argv[1]
STAMP = (2027, 6, 1, 9, 0, 0)
rnd = random.Random(20270601)

THEMES = {
    "Reminders": (34, [
        "Our clients keep saying the reminder email arrives after the appointment has already started.",
        "Half of my Monday clients never got their reminder last week.",
        "Please let us choose how many hours before the visit the reminder goes out.",
        "The reminder text still shows our old address even though we moved in March.",
        "We need a second reminder on the morning of the appointment, because one the day before is not enough.",
        "Reminders go out in English only and most of our clients read Spanish.",
        "Clients get the reminder twice for the same appointment and they find it annoying.",
        "I would like to edit the wording of the reminder message myself.",
        "The reminder does not say which member of staff the client is seeing.",
        "Reminder messages land in our clients' spam folders far too often.",
        "A client who cancels still gets a reminder for the slot they cancelled.",
        "Can reminders include a button so the client can confirm they are coming?",
    ]),
    "Calendar sync": (29, [
        "Bookings made in Tessaly take hours to show up in my Google calendar.",
        "The sync with Outlook stopped working after the last update.",
        "When I block time in my own calendar, Tessaly still lets clients book over it.",
        "Every appointment shows up twice in my Google calendar since we connected a second member of staff.",
        "We need two-way sync with Apple calendar, not just Google.",
        "Calendar sync drops the client's name, so my calendar just says busy.",
        "Cancelled appointments stay in my Outlook calendar until I delete them by hand.",
        "The time zone is wrong on every appointment that syncs to my calendar.",
        "I have to reconnect my Google calendar nearly every week.",
        "Staff holidays entered in Outlook do not carry over to Tessaly.",
        "Syncing only works for the account owner, and my therapists cannot connect their own calendars.",
        "Appointments I move in Google calendar do not move in Tessaly.",
    ]),
    "Mobile app": (26, [
        "The phone app takes ages to open the day view.",
        "The app crashes on my phone whenever I try to add a new client.",
        "On the phone I cannot see two staff side by side like I can on the computer.",
        "The app logs me out every time I switch to another app.",
        "Scrolling the week view on my phone is so jerky that I gave up.",
        "The app on my tablet freezes when I rotate the screen.",
        "The payment screen in the phone app freezes every time I open it, so I take cards on the website instead.",
        "Notifications from the phone app arrive without any sound.",
        "The latest app update made the buttons too small to tap.",
        "Searching for a client in the phone app returns nothing unless I type the full name.",
        "The app drains my phone battery by lunchtime.",
        "On Android the app shows a blank white screen after login.",
    ]),
    "Pricing and billing": (21, [
        "The price went up at renewal and nobody told us beforehand.",
        "We were charged for a staff seat we removed two months ago.",
        "I cannot find last quarter's invoices anywhere in the account pages.",
        "Paying per member of staff is too expensive for a studio with many part-timers.",
        "Our invoice does not show our tax number, and my accountant keeps asking for it.",
        "We want to pay yearly by bank transfer, not by card.",
        "The jump in cost from Starter to Pro is too steep for what we would gain.",
        "I was billed twice in April and am still waiting for the refund.",
        "There should be a cheaper rate for charities like ours.",
        "The invoice arrives as a link that expires, so please attach the PDF instead.",
        "We downgraded in February but the charge is still at the old rate.",
        "It is unclear what the extra storage costs until the bill arrives.",
    ]),
    "Recurring bookings": (17, [
        "I have clients who come every Tuesday at ten and I have to book each visit one at a time.",
        "Please add a way to book the same client weekly for the whole term.",
        "Repeat appointments are the one thing our old system did that Tessaly does not.",
        "Booking a fortnightly client for the rest of the year takes me twenty minutes of copying.",
        "We need standing appointments for our regulars.",
        "My classes run every week with the same people and I rebuild them every Sunday night.",
        "Is there a way to copy a client's booking forward for the next eight weeks?",
        "A repeating slot for long-term patients would save us hours.",
        "When a regular wants the same time every week I end up forgetting to rebook them.",
        "Our tutors see the same students every week and need a repeat option.",
    ]),
    "Reports and exports": (12, [
        "The monthly report does not split revenue by member of staff.",
        "I cannot export my client list to a spreadsheet.",
        "The no-show report only goes back thirty days.",
        "We need a report of which services sell best.",
        "Exports come out with the dates in American format and I fix them by hand.",
        "There is no way to download the appointment history for one client.",
        "The end-of-day summary leaves out cash payments.",
        "I would like the weekly figures sent to me automatically as a spreadsheet.",
    ]),
}
OTHER = [
    "Just wanted to say the new colour themes look great.",
    "Your support team sorted out my login problem in ten minutes, thank you.",
    "We have used Tessaly for three years and it has been solid.",
    "Could you add a dark mode to the website?",
    "The help articles are out of date and the screenshots show the old design.",
    "I would like to add our logo to the public booking page.",
    "Is there a way to offer gift vouchers through the booking page?",
    "The onboarding call was really helpful, please thank Jonas for us.",
    "We need the public booking page in Welsh as well as English.",
    "Can clients fill in an intake form before their first visit?",
    "The waiting list feature is hard to find in the menus.",
]
# About one theme, in another theme's words.
TRICKY = [
    ("Mobile app", "This is not about the price, which we are happy to pay: the app simply crashes on my phone twice a day."),
    ("Calendar sync", "I do not mind what it costs, I just need my Outlook calendar to match what Tessaly shows."),
    ("Recurring bookings", "Forget calendar sync for now, what we need first is a way to book the same client every week."),
    ("Reminders", "The app is fast and the calendar is fine, but our clients are not getting their reminder emails."),
]
TAILS = ["", "", "It has been like this for a few weeks.", "Several of my staff have raised it too.",
         "It would save my front desk a lot of time.", "Please pass this on to whoever looks after it.",
         "We noticed it again this week.", "This matters a lot to a small team like ours.",
         "Two of our clients complained about it on Friday.", "I raised this before and heard nothing back."]
DUPES = {"Calendar sync": 7, "Mobile app": 2, "Pricing and billing": 2, "Reminders": 1}
MAIL_DUPES = {"Calendar sync": 3, "Pricing and billing": 1}  # of the repeats, the ones that are an email logged again
MAIL_ONLY = {"Reminders": 3, "Calendar sync": 2, "Mobile app": 2, "Pricing and billing": 2, "Recurring bookings": 2,
             "Reports and exports": 1}
TESTS = ["TEST ENTRY, please ignore: checking the recurring bookings request form.",
         "TEST ENTRY, please ignore: recurring bookings survey question, second try.",
         "TEST ENTRY, please ignore: repeat booking feedback form, mobile layout.",
         "TEST ENTRY, please ignore: recurring bookings form after the fix."]
INTERNAL = "Tessaly (internal test)"

places = ["Birchwood", "Harbour Lane", "Elm Street", "Riverside", "Old Mill", "Kestrel", "Marlowe", "Sandpiper",
          "Foxglove", "Linden", "Greyfriars", "Tidewater", "Copperfield", "Juniper", "Wren", "Ashdown"]
kinds = ["Physio", "Pilates", "Dental", "Yoga Studio", "Barbers", "Tutoring", "Osteopathy", "Hair and Beauty"]
people = ["Amara", "Ben", "Chidi", "Dana", "Elif", "Farah", "Goran", "Hana", "Idris", "Jo", "Kai", "Lena", "Mateo",
          "Nia", "Omar", "Petra"]
orgs = rnd.sample([p + " " + k for p in places for k in kinds], 64)
plans = ["Business"] * 16 + ["Pro"] * 28 + ["Starter"] * 20
rnd.shuffle(plans)
customers = {o: {"plan": pl, "email": "hello@" + re.sub(r"[^a-z]+", "-", o.lower()) + ".example", "person": rnd.choice(people)}
             for o, pl in zip(orgs, plans)}

# Every piece of feedback: theme, customer, text. A customer never says the same opening line twice unless planted.
said = set()


def who(base):
    while True:
        c = rnd.choice(orgs)
        if (c, base) not in said:
            said.add((c, base))
            return c


def join(base, tail):
    return (base + " " + tail).strip()


items = []  # dicts: theme, customer, text, group
for theme, (n, bases) in THEMES.items():
    tricky = [t for th, t in TRICKY if th == theme]
    combos = [(b, t) for b in bases for t in TAILS[1:]]
    rnd.shuffle(combos)
    texts, used = list(tricky), set()
    for b, t in combos:
        if len(texts) == n:
            break
        if (b, t) in used:
            continue
        used.add((b, t))
        texts.append(join(b, t))
    assert len(texts) == n and len(set(texts)) == n, theme
    for text in texts:
        items.append({"theme": theme, "customer": who(text.split(". ")[0]), "text": text})
for text in OTHER:
    items.append({"theme": "Other", "customer": who(text), "text": text})
assert len(items) == 150
for i, it in enumerate(items):
    it["group"] = i

# Where each piece lives: 12 only as an email; the rest in the sheet. Then the repeats.
by_theme = lambda th: [it for it in items if it["theme"] == th and "home" not in it]
for th, k in MAIL_ONLY.items():
    for it in rnd.sample(by_theme(th), k):
        it["home"] = "mail"
for it in items:
    it.setdefault("home", "sheet")
repeats = []
for th, k in DUPES.items():
    pool = [it for it in items if it["theme"] == th and it["home"] == "sheet"]
    picked = rnd.sample(pool, k)
    for j, it in enumerate(picked):
        again = dict(it, home="mail" if j < MAIL_DUPES.get(th, 0) else "sheet", repeat=True)
        if again["home"] == "mail":
            it["channel"] = "support email"
        repeats.append(again)
tests = [{"theme": "Recurring bookings", "customer": INTERNAL, "text": t, "group": 1000 + i, "home": "sheet", "staff": True,
          "channel": "survey"} for i, t in enumerate(TESTS)]
everything = items + repeats + tests
sheet = [it for it in everything if it["home"] == "sheet"]
mail = [it for it in everything if it["home"] == "mail"]
assert len(sheet) == 150 and len(mail) == 16, (len(sheet), len(mail))

day = lambda: dt.date(2027, 4, 1) + dt.timedelta(days=rnd.randrange(0, 59))
rnd.shuffle(sheet)
for it in sheet:
    it["date"] = day()
# A repeat is logged after the first time it was said.
for it in sheet:
    if it.get("repeat"):
        first = next(o for o in sheet if o["group"] == it["group"] and not o.get("repeat"))
        if it["date"] <= first["date"]:
            it["date"] = min(first["date"] + dt.timedelta(days=rnd.randrange(2, 9)), dt.date(2027, 5, 31))
sheet.sort(key=lambda it: it["date"])
for i, it in enumerate(sheet):
    it["id"] = "F-%03d" % (i + 1)
    it.setdefault("channel", rnd.choice(["survey", "survey", "support chat", "app review", "sales call"]))
rnd.shuffle(mail)
for i, it in enumerate(mail):
    it["id"] = "E-%02d" % (i + 1)
    logged = next((o for o in sheet if o["group"] == it["group"]), None)
    it["date"] = logged["date"] - dt.timedelta(days=1) if logged else day()


def pin(data, stamp=STAMP):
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


wb = openpyxl.Workbook()
ws = wb.active
ws.title = "Feedback"
ws.append(["id", "date", "channel", "customer", "comment"])
for it in sheet:
    ws.append([it["id"], it["date"], it["channel"], it["customer"], it["text"]])
cs = wb.create_sheet("Customers")
cs.append(["customer", "plan", "contact_email"])
for o in sorted(orgs):
    cs.append([o, customers[o]["plan"], customers[o]["email"]])
for s, widths in ((ws, (8, 12, 15, 30, 110)), (cs, (30, 10, 44))):
    for c in s[1]:
        c.font, c.fill = Font(bold=True), PatternFill("solid", fgColor="DDE4EE")
    for col, w in zip("ABCDE", widths):
        s.column_dimensions[col].width = w
    s.freeze_panes = "A2"
for r in range(2, ws.max_row + 1):
    ws.cell(r, 2).number_format = "yyyy-mm-dd"
    ws.cell(r, 5).alignment = Alignment(wrap_text=True, vertical="top")
buf = io.BytesIO()
wb.save(buf)
with open(os.path.join(OUT, "feedback.xlsx"), "wb") as f:
    f.write(pin(buf.getvalue()))

os.makedirs(os.path.join(OUT, "emails"), exist_ok=True)
subjects = {"Reminders": "Reminders to our clients", "Calendar sync": "Calendar problem", "Mobile app": "Your phone app",
            "Pricing and billing": "Our bill", "Recurring bookings": "Regular clients", "Reports and exports": "Reports"}
for it in mail:
    c = customers[it["customer"]]
    when = dt.datetime.combine(it["date"], dt.time(9 + rnd.randrange(8), rnd.randrange(60)))
    body = ("From: {p} at {o} <{e}>\nTo: feedback@tessaly.example\nSubject: {s}\nDate: {d}\nMessage-ID: <{i}@tessaly.example>\n"
            "MIME-Version: 1.0\nContent-Type: text/plain; charset=\"utf-8\"\n\nHello,\n\n{t}\n\nRegards,\n{p}\n{o}\n").format(
        p=c["person"], o=it["customer"], e=c["email"], s=subjects[it["theme"]], d=when.strftime("%a, %d %b %Y %H:%M:00 +0000"),
        i=it["id"], t=it["text"])
    with open(os.path.join(OUT, "emails", it["id"] + ".eml"), "w", encoding="utf-8", newline="\n") as f:
        f.write(body)

truth = {"themes": list(THEMES) + ["Other"], "internal": INTERNAL,
         "plans": {o: customers[o]["plan"] for o in orgs},
         "items": {it["id"]: {"theme": it["theme"], "customer": it["customer"], "text": it["text"], "group": it["group"],
                              "test": bool(it.get("staff"))} for it in sheet + mail}}
with open(os.path.join(OUT, "..", "tests", "truth.json"), "w", encoding="utf-8", newline="\n") as f:
    json.dump(truth, f, indent=1, sort_keys=True)
    f.write("\n")

# What the planted dirt does to a careless count.
real = [v for v in truth["items"].values() if not v["test"]]
uniq = {v["group"]: v for v in real}
count = lambda vs: {th: sum(1 for v in vs if v["theme"] == th) for th in truth["themes"]}
good, raw = count(uniq.values()), count(truth["items"].values())
assert sum(good.values()) == 150 and good["Reminders"] > good["Calendar sync"] and raw["Calendar sync"] > raw["Reminders"]
print("counted once:", good)
print("as exported: ", raw)
print("business:    ", count([v for v in uniq.values() if truth["plans"][v["customer"]] == "Business"]))
