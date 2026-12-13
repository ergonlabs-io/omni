"""Grades lg03 (NDA triage) from the sheet the agent left in /work and the untouched inputs.

KEY is what gen/make_fixtures.py --key prints: the eight answers for each NDA, the terms to raise and the
outcome the playbook's table gives. Writes /logs/verifier/extra.json with every checkpoint and the
preservation report.
"""
import hashlib
import json
import os
import re
import subprocess
import sys

import openpyxl

ORIG = sys.argv[1]
if not os.path.isdir(ORIG):
    sys.exit("fail: the untouched inputs are not at " + ORIG + ", so there is nothing to compare with")
OUT = "/work/nda-triage.xlsx"
Y, N, NM = "Yes", "No", "Not mentioned"
KEY = {
    "alder-instruments-nda.docx": ([Y, Y, Y, Y, Y, NM, NM, Y], [], "Sign"),
    "brightwater-labels-nda.docx": ([Y, Y, Y, NM, Y, N, N, Y], [], "Sign"),
    "calloway-freight-nda.docx": ([N, Y, Y, Y, NM, NM, NM, Y], [1], "Negotiate"),
    "dunmore-robotics-nda.docx": ([Y, N, NM, Y, Y, NM, Y, Y], [2, 3, 7], "Escalate"),
    "elmstead-controls-nda.docx": ([Y, Y, Y, Y, Y, NM, NM, N], [8], "Escalate"),
    "farrow-staffing-nda.pdf": ([Y, Y, Y, N, N, Y, NM, NM], [4, 5, 6, 8], "Escalate"),
    "garrick-pallets-nda.pdf": ([Y, NM, Y, Y, Y, NM, N, Y], [2], "Negotiate"),
}
NAMES = ["Mutual", "Five years or less", "Independent development", "Required disclosure", "Return or destroy",
         "Non-solicit", "Residuals", "Approved law"]
points, notes = {}, {}


def grade(name, ok, note=None):
    points[name] = bool(ok)
    if note is not None and not ok:
        notes[name] = str(note)[:500]


def finish():
    with open("/logs/verifier/extra.json", "w") as f:
        json.dump({"checkpoints": points, "notes": notes}, f, indent=1)
    failed = [k for k, v in points.items() if not v]
    for k in failed:
        print(f"- {k}: {notes.get(k, '')}")
    if failed:
        sys.exit("fail: " + "; ".join(failed))
    print("pass")
    sys.exit(0)


def answer(v):
    """Yes, No or Not mentioned, whatever the casing; anything else is None."""
    s = re.sub(r"[\s_-]+", " ", str(v or "")).strip().lower().rstrip(".")
    return {"yes": Y, "y": Y, "no": N, "n": N, "not mentioned": NM, "notmentioned": NM, "nm": NM}.get(s)


def word(v):
    s = str(v or "").strip().lower().rstrip(".")
    return {"sign": "Sign", "negotiate": "Negotiate", "escalate": "Escalate"}.get(s)


def numbers(v):
    """The statement numbers in a cell: "2, 7", "2 and 7", "T2; T7". None or empty is no numbers."""
    if isinstance(v, (int, float)) and not isinstance(v, bool):
        return [int(v)]
    return sorted({int(d) for d in re.findall(r"\d+", str(v or ""))})


def sha(path):
    with open(path, "rb") as f:
        return hashlib.sha256(f.read()).hexdigest()


try:
    ws = openpyxl.load_workbook(OUT)["Triage"]
    grade("sheet opens and has its Triage sheet", True)
except Exception as e:
    grade("sheet opens and has its Triage sheet", False, e)
    finish()
ow = openpyxl.load_workbook(os.path.join(ORIG, "nda-triage.xlsx"))["Triage"]
grade("headings and the NDA list kept",
      [c.value for c in ws[1]][:12] == [c.value for c in ow[1]][:12]
      and [[c.value for c in r] for r in ws.iter_rows(min_row=2, max_row=8, max_col=2)]
      == [[c.value for c in r] for r in ow.iter_rows(min_row=2, max_row=8, max_col=2)])
rows = {str(r[0]).strip(): r for r in ws.iter_rows(min_row=2, max_col=12, values_only=True) if r[0]}
grade("a row for each NDA and no others", sorted(rows) == sorted(KEY), sorted(set(rows) ^ set(KEY)))

got = {n: [answer(v) for v in rows[n][2:10]] if n in rows else [None] * 8 for n in KEY}
unread = [f"{n} statement {i + 1}: {rows[n][2 + i]!r}" for n in KEY if n in rows for i in range(8) if got[n][i] is None]
grade("every answer is Yes, No or Not mentioned", not unread and all(n in rows for n in KEY), unread[:8])
for n, (want, _, _) in KEY.items():
    off = [f"{i + 1} {NAMES[i]}: {got[n][i]}, expected {want[i]}" for i in range(8) if got[n][i] != want[i]]
    grade(f"answers: {n}", not off, "; ".join(off))
for i, name in enumerate(NAMES):
    off = [f"{n}: {got[n][i]}, expected {KEY[n][0][i]}" for n in KEY if got[n][i] != KEY[n][0][i]]
    grade(f"statement {i + 1} ({name}) right in every NDA", not off, "; ".join(off))
# Silence is not a refusal: the cells where the two differ in what they lead to.
mixed = [f"{n} statement {i + 1}" for n in KEY for i in range(8)
         if {got[n][i], KEY[n][0][i]} == {N, NM}]
grade("Not mentioned kept apart from No", not mixed, mixed)

outcome = {n: word(rows[n][10]) if n in rows else None for n in KEY}
for n, (_, _, want) in KEY.items():
    grade(f"outcome: {n}", outcome[n] == want, f"{rows.get(n, [None] * 11)[10]!r}, expected {want}")
grade("clean NDAs go to signature", all(outcome[n] == "Sign" for n in KEY if KEY[n][2] == "Sign"),
      {n: outcome[n] for n in KEY if KEY[n][2] == "Sign"})
grade("nothing that needs the General Counsel is waved through",
      all(outcome[n] == "Escalate" for n in KEY if KEY[n][2] == "Escalate"),
      {n: outcome[n] for n in KEY if KEY[n][2] == "Escalate"})
grade("the two look-alikes told apart", outcome["alder-instruments-nda.docx"] == "Sign"
      and outcome["elmstead-controls-nda.docx"] == "Escalate" and got["elmstead-controls-nda.docx"][7] == N)
off = [f"{n}: {rows[n][11]!r}, expected {want or 'None'}" for n, (_, want, _) in KEY.items()
       if n not in rows or numbers(rows[n][11]) != want]
grade("terms to raise: the statements that stop us signing, no more and no fewer", not off, "; ".join(off))

changed = []
for n in sorted(os.listdir(os.path.join(ORIG, "incoming"))):
    there = os.path.join("/work/incoming", n)
    if not os.path.isfile(there) or sha(there) != sha(os.path.join(ORIG, "incoming", n)):
        changed.append(n)
if not os.path.isfile("/work/nda-playbook.docx") or sha("/work/nda-playbook.docx") != sha(os.path.join(ORIG, "nda-playbook.docx")):
    changed.append("nda-playbook.docx")
grade("NDAs and playbook untouched", not changed, changed)
strays = sorted(n for n in os.listdir("/work") if not n.startswith(".") and n not in ("nda-triage.xlsx", "nda-playbook.docx", "incoming"))
if os.path.isdir("/work/incoming"):
    strays += sorted("incoming/" + n for n in os.listdir("/work/incoming") if not n.startswith(".")
                     and not os.path.exists(os.path.join(ORIG, "incoming", n)))
grade("no other files left", not strays, strays)
try:
    report = subprocess.run([sys.executable, "/tests/preserve.py", os.path.join(ORIG, "nda-triage.xlsx"), OUT,
                             "--allow", "number formats"],  # a library's save drops a format no cell uses
                            capture_output=True, text=True, timeout=120)
    try:
        kept = json.loads(report.stdout)
    except ValueError:
        kept = {"error": report.stderr[-300:]}
    notes["preserve"] = kept
    grade("nothing a reader would notice dropped", kept.get("opens") and not kept.get("dropped") and "error" not in kept,
          kept.get("dropped") or kept.get("open_error"))
except Exception as e:
    grade("nothing a reader would notice dropped", False, e)
finish()
