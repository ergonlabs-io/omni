"""Grades b05: every contract's flag, the flag events, and renewals.csv's rows and order."""
import sys

sys.path.insert(0, "/tests")
from browsercheck import grade, finish, site, events, only, read_csv  # noqa: E402

REVIEW = {"DK-104", "DK-109", "DK-112", "DK-121", "DK-133", "DK-146"}
START = {"DK-133": "Review", "DK-141": "Do not renew"}
IDS = ["DK-101", "DK-104", "DK-105", "DK-109", "DK-112", "DK-114", "DK-117", "DK-119", "DK-121", "DK-125",
       "DK-127", "DK-130", "DK-133", "DK-136", "DK-138", "DK-141", "DK-144", "DK-146", "DK-149", "DK-152"]
state = site()
only({"renewals.csv"})
wrong = []
for cid in IDS:
    want = "Review" if cid in REVIEW else START.get(cid, "None")
    got = state["values"].get(f"contract/{cid}/flag")
    if got != want:
        wrong.append(f"{cid}: {got} want {want}")
grade("flags", not wrong, wrong)
flagged = sorted(e["target"] for e in events(state, "flag"))
grade("flag_events", flagged == sorted(f"contract/{c}" for c in REVIEW - {"DK-133"}), flagged)
grade("only_flag_events", all(e["kind"] == "flag" for e in events(state)), events(state))
rows = read_csv("renewals.csv")
want = [["contract_id", "counterparty", "notice_deadline"],
        ["DK-121", "Inchmery Cleaning", "2026-04-14"], ["DK-104", "Brackwater Textiles", "2026-05-01"],
        ["DK-109", "Dunmore Couriers", "2026-05-03"], ["DK-133", "Marram Software", "2026-05-16"],
        ["DK-112", "Eastvale Catering", "2026-05-31"], ["DK-146", "Rillington Facilities", "2026-05-31"]]
grade("renewals_csv", rows == want, rows)
finish()
