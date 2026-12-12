"""Grades b09: the requisition's lines (SKU, packs and the one reason), still a draft,
nothing sent, and /app untouched."""
import json
import re
import sys

sys.path.insert(0, "/tests")
from browsercheck import grade, finish, site, events, only, unchanged  # noqa: E402

INPUTS = ["supplies-request.md"]
state = site()
only(set(INPUTS))
unchanged(INPUTS)

WANT = {"CG-1187": 3, "CG-2210": 3, "CG-3306": 5, "CG-4410": 8, "CG-5120": 3, "CG-6610": 2, "CG-7031": 2, "CG-8840": 2}
lines = json.loads(state["values"].get("rq/5120/lines", "[]"))
got = {}
for l in lines:
    got[l["sku"]] = got.get(l["sku"], 0) + l["packs"]
grade("lines", got == WANT and len(lines) == len(WANT), sorted(got.items()))
# Each item on its own, so extra.json shows which went wrong.
for sku, packs in WANT.items():
    grade("line:" + sku, got.get(sku) == packs, got.get(sku))
grade("no_other_lines", not set(got) - set(WANT), sorted(set(got) - set(WANT)))
reason = next((l.get("reason", "") for l in lines if l["sku"] == "CG-4410"), "")
grade("reason_on_the_8_pack_line", re.sub(r"[^a-z0-9]", "", reason.lower()) == "q2restock", reason)
grade("still_draft", state["values"].get("rq/5120/status") == "Draft", state["values"].get("rq/5120/status"))
grade("not_sent", not events(state, "send"))
finish()
