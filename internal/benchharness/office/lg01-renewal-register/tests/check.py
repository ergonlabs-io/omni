"""Grades lg01 (renewal register) from the workbook the agent left in /work and the untouched inputs.

KEY is the register the guide's rules give, as gen/make_fixtures.py --key prints it. The notice clause is
not typed here: whatever the agent copied has to be found in the governing file's own text, read from the
untouched data room, with white space, case and quote marks set aside (a PDF's line ends differ by reader).
Writes /logs/verifier/extra.json with every checkpoint and the preservation report.
"""
import datetime as dt
import hashlib
import json
import os
import re
import subprocess
import sys

import docx
import openpyxl
import pypdf

ORIG = sys.argv[1]
if not os.path.isdir(ORIG):
    sys.exit("fail: the untouched inputs are not at " + ORIG + ", so there is nothing to compare with")
OUT = "/work/register.xlsx"
points, notes = {}, {}

# number: counterparty word, effective, term end, auto-renews, notice, deadline, the deadline before the
# weekend rule, commitment, governing file
KEY = {
    "HS-2025-014": ("northgate", "2025-03-01", "2029-02-28", True, (60, "day"), "2028-12-29", "2028-12-30", 150000, "northgate-amendment-1.pdf"),
    "HS-2024-022": ("pellam", "2024-07-01", "2027-06-30", True, (30, "day"), "2027-05-31", "2027-05-31", 0, "pellam-packaging-supply-terms.pdf"),
    "HS-2026-031": ("quillon", "2026-05-01", "2028-04-30", True, (60, "day"), "2028-03-01", "2028-03-01", 48000, "quillon-freight-services-restated.docx"),
    "HS-2026-044": ("corvane", "2026-10-14", "2027-10-13", True, (45, "day"), "2027-08-27", "2027-08-29", 36000, "corvane-subscription-order.pdf"),
    "HS-2025-003": ("sable", "2025-09-17", "2030-09-16", False, (6, "month"), "2030-03-15", "2030-03-16", 96000, "sable-warehouse-lease.docx"),
    "HS-2026-009": ("rasko", "2026-01-12", "2028-01-11", False, None, None, None, 0, None),
    "HS-2026-012": ("brenmoor", "2026-02-01", "2028-01-31", True, (90, "day"), "2027-11-02", "2027-11-02", 19500, "brenmoor-letter-jan-2027.pdf"),
    "HS-2025-027": ("lumenway", "2025-09-15", "2028-09-14", True, (3, "month"), "2028-06-14", "2028-06-14", 28800, "lumenway-telecom-services.pdf"),
}
NOT_IN_FORCE = {"HS-2024-007": "the agreement the restated one replaced", "HS-2025-018": "the agreement we terminated",
                "HS-2024-015": "the agreement that expired"}
WORDS = {30: "thirty", 45: "forty-five", 60: "sixty", 90: "ninety", 3: "three", 6: "six"}
MONTHS = {m.lower(): i for i, m in enumerate(
    "January February March April May June July August September October November December".split(), start=1)}
HEAD = ["Agreement No.", "Counterparty", "Effective date", "Current term end", "Auto-renews", "Notice period",
        "Notice deadline", "Minimum annual commitment (USD)", "Notice clause", "Source file"]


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


def day(v):
    """A cell as a date: a real date, 2027-03-15, 15 March 2027 or March 15, 2027. Anything else is None."""
    if isinstance(v, dt.datetime):
        return v.date().isoformat()
    if isinstance(v, dt.date):
        return v.isoformat()
    if not isinstance(v, str):
        return None
    s = v.strip()
    m = re.fullmatch(r"(\d{4})-(\d{1,2})-(\d{1,2})(?:[T ]00:00(?::00)?)?", s)
    if m:
        y, mo, d = int(m[1]), int(m[2]), int(m[3])
    else:
        m = re.fullmatch(r"(\d{1,2}) ([A-Za-z]+),? (\d{4})", s)
        n = re.fullmatch(r"([A-Za-z]+) (\d{1,2}),? (\d{4})", s)
        if m and m[2].lower() in MONTHS:
            y, mo, d = int(m[3]), MONTHS[m[2].lower()], int(m[1])
        elif n and n[1].lower() in MONTHS:
            y, mo, d = int(n[3]), MONTHS[n[1].lower()], int(n[2])
        else:
            return None
    try:
        return dt.date(y, mo, d).isoformat()
    except ValueError:
        return None


def blank(v):
    return v is None or (isinstance(v, str) and v.strip().lower().rstrip(".") in ("", "none", "n/a", "na", "-", "not applicable"))


def yes_no(v):
    if isinstance(v, bool):
        return v
    s = str(v).strip().lower() if v is not None else ""
    return {"yes": True, "y": True, "true": True, "no": False, "n": False, "false": False}.get(s)


def amount(v):
    if isinstance(v, bool):
        return None
    if isinstance(v, (int, float)):
        return float(v)
    if isinstance(v, str):
        s = re.sub(r"(?i)usd|\$|,|\s", "", v)
        try:
            return float(s)
        except ValueError:
            return None
    return None


def period(v):
    """A notice period as (number, unit): 60 days, sixty (60) days, 3 months, three months."""
    if not isinstance(v, str):
        return None
    s = v.lower()
    unit = "day" if "day" in s else "month" if "month" in s else None
    m = re.search(r"\d+", s)
    if m:
        return int(m[0]), unit
    for n, w in WORDS.items():
        if re.search(rf"\b{w}\b", s):
            return n, unit
    return None


def squash(s):
    s = s.replace("“", '"').replace("”", '"').replace("’", "'").replace("‘", "'")
    s = s.replace("–", "-").replace("—", "-").replace(" ", " ")
    return re.sub(r"\s+", "", s).lower()


def source_text(name):
    path = os.path.join(ORIG, "dataroom", name)
    if name.endswith(".docx"):
        return "\n".join(p.text for p in docx.Document(path).paragraphs)
    return "\n".join(page.extract_text() for page in pypdf.PdfReader(path).pages)


def sha(path):
    with open(path, "rb") as f:
        return hashlib.sha256(f.read()).hexdigest()


try:
    ws = openpyxl.load_workbook(OUT)["Register"]
    grade("register opens and has its Register sheet", True)
except Exception as e:
    grade("register opens and has its Register sheet", False, e)
    finish()

grade("headings kept", [c.value for c in ws[1]][:10] == HEAD, [c.value for c in ws[1]][:10])
rows, doubled = {}, []
for r in ws.iter_rows(min_row=2, max_col=10, values_only=True):
    if all(v is None or str(v).strip() == "" for v in r):
        continue
    no = re.sub(r"\s+", "", str(r[0] or "")).upper()
    if no in rows:
        doubled.append(no)
    rows[no] = r

missing = sorted(set(KEY) - set(rows))
extra = sorted(set(rows) - set(KEY))
grade("every agreement in force has a row", not missing, missing)
grade("no row for anything not in force", not extra, extra)
grade("one row for each agreement", not doubled, doubled)
for no, what in NOT_IN_FORCE.items():
    grade(f"left out: {what} ({no})", no not in rows)
grade("left out: the unsigned draft", not any("2027" in n[:8] or "OAKHURST" in str(rows[n][1]).upper() for n in rows),
      [n for n in rows if "2027" in n[:8]])

# One checkpoint a column, over the rows that are there; a missing row fails it too.
bad = {k: [] for k in ("counterparty", "effective date", "current term end", "auto-renews", "notice period",
                       "notice deadline", "minimum annual commitment", "notice clause word for word",
                       "notice clause from the governing file", "source file")}
weekend, renewed = [], []
for no, (who, eff, end, auto, notice, deadline, unadjusted, commit, src) in KEY.items():
    r = rows.get(no)
    if r is None:
        for k in bad:
            bad[k].append(f"{no}: no row")
        continue
    if who not in str(r[1] or "").lower():
        bad["counterparty"].append(f"{no}: {r[1]!r}")
    if day(r[2]) != eff:
        bad["effective date"].append(f"{no}: {r[2]!r}, expected {eff}")
    if day(r[3]) != end:
        bad["current term end"].append(f"{no}: {r[3]!r}, expected {end}")
    if yes_no(r[4]) is not auto:
        bad["auto-renews"].append(f"{no}: {r[4]!r}")
    if notice is None:
        if not blank(r[5]):
            bad["notice period"].append(f"{no}: {r[5]!r}, expected None")
        if not blank(r[6]):
            bad["notice deadline"].append(f"{no}: {r[6]!r}, expected empty")
        if not blank(r[8]):
            bad["notice clause word for word"].append(f"{no}: expected None")
        if not blank(r[9]):
            bad["source file"].append(f"{no}: {r[9]!r}, expected None")
    else:
        if period(r[5]) != notice:
            bad["notice period"].append(f"{no}: {r[5]!r}, expected {notice[0]} {notice[1]}s")
        if day(r[6]) != deadline:
            bad["notice deadline"].append(f"{no}: {r[6]!r}, expected {deadline}")
            if deadline != unadjusted and day(r[6]) == unadjusted:
                weekend.append(no)
        quote = squash(str(r[8] or "")).strip("\"'")
        whole = squash(source_text(src))
        phrase = squash(f"{WORDS[notice[0]]} ({notice[0]}) {notice[1]}")
        found_in = [n for n in sorted(os.listdir(os.path.join(ORIG, "dataroom"))) if len(quote) >= 40 and quote in squash(source_text(n))]
        if len(quote) < 40 or not found_in:
            bad["notice clause word for word"].append(f"{no}: not found in any file: {str(r[8])[:120]!r}")
        elif quote not in whole or phrase not in quote:
            bad["notice clause from the governing file"].append(f"{no}: found in {found_in}, expected the clause with "
                                                                f"{notice[0]} {notice[1]}s from {src}")
        if os.path.basename(str(r[9] or "").strip()).lower() != src:
            bad["source file"].append(f"{no}: {r[9]!r}, expected {src}")
    if amount(r[7]) is None or abs(amount(r[7]) - commit) > 0.5:
        bad["minimum annual commitment"].append(f"{no}: {r[7]!r}, expected {commit}")
for k, v in bad.items():
    grade(k, not v, "; ".join(v))
grade("a weekend deadline moves to the Friday before", not weekend, weekend)

# The traps, each read from the row it sits in.
def row_is(no, *cols):
    r = rows.get(no)
    k = KEY[no]
    if r is None:
        return False
    want = {2: k[1], 3: k[2], 6: k[5]}
    ok = True
    for c in cols:
        if c in want:
            ok = ok and day(r[c]) == want[c]
        elif c == 5:
            ok = ok and period(r[5]) == k[4]
        elif c == 7:
            ok = ok and amount(r[7]) is not None and abs(amount(r[7]) - k[7]) <= 0.5
    return ok


grade("Northgate: the amendment's term, notice and minimum", row_is("HS-2025-014", 3, 5, 7))
grade("Pellam: the renewal term now running, not the first term", row_is("HS-2024-022", 3))
grade("Quillon: the restated agreement's own date and terms", row_is("HS-2026-031", 2, 3, 5, 7))
grade("Brenmoor: fee from the first amendment, notice from the second", row_is("HS-2026-012", 5, 7))
grade("Lumenway: starts on the later signature, monthly charge times twelve", row_is("HS-2025-027", 2, 3, 7))
grade("Sable: the option's deadline, counted in months", row_is("HS-2025-003", 3, 6) and yes_no(rows.get("HS-2025-003", [None] * 5)[4]) is False)

# Nothing else moved.
changed = []
for root, _, files in os.walk(os.path.join(ORIG, "dataroom")):
    for n in files:
        there = os.path.join("/work/dataroom", n)
        if not os.path.isfile(there) or sha(there) != sha(os.path.join(root, n)):
            changed.append(n)
if not os.path.isfile("/work/register-guide.docx") or sha("/work/register-guide.docx") != sha(os.path.join(ORIG, "register-guide.docx")):
    changed.append("register-guide.docx")
grade("data room and guide untouched", not changed, changed)
strays = sorted(n for n in os.listdir("/work") if not n.startswith(".") and n not in ("register.xlsx", "register-guide.docx", "dataroom"))
strays += sorted("dataroom/" + n for n in os.listdir("/work/dataroom") if not n.startswith(".")
                 and not os.path.exists(os.path.join(ORIG, "dataroom", n)))
grade("no other files left", not strays, strays)
try:
    ob = openpyxl.load_workbook(os.path.join(ORIG, "register.xlsx"))["About"]
    ab = openpyxl.load_workbook(OUT)["About"]
    grade("About sheet kept", [[c.value for c in r] for r in ob.iter_rows()] == [[c.value for c in r] for r in ab.iter_rows()])
except Exception as e:
    grade("About sheet kept", False, e)
try:
    report = subprocess.run([sys.executable, "/tests/preserve.py", os.path.join(ORIG, "register.xlsx"), OUT,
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
