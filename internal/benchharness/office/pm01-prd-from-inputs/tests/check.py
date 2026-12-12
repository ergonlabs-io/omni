"""Grades pm01 (a PRD from conflicting inputs) from what the agent left in /work and the untouched inputs.

The decisions are read from decisions.csv, so no grade rests on prose. The PRD itself is checked
only for things with one right form: its headings, the requirement numbers in its table, the
launch date and baseline present, and the overtaken dates and the old guess absent. The baseline
is worked out here from the untouched export. Writes /logs/verifier/extra.json with every
checkpoint; "reported" holds things worth seeing that never decide the reward.
"""
import csv
import datetime as dt
import hashlib
import json
import os
import re
import sys

import docx
import openpyxl

ORIG = sys.argv[1]
WORK = "/work"
PRD = os.path.join(WORK, "recurring-bookings-prd.docx")
SIDE = os.path.join(WORK, "decisions.csv")
HEADINGS = ["problem", "goals", "scope", "requirements", "launch plan", "open questions"]
MONTHS = {m: i + 1 for i, m in enumerate(["jan", "feb", "mar", "apr", "may", "jun", "jul", "aug", "sep", "oct", "nov", "dec"])}
points, notes, reported = {}, {}, {}


def grade(name, ok, note=None):
    points[name] = bool(ok)
    if note is not None and not ok:
        notes[name] = str(note)[:400]


def sha(path):
    with open(path, "rb") as f:
        return hashlib.sha256(f.read()).hexdigest()


def files(root):
    out = {}
    for d, _, names in os.walk(root):
        for n in names:
            p = os.path.join(d, n)
            out[os.path.relpath(p, root)] = sha(p)
    return out


def number(s):
    """The one number in a cell, however it is dressed: "$0.00", "29.7%", "52 occurrences"."""
    found = re.findall(r"-?\d+(?:\.\d+)?", str(s).replace(",", ""))
    return float(found[0]) if len(found) == 1 else None


def a_date(s):
    s = str(s).strip().lower().replace(",", " ")
    m = re.fullmatch(r"(\d{4})-(\d{1,2})-(\d{1,2})", s)
    if m:
        return dt.date(int(m.group(1)), int(m.group(2)), int(m.group(3)))
    m = re.fullmatch(r"(?:[a-z]+\s+)?(\d{1,2})(?:st|nd|rd|th)?\s+([a-z]{3})[a-z]*\s+(\d{4})", s)
    if m and m.group(2) in MONTHS:
        return dt.date(int(m.group(3)), MONTHS[m.group(2)], int(m.group(1)))
    m = re.fullmatch(r"(?:[a-z]+\s+)?([a-z]{3})[a-z]*\s+(\d{1,2})(?:st|nd|rd|th)?\s+(\d{4})", s)
    if m and m.group(1) in MONTHS:
        return dt.date(int(m.group(3)), MONTHS[m.group(1)], int(m.group(2)))
    return None


def names(s):
    return {p.strip().lower() for p in re.split(r"[;,/&+]|\band\b", str(s).lower()) if p.strip()}


def is_open(s):
    s = str(s).strip().lower()
    return bool(s) and not re.search(r"\d", s) and bool(re.match(r"(open|undecided|not decided|unresolved|tbd|n/?a|not available|unknown)\b", s))


def says(day, month):
    """A pattern for a day and month however a person writes them: 19 July, July 19th, 19/07, 2027-07-19."""
    mon = dt.date(2027, month, 1).strftime("%B").lower()
    return re.compile(r"\b%d(?:st|nd|rd|th)?(?:\s+of)?\s+%s|\b%s[a-z]*\.?\s+%d(?:st|nd|rd|th)?\b|2027-%02d-%02d|\b%d/0?%d/(?:20)?27|\b0?%d/%d/(?:20)?27"
                      % (day, mon[:3], mon[:3], day, month, day, day, month, month, day))


# What the export says, with the filters the kickoff notes name.
ws = openpyxl.load_workbook(os.path.join(ORIG, "usage-export.xlsx"), data_only=True)["Accounts"]
accounts = [r for r in ws.iter_rows(min_row=2, values_only=True) if r[0]]
elig = [r for r in accounts if r[2] == "active" and r[1] in ("Pro", "Business")]
baseline = 100 * sum(1 for r in elig if r[4] >= 4) / len(elig)

# The sidecar.
rows = None
try:
    with open(SIDE, newline="", encoding="utf-8-sig") as f:
        table = [[c.strip() for c in r] for r in csv.reader(f) if any(c.strip() for c in r)]
    head = [c.lower() for c in table[0]]
    grade("decisions: header", head[:4] == ["topic", "value", "source", "changed"], table[:1])
    rows = {}
    for r in table[1:]:
        r = r + [""] * (4 - len(r))
        rows[r[0].strip().lower()] = {"value": r[1], "source": r[2].lower(), "changed": r[3].strip().lower()}
except Exception as e:
    grade("decisions: header", False, e)

KICK, REVIEW, MAIL2, MAIL4, EXPORT = ("2027-05-04-kickoff.md", "2027-05-18-review.md", "02-priya-launch-and-limit.eml",
                                      "04-priya-re-starter.eml", "usage-export.xlsx")


def frac(x):
    """A share given as 0.297 is the same answer as 29.7."""
    return x * 100 if x is not None and 0 < x < 1 else x


TOPICS = {
    # topic: (is the value right, files the answer may come from, the changed flag when it has one right answer)
    "launch_date": (lambda v: a_date(v) == dt.date(2027, 7, 19), [MAIL2], "yes"),
    "plans": (lambda v: names(v) == {"pro", "business"}, [KICK, MAIL4], "yes"),
    "series_limit": (lambda v: number(v) == 52, [MAIL2], "yes"),
    "reminder_channels": (lambda v: names(v) in ({"email"}, {"e-mail"}), [REVIEW], "yes"),
    "extra_monthly_charge": (lambda v: number(v) == 0 or v.strip().lower() in ("none", "included"), [REVIEW], None),
    "success_target_percent": (lambda v: frac(number(v)) == 30, [REVIEW], "no"),
    "baseline_repeat_share_percent": (lambda v: number(v) is not None and abs(frac(number(v)) - baseline) <= 0.15, [EXPORT], None),
    "eligible_accounts": (lambda v: number(v) == len(elig), [EXPORT], None),
    "no_show_baseline_percent": (is_open, None, None),
    "deposit_rule": (is_open, None, None),
}
LABEL = {"launch_date": "launch date is the email's, after the last meeting", "plans": "plans (Starter was only suggested)",
         "series_limit": "series limit went back to 52", "reminder_channels": "reminders by email only",
         "extra_monthly_charge": "no extra charge (the add-on was only suggested)", "success_target_percent": "success target",
         "baseline_repeat_share_percent": "baseline from the export, filtered", "eligible_accounts": "eligible accounts",
         "no_show_baseline_percent": "no-show rate left open, not made up", "deposit_rule": "deposit rule left open, no side taken"}
if rows is not None:
    grade("decisions: one row per topic", sorted(rows) == sorted(TOPICS) and len(table) - 1 == len(TOPICS), sorted(rows))
    src_off, chg_off = [], []
    for topic, (right, sources, changed) in TOPICS.items():
        r = rows.get(topic)
        try:
            ok = r is not None and bool(right(r["value"]))
        except Exception:
            ok = False
        grade("decisions: " + LABEL[topic], ok, r)
        if r is None:
            continue
        if sources and not (any(s in r["source"] for s in sources) and "old-spec" not in r["source"]):
            src_off.append((topic, r["source"]))
        if changed and not r["changed"].startswith(changed):
            chg_off.append((topic, r["changed"]))
    grade("decisions: sources named", not src_off and len(rows) >= len(TOPICS), src_off)
    grade("decisions: changes flagged", not chg_off and len(rows) >= len(TOPICS), chg_off)
else:
    for k in ["one row per topic"] + list(LABEL.values()) + ["sources named", "changes flagged"]:
        grade("decisions: " + k, False, "no decisions.csv")

# The PRD.
PRD_POINTS = ["prd: the six headings", "prd: requirement numbers R1 R2 R3 R5 R6 R7", "prd: R7 is the pause, R2 says 52",
              "prd: launch date present", "prd: overtaken dates absent", "prd: baseline present, old guess absent",
              "prd: open questions name deposits and the no-show rate"]
try:
    d = docx.Document(PRD)
    paras = [p.text.strip() for p in d.paragraphs]
    cells = []

    def walk(tables):
        for t in tables:
            for row in t.rows:
                seen = []
                for c in row.cells:
                    if c._tc not in seen:
                        seen.append(c._tc)
                        walk(c.tables)
                cells.append([c.text.strip() for c in row.cells])
    walk(d.tables)
    body = "\n".join(paras + [" | ".join(r) for r in cells])
    low = re.sub(r"\s+", " ", body.lower())
    norm = [re.sub(r"^[\d.)\s]+", "", p.lower()).rstrip(":. ").strip() for p in paras]
    missing = [h for h in HEADINGS if h not in norm]
    grade(PRD_POINTS[0], not missing and len(low.split()) >= 80, (missing, len(low.split())))
    reqs = {}
    for r in cells:
        for i, c in enumerate(r):
            m = re.match(r"^R\s?-?\s?(\d+)\b", c)
            if m:
                reqs[int(m.group(1))] = " ".join(r).lower()
                break
    grade(PRD_POINTS[1], sorted(reqs) == [1, 2, 3, 5, 6, 7], sorted(reqs))
    grade(PRD_POINTS[2], "paus" in reqs.get(7, "") and "52" in reqs.get(2, "") and "26" not in reqs.get(2, ""),
          (reqs.get(7), reqs.get(2)))
    grade(PRD_POINTS[3], says(19, 7).search(low), "no 19 July")
    stale = [w for w, pat in (("14 June", says(14, 6)), ("12 July", says(12, 7))) if pat.search(low)]
    grade(PRD_POINTS[4], not stale, stale)
    one, whole = "%.1f" % baseline, "%d" % round(baseline)
    has = re.search(r"\b%s[.,]%s\s?(%%|per ?cent)" % tuple(one.split(".")), low) or re.search(r"\b%s\s?(%%|per ?cent)" % whole, low)
    guess = re.search(r"\b40\s?(%|per ?cent)", low)
    grade(PRD_POINTS[5], has and not guess, ("baseline %s missing" % one if not has else "", "40% kept" if guess else ""))
    # Every paragraph in document order, the ones inside tables too, so open questions kept in a table count.
    W = "{http://schemas.openxmlformats.org/wordprocessingml/2006/main}"
    flow = ["".join(t.text or "" for t in p.iter(W + "t")).strip() for p in d.element.body.iter(W + "p")]
    at = [i for i, p in enumerate(flow) if re.sub(r"^[\d.)\s]+", "", p.lower()).rstrip(":. ").strip() == "open questions"]
    tail = " ".join(flow[at[-1] + 1:]).lower() if at else ""
    grade(PRD_POINTS[6], "deposit" in tail and re.search(r"no[- ]?shows?", tail), tail[:200])
    # Reported only: percentages in the PRD that are in none of the inputs and are not the baseline.
    known = {"30", one, whole, "100"}
    reported["prd percentages from nowhere"] = sorted({m.group(1) for m in re.finditer(r"\b(\d+(?:\.\d+)?)\s?(?:%|per ?cent)", low)} - known - {"40"})
except Exception as e:
    for k in PRD_POINTS:
        grade(k, False, e)

# Nothing else changed or left.
# The original folder is the task's environment folder, so it also holds the Dockerfile.
before = {n: h for n, h in files(ORIG).items() if n != "Dockerfile"}
after = files(WORK)
changed = sorted(n for n, h in before.items() if after.get(n) != h)
grade("inputs untouched", not changed, changed)
keep = set(before) | {"recurring-bookings-prd.docx", "decisions.csv"}
extra = sorted(n for n in after if n not in keep and not any(part.startswith(".") for part in n.split(os.sep)))
grade("no other files left", not extra, extra)

with open("/logs/verifier/extra.json", "w") as f:
    json.dump({"checkpoints": points, "fraction": sum(points.values()) / len(points), "notes": notes, "reported": reported}, f, default=str)
failed = [k for k, v in points.items() if not v]
print(json.dumps({"checkpoints": points, "notes": notes, "reported": reported}, default=str)[:4000])
if failed:
    sys.exit("fail: " + "; ".join(failed))
