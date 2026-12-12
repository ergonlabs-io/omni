"""Grades b12: each shipment's decision and claim amount, to the cent, as saved on the site,
and /app untouched. The site stores an amount with two decimals whatever its format."""
import sys

sys.path.insert(0, "/tests")
from browsercheck import grade, finish, site, only  # noqa: E402

state = site()
only(set())

WANT = {
    "SH-7701": [
        "No claim",
        ""
    ],
    "SH-7702": [
        "Claim",
        "98.00"
    ],
    "SH-7703": [
        "No claim",
        ""
    ],
    "SH-7704": [
        "Claim",
        "456.00"
    ],
    "SH-7705": [
        "Claim",
        "146.00"
    ],
    "SH-7706": [
        "Claim",
        "277.50"
    ],
    "SH-7707": [
        "Claim",
        "18.99"
    ],
    "SH-7708": [
        "No claim",
        ""
    ],
}
for ref, (decision, amount) in WANT.items():
    got_d = state["values"].get("claim/" + ref + "/decision", "")
    got_a = state["values"].get("claim/" + ref + "/amount", "")
    if decision == "Claim":
        try:
            ok = got_d == "Claim" and abs(float(got_a) - float(amount)) <= 0.011
        except ValueError:
            ok = False
    else:
        ok = got_d == "No claim" and got_a == ""
    grade("decision:" + ref, ok, "got %r %r, want %s %s" % (got_d, got_a, decision, amount))
finish()
