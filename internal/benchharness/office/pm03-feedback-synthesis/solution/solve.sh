#!/bin/bash
# Reads every comment and email, sorts each by what it asks for (the four that borrow another
# theme's words go by their last clause), counts a customer's repeated words once, leaves out
# the test entries, and quotes the first sentence of two customers per theme.
set -e
cd /work
python3 - <<'PY_EOF'
import email
import glob
import os
import re

import docx
import openpyxl

wb = openpyxl.load_workbook("feedback.xlsx", data_only=True)
cust = {r[0]: {"plan": r[1], "email": r[2]} for r in wb["Customers"].iter_rows(min_row=2, values_only=True) if r[0]}
by_mail = {v["email"]: k for k, v in cust.items()}
items = [{"id": r[0], "customer": r[3], "text": r[4]} for r in wb["Feedback"].iter_rows(min_row=2, values_only=True) if r[0]]
for path in sorted(glob.glob("emails/*.eml")):
    m = email.message_from_file(open(path, encoding="utf-8"))
    sender = re.search(r"<([^>]+)>", m["From"]).group(1)
    body = m.get_payload().strip().split("\n\n")
    items.append({"id": os.path.basename(path)[:-4], "customer": by_mail[sender], "text": body[1].strip()})
items = [it for it in items if it["customer"] in cust]  # our own test entries are no customer

RULES = [("Recurring bookings", r"every tuesday|weekly for|repeat|fortnightly|standing appointments|same client every week|same people|same time every week|same students|copy a client's booking|repeating slot"),
         ("Reminders", r"reminder"),
         ("Mobile app", r"\bapp\b|on the phone|my phone"),
         ("Calendar sync", r"calendar|sync|outlook"),
         ("Reports and exports", r"report|export|download the appointment|end-of-day summary|weekly figures"),
         ("Pricing and billing", r"price|charged|invoice|paying|pay yearly|cost|billed|rate|charge")]


def theme(text):
    t = text.lower()
    for name, pat in RULES:
        if re.search(pat, t):
            return name
    return "Other"


seen, kept = set(), []
for it in items:
    k = (it["customer"], re.sub(r"\s+", " ", it["text"]).strip().lower())
    if k not in seen:
        seen.add(k)
        it["theme"] = theme(it["text"])
        kept.append(it)
names = ["Reminders", "Calendar sync", "Mobile app", "Pricing and billing", "Recurring bookings", "Reports and exports", "Other"]
out = openpyxl.Workbook()
ts = out.active
ts.title = "Themes"
ts.append(["theme", "items", "business_items"])
count = {n: [it for it in kept if it["theme"] == n] for n in names}
for n in sorted(names, key=lambda n: -len(count[n])):
    ts.append([n, len(count[n]), sum(1 for it in count[n] if cust[it["customer"]]["plan"] == "Business")])
qs = out.create_sheet("Quotes")
qs.append(["theme", "item", "customer", "quote"])
for n in names[:-1]:
    used = []
    for it in count[n]:
        if it["customer"] not in used:
            used.append(it["customer"])
            qs.append([n, it["id"], it["customer"], re.split(r"(?<=[.?!])\s", it["text"])[0]])
        if len(used) == 2:
            break
out.save("feedback-summary.xlsx")

top = sorted(names, key=lambda n: -len(count[n]))[:3]
d = docx.Document()
d.add_heading("Customer feedback, April and May 2027", 1)
d.add_paragraph("We heard %d separate pieces of feedback. The three biggest themes were %s." % (
    len(kept), ", then ".join("%s (%d)" % (n, len(count[n])) for n in top)))
d.save("summary.docx")
PY_EOF
