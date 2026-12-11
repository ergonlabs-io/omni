"""Grades b06: the whole board against the expected state, and the notes untouched."""
import sys

sys.path.insert(0, "/tests")
from browsercheck import grade, finish, site, only, unchanged  # noqa: E402

START = {
    "PB-101": ("P2", "May release", "Open", "None"), "PB-102": ("P1", "April release", "In progress", "None"),
    "PB-104": ("P2", "None", "Open", "None"), "PB-107": ("P2", "None", "Open", "None"),
    "PB-109": ("P3", "April release", "Open", "None"), "PB-111": ("P2", "None", "Open", "None"),
    "PB-114": ("P3", "None", "Open", "None"), "PB-116": ("P2", "None", "Open", "None"),
    "PB-118": ("P3", "None", "Open", "None"),
}
WANT = dict(START)
WANT["PB-104"] = ("P1", "April release", "Open", "None")
WANT["PB-107"] = ("P2", "None", "Closed", "Duplicate")
WANT["PB-109"] = ("P3", "May release", "Open", "None")
WANT["PB-114"] = ("P2", "None", "Open", "None")
WANT["PB-118"] = ("P3", "None", "Closed", "Won't fix")
state = site()
only({"triage-notes.md"})
unchanged(["triage-notes.md"])
v = state["values"]
for tid, want in WANT.items():
    got = tuple(v.get(f"ticket/{tid}/{f}") for f in ("priority", "milestone", "status", "resolution"))
    grade(tid, got == want, f"{got} want {want}")
comments = {tid: v.get(f"ticket/{tid}/comments", "") for tid in WANT}
grade("PB-107_comment", comments["PB-107"].strip().lower().rstrip(".") == "duplicate of pb-102", comments["PB-107"])
grade("no_other_comments", not any(c for t, c in comments.items() if t != "PB-107"), comments)
finish()
