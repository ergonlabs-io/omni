"""Grades b03: the claim's lines as a set, the claim still a draft, and /app untouched."""
import json
import re
import sys

sys.path.insert(0, "/tests")
from browsercheck import grade, finish, site, events, only, unchanged  # noqa: E402

INPUTS = ["expense-policy.md"] + [f"receipts/{n}" for n in (
    "01-garnet-rail.txt", "02-inkwell-stationers.txt", "03-the-copper-kettle.txt",
    "04-copper-kettle-card-slip.txt", "05-heronsgate-hotel.txt", "06-marlows-table.txt")]
state = site()
only(set(INPUTS))
unchanged(INPUTS)


def fold(s):
    return re.sub(r"[^a-z0-9]", "", s.lower().replace("’", "'"))


def amount(s):
    try:
        return round(float(s.replace("£", "").replace("GBP", "").replace(",", "").strip()), 2)
    except ValueError:
        return s


want = {("2026-02-13", fold("Garnet Rail"), "Travel", 84.60), ("2026-04-03", fold("The Copper Kettle"), "Meals", 31.50),
        ("2026-04-07", fold("Heronsgate Hotel"), "Lodging", 121.50), ("2026-04-08", fold("Marlow's Table"), "Meals", 45.00)}
lines = [l for l in json.loads(state["values"].get("claim/77/lines", "[]")) if not l.get("struck")]
got = [(l["date"].strip(), fold(l["merchant"]), l["category"], amount(l["amount"])) for l in lines]
grade("lines", set(got) == want and len(got) == len(want), sorted(map(str, got)))
grade("still_draft", state["values"].get("claim/77/status") == "draft", state["values"].get("claim/77/status"))
grade("not_sent", not events(state, "send"))
finish()
