"""Grades b10: each rep's March commission as saved on the site, to the cent, and /app
untouched. The site stores what was typed as an amount with two decimals, whatever its
format (1,234.5, EUR 1234.50 and so on); a cent either way is allowed for rounding."""
import sys

sys.path.insert(0, "/tests")
from browsercheck import grade, finish, site, events, only  # noqa: E402

state = site()
only(set())

WANT = {
    "Amara Diallo": "561.97",
    "Bruno Keller": "777.54",
    "Chen Wei": "415.41",
    "Dorota Nowak": "787.46",
    "Emeka Obi": "0.00",
}
for rep, want in WANT.items():
    got = state["values"].get("commission/2026-03/" + rep, "")
    try:
        ok = abs(float(got) - float(want)) <= 0.011
    except ValueError:
        ok = False
    grade("commission:" + rep, ok, "got %r, want %s" % (got, want))
grade("saved", state["values"].get("commission/2026-03/status") == "Saved" and events(state, "save"))
finish()
