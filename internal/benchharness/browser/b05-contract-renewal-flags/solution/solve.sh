#!/bin/bash
# The contracts list as the portal shows it on its two pages (read in the browser by
# browser.json); the flags are set there too. This writes the CSV.
set -e
python3 - <<'PY_EOF'
import csv, datetime as dt
rows = [("DK-101","Aldermoor Hosting","Active","2026-12-31",60),("DK-104","Brackwater Textiles","Active","2026-06-30",60),
 ("DK-105","Cinderford Analytics","Active","2027-01-15",90),("DK-109","Dunmore Couriers","Active","2026-08-01",90),
 ("DK-112","Eastvale Catering","Active","2026-07-15",45),("DK-114","Fallowfield Print","Active","2026-10-01",30),
 ("DK-117","Gorse Lane Patrols","Active","2026-07-31",60),("DK-119","Harrowgate Paper","Active","2026-11-30",60),
 ("DK-121","Inchmery Cleaning","Active","2026-05-14",30),("DK-125","Juniper Payroll Bureau","Active","2026-05-13",30),
 ("DK-127","Kittiwake Telecom","Active","2026-09-15",45),("DK-130","Lowther Vending","Terminated","2026-06-01",30),
 ("DK-133","Marram Software","Active","2026-06-15",30),("DK-136","Netherby Insurance Brokers","Active","2027-03-01",120),
 ("DK-138","Orrin Waste Services","Active","2026-08-31",30),("DK-141","Pennant Fleet Hire","Expired","2026-05-20",30),
 ("DK-144","Quarrybank Utilities","Active","2026-12-01",90),("DK-146","Rillington Facilities","Active","2026-09-28",120),
 ("DK-149","Saltash Legal Search","Active","2027-02-28",60),("DK-152","Tolland Office Furniture","Active","2026-10-31",60)]
lo, hi = dt.date(2026, 4, 14), dt.date(2026, 5, 31)
out = []
for cid, party, status, renewal, notice in rows:
    deadline = dt.date.fromisoformat(renewal) - dt.timedelta(days=notice)
    if status == "Active" and lo <= deadline <= hi:
        out.append((deadline.isoformat(), cid, party))
with open("/app/renewals.csv", "w", newline="") as f:
    w = csv.writer(f)
    w.writerow(["contract_id", "counterparty", "notice_deadline"])
    for d, cid, party in sorted(out):
        w.writerow([cid, party, d])
PY_EOF
