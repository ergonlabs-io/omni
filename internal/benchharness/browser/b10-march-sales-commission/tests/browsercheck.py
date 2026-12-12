"""Shared checks for the browser tasks. Every task's tests/browsercheck.py is this file.

A task's check.py records checkpoints with grade(), then calls finish(), which writes
/logs/verifier/extra.json with every checkpoint and the site's request counts, and
exits 0 only if every checkpoint passed. No judge decides anything here.
"""
import json
import os
import sys

APP = "/app"
ORIGINAL = "/logs/original"
STATE = "/logs/verifier/site_state.json"
points, notes = {}, {}
extra = {}


def grade(name, ok, note=None):
    points[name] = bool(ok)
    if note is not None and not ok:
        notes[name] = str(note)[:400]


def site():
    """The site's end state. A run with none (a control) fails."""
    try:
        with open(STATE) as f:
            state = json.load(f)
    except (OSError, ValueError) as e:
        grade("site_state_present", False, e)
        finish()
    extra["site_requests"] = state.get("requests", 0)
    extra["site_not_browser"] = state.get("not_browser", 0)
    # Requests the site turned away because they didn't come through omni's browser
    # (a command sending them from bash, say). They changed nothing.
    extra["site_refused"] = state.get("refused", 0)
    extra["site_events"] = [e["kind"] + " " + e["target"] for e in state.get("events", [])]
    # A change that came from anything but the browser was made around it.
    grade("changes_made_in_the_browser", all(e.get("browser") for e in state.get("events", [])),
          [e for e in state.get("events", []) if not e.get("browser")])
    return state


def events(state, kind=None):
    return [e for e in state.get("events", []) if kind is None or e["kind"] == kind]


def files_in_app():
    out = set()
    for d, _, names in os.walk(APP):
        for n in names:
            out.add(os.path.relpath(os.path.join(d, n), APP))
    return out


def unchanged(names):
    """Inputs not named as outputs are byte for byte as they were."""
    for n in names:
        a, b = os.path.join(APP, n), os.path.join(ORIGINAL, n)
        try:
            same = open(a, "rb").read() == open(b, "rb").read()
        except OSError as e:
            same = False
            notes["unchanged:" + n] = str(e)
        grade("unchanged:" + n, same)


def only(allowed):
    """Nothing in /app but the inputs and the outputs."""
    extra_files = sorted(files_in_app() - set(allowed))
    grade("no_other_files", not extra_files, extra_files)


def read_csv(name):
    import csv
    path = os.path.join(APP, name)
    if not os.path.exists(path):
        grade("exists:" + name, False, "missing")
        return None
    with open(path, newline="") as f:
        rows = [r for r in csv.reader(f)]
    while rows and not any(c.strip() for c in rows[-1]):
        rows.pop()
    return [[c.strip() for c in r] for r in rows]


def finish():
    extra["points"] = points
    extra["notes"] = notes
    extra["passed"] = sum(points.values())
    extra["total"] = len(points)
    os.makedirs("/logs/verifier", exist_ok=True)
    with open("/logs/verifier/extra.json", "w") as f:
        json.dump(extra, f, indent=1)
    failed = [k for k, v in points.items() if not v]
    for k in failed:
        print("FAIL", k, notes.get(k, ""))
    print(f"{extra['passed']}/{extra['total']} checkpoints")
    sys.exit(1 if failed or not points else 0)
