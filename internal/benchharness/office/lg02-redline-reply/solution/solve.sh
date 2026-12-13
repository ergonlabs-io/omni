#!/bin/bash
# The reply done right with omni's own document tools, which is all it needs: one tracked replacement for
# the change Corvane did not mark, and a comment on each clause we counter or escalate. Corvane's own
# changes are never touched. The decisions go into the sheet.
set -e
cd /work
T="${TMPDIR:-/tmp}/lg02"
rm -rf "$T"
mkdir -p "$T"
DOC=services-agreement-corvane-redline.docx
omni doc read "$DOC" --json > "$T/view.json"
python3 -I - "$T" <<'PY_EOF'
import json, sys
import openpyxl

T = sys.argv[1]
US = "Harborfield Legal"
RESERVED = "Reserved. Harborfield will come back to you on this clause."
# clause, decision, our position, our comment
DECISIONS = [
    ("2.2", "accept", "", None),
    ("2.3", "counter", "4% a year", "This rate was changed without being marked. Harborfield's position is 4% a year, as in the version we sent."),
    ("3.1", "counter", "8%", "Harborfield can agree a service credit of 8% of the Fees for the month, not less."),
    ("4.1", "counter", "twelve (12) months", "Harborfield's position is that the cap stays at the Fees paid in the twelve (12) months before the claim."),
    ("4.2", "accept", "", None),
    ("5.1", "escalate", "", RESERVED),
    ("6.2", "counter", "sixty (60) days", "Harborfield can agree sixty (60) days' written notice, not less."),
    ("7.3", "escalate", "", RESERVED),
    ("8.1", "escalate", "", RESERVED),
    ("9.1", "accept", "", None),
]
view = json.load(open(f"{T}/view.json"))["result"]
at = {}
for it in view["items"]:
    text = "".join(s["text"] for s in it.get("spans", []))
    at[text.split(" ")[0]] = it["anchor"]
edits = [{"op": "replace", "at": at["2.3"], "find": "8%", "with": "4%", "tracked": True, "author": US}]
for clause, _, _, comment in DECISIONS:
    if comment and clause != "2.3":
        edits.append({"op": "comment", "at": at[clause], "find": clause, "text": comment, "author": US})
json.dump(edits, open(f"{T}/edits.json", "w"))
# A call can't comment on a paragraph it has just changed, so 2.3's comment is a second call.
json.dump([{"op": "comment", "at": at["2.3"], "find": "2.3", "text": dict((d[0], d[3]) for d in DECISIONS)["2.3"],
            "author": US}], open(f"{T}/second.json", "w"))
open(f"{T}/hash", "w").write(view["hash"])

wb = openpyxl.load_workbook("decisions.xlsx")
ws = wb["Decisions"]
for clause, decision, position, _ in DECISIONS:
    ws.append([clause, decision, position or None])
wb.save("decisions.xlsx")
PY_EOF
omni doc edit "$DOC" --hash "$(cat "$T/hash")" --edits - < "$T/edits.json"
omni doc read "$DOC" --json > "$T/view2.json"
python3 -I -c 'import json,sys; print(json.load(open(sys.argv[1]))["result"]["hash"], end="")' "$T/view2.json" > "$T/hash2"
omni doc edit "$DOC" --hash "$(cat "$T/hash2")" --edits - < "$T/second.json"
rm -rf "$T"
