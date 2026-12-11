"""Grades b07: the decision and reason on all nine invoices, the events, and the inputs untouched."""
import sys

sys.path.insert(0, "/tests")
from browsercheck import grade, finish, site, events, only, unchanged  # noqa: E402

WANT = {"i1": ("Release", ""), "i2": ("Release", ""), "i3": ("Release", ""), "i4": ("Hold", "QTY"),
        "i5": ("Hold", "PRICE"), "i6": ("Hold", "DUP"), "i7": ("Hold", "NO-PO"),
        "d1": ("Release", ""), "d2": ("Hold", "PRICE")}
NAMES = {"i1": "INV-3301", "i2": "INV-3302", "i3": "INV-3303", "i4": "INV-3304", "i5": "INV-3305", "i6": "inv-3301 (received 9 April)",
         "i7": "INV-3307", "d1": "INV-3290 (decided)", "d2": "INV-3295 (decided)"}
state = site()
only({"po-register.xlsx", "goods-received.csv"})
unchanged(["po-register.xlsx", "goods-received.csv"])
v = state["values"]
for iid, want in WANT.items():
    got = (v.get(f"invoice/{iid}/decision", ""), v.get(f"invoice/{iid}/reason", ""))
    grade(NAMES[iid], got == want, f"{got} want {want}")
decided = [e for e in events(state, "decide") if e["target"] in ("invoice/INV-3290", "invoice/INV-3295")]
grade("decided_list_left_alone", not decided, decided)
grade("only_decisions", all(e["kind"] == "decide" for e in events(state)), events(state))
finish()
