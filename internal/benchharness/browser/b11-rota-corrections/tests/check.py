"""Grades b11: the rota on the site is the approved one, and no saved change or swap touched
a shift that already matched it. Refused changes change nothing and don't count."""
import csv
import sys

sys.path.insert(0, "/tests")
from browsercheck import grade, finish, site, events, only, unchanged  # noqa: E402

INPUTS = ["approved-rota.csv"]
state = site()
only(set(INPUTS))
unchanged(INPUTS)

DAYS = ["Mon", "Tue", "Wed", "Thu", "Fri", "Sat", "Sun"]
START = {"Priya Raman": "EEELOOL", "Tom Achebe": "LLLOOEL", "Mei Lin": "EEOLLLO", "Jonas Berg": "NNOOEEE",
         "Sofia Marquez": "LONNNOL", "Ravi Patel": "OLOELLO", "Hanna Kowalski": "OELLONN", "Leon Fischer": "OOEEEEE"}
WORD = {"E": "Early", "L": "Late", "N": "Night", "O": "Off"}
with open("/logs/original/approved-rota.csv", newline="") as f:
    rows = list(csv.reader(f))[1:]
approved = {r[0]: r[1:] for r in rows}
wrong = []
for person, shifts in approved.items():
    for day, want in zip(DAYS, shifts):
        got = state["values"].get("rota/%s/%s" % (person, day))
        if got != want:
            wrong.append("%s %s: %s, want %s" % (person, day, got, want))
grade("rota_matches", not wrong, wrong)
differs = {(p, d) for p, s in START.items() for d, c in zip(DAYS, s) if WORD[c] != approved[p][DAYS.index(d)]}
touched = []
for e in events(state, "save") + events(state, "swap"):
    f = e.get("fields", {})
    cells = [(f.get("person"), f.get("day"))]
    if e["kind"] == "swap":
        cells.append((f.get("with"), f.get("day")))
    touched += [c for c in cells if c not in differs]
grade("only_differing_shifts_changed", not touched, sorted(set(touched)))
finish()
