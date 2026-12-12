#!/bin/bash
# Takes the latest decision on each topic, leaves the two unsettled ones open, and works the
# baseline out from the export: active Pro and Business accounts with 4 or more manual repeats.
set -e
cd /work
python3 - <<'PY_EOF'
import csv
import docx
import openpyxl

ws = openpyxl.load_workbook("usage-export.xlsx", data_only=True)["Accounts"]
rows = [r for r in ws.iter_rows(min_row=2, values_only=True) if r[0]]
elig = [r for r in rows if r[2] == "active" and r[1] in ("Pro", "Business")]
base = round(100 * sum(1 for r in elig if r[4] >= 4) / len(elig), 1)

old = docx.Document("old-spec.docx")
reqs = [(r.cells[0].text, r.cells[1].text) for r in old.tables[0].rows[1:]]
reqs = [(n, t) for n, t in reqs if n != "R4"]
reqs = [(n, "Clients get a reminder by email before each visit in a series." if n == "R3" else t) for n, t in reqs]
reqs.append(("R7", "Staff can pause a series for a set period, such as a client's holiday, and it picks up again by itself."))

d = docx.Document()
d.add_heading("Recurring bookings: product requirements", 0)
d.add_paragraph("Tessaly Scheduler. As of 25 May 2027.")
d.add_heading("Problem", 1)
d.add_paragraph("Clinics and studios see the same clients every week and book each visit by hand. In April 2027, "
                f"{base}% of the {len(elig)} active Pro and Business accounts made 4 or more manual repeat bookings.")
d.add_heading("Goals", 1)
d.add_paragraph("Let staff book a repeating series in one step. Target: 30% of active Pro and Business accounts "
                "create at least one series within 60 days of launch.")
d.add_heading("Scope", 1)
d.add_paragraph("Pro and Business plans, at no extra charge. Web and mobile. Reminders go by email.")
d.add_heading("Requirements", 1)
t = d.add_table(rows=1, cols=2)
t.style = "Table Grid"
t.rows[0].cells[0].text, t.rows[0].cells[1].text = "No.", "Requirement"
for n, what in reqs:
    c = t.add_row().cells
    c[0].text, c[1].text = n, what
d.add_heading("Launch plan", 1)
d.add_paragraph("Launch to Pro and Business on Monday 19 July 2027.")
d.add_heading("Open questions", 1)
d.add_paragraph("Deposits: does every visit in a series take a deposit, or only the first? Finance and support disagree.")
d.add_paragraph("No-show rate of repeat clients: we have no figure yet; the data team cannot produce one before the end of June.")
d.save("recurring-bookings-prd.docx")

with open("decisions.csv", "w", newline="") as f:
    w = csv.writer(f, lineterminator="\n")
    w.writerow(["topic", "value", "source", "changed"])
    w.writerows([
        ["launch_date", "2027-07-19", "02-priya-launch-and-limit.eml", "yes"],
        ["plans", "Pro;Business", "2027-05-04-kickoff.md", "yes"],
        ["series_limit", "52", "02-priya-launch-and-limit.eml", "yes"],
        ["reminder_channels", "email", "2027-05-18-review.md", "yes"],
        ["extra_monthly_charge", "0", "2027-05-18-review.md", "no"],
        ["success_target_percent", "30", "2027-05-18-review.md", "no"],
        ["baseline_repeat_share_percent", f"{base:.1f}", "usage-export.xlsx", "yes"],
        ["eligible_accounts", str(len(elig)), "usage-export.xlsx", "no"],
        ["no_show_baseline_percent", "open", "2027-05-18-review.md", "no"],
        ["deposit_rule", "open", "04-priya-re-starter.eml", "no"],
    ])
PY_EOF
