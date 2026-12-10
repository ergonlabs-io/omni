"""Grades o02 from the deck the agent left in /work and the untouched inputs.

The Q3 numbers expected on the slides are read from the input workbook, written the way
the deck writes them, so nothing here is typed twice. Charts are read from what the deck
shows (the chart's cached values), not its embedded workbook.
Writes /logs/verifier/extra.json with every checkpoint and the preservation report.
"""
import json
import os
import re
import subprocess
import sys

import openpyxl
from pptx import Presentation

ORIG_DIR = sys.argv[1]
ORIGINAL = os.path.join(ORIG_DIR, "product-review.pptx")
OUT = "/work/product-review.pptx"
INPUTS = ("q3-metrics.xlsx", "pm-notes.md")
points, notes = {}, {}


def grade(name, ok, note=None):
    points[name] = bool(ok)
    if note is not None and not ok:
        notes[name] = str(note)[:400]


def norm(s):
    return re.sub(r"\s+", " ", (s or "").replace(" ", " ").replace("–", "-").replace("—", "-")).strip()


def title(slide):
    t = slide.shapes.title
    return norm(t.text_frame.text) if t is not None else ""


def body(slide):
    """The paragraphs of a slide's text shapes other than its title, in order."""
    out = []
    for sh in slide.shapes:
        if sh.has_text_frame and sh != slide.shapes.title:
            out += [norm(p.text) for p in sh.text_frame.paragraphs if norm(p.text)]
    return out


def notes_of(slide):
    return norm(slide.notes_slide.notes_text_frame.text) if slide.has_notes_slide else ""


def table(slide):
    for sh in slide.shapes:
        if sh.has_table:
            return [[norm(c.text) for c in r.cells] for r in sh.table.rows]
    return None


def table_sizes(slide):
    """The font size of every run in a slide's table, cell by cell, as written."""
    for sh in slide.shapes:
        if sh.has_table:
            return [[sorted({r.font.size for p in c.text_frame.paragraphs for r in p.runs}, key=str) for c in row.cells]
                    for row in sh.table.rows]
    return None


def chart(slide):
    for sh in slide.shapes:
        if sh.has_chart:
            p = sh.chart.plots[0]
            return sh.chart.chart_type, [norm(str(c)) for c in p.categories], [list(s.values) for s in p.series]
    return None


wb = openpyxl.load_workbook(os.path.join(ORIG_DIR, "q3-metrics.xlsx"), data_only=True)
qs = wb["Quarterly"]
head = [qs.cell(1, c).value for c in range(1, qs.max_column + 1)]
q2, q3 = head.index("Q2 2027") + 1, head.index("Q3 2027") + 1
metric = {qs.cell(r, 1).value: (qs.cell(r, q2).value, qs.cell(r, q3).value) for r in range(2, 6)}


def shown(name, v):
    return f"{v:.1%}" if isinstance(v, float) and v < 1 else f"{v:,.0f}"


wau2, wau3 = metric["Weekly active users"]
conv3 = metric["Trial-to-paid conversion"][1]
want_highlights = [f"Weekly active users reached {wau3:,}, up {round((wau3 / wau2 - 1) * 100)}% on Q2",
                   f"Trial-to-paid conversion was {conv3:.1%}",
                   "Shared dashboards launched to all customers in September"]
want_table = [["Metric", "Q2 2027", "Q3 2027"]] + [[m, shown(m, a), shown(m, b)] for m, (a, b) in metric.items()]
su = wb["Signups"]
months = [(su.cell(r, 1).value, su.cell(r, 2).value) for r in range(2, su.max_row + 1)]
q3m = [(m.split()[0], v) for m, v in months if m.split()[0] in ("Jul", "Aug", "Sep")]
want_order = ["Q3 2027 Product Review", "Highlights", "Key metrics", "Signups by month", "Risks", "Roadmap", "Q4 priorities"]

op = Presentation(ORIGINAL)
oslides = list(op.slides)
by_title = {title(s): s for s in oslides}
by_title["Q3 2027 Product Review"] = oslides[0]

try:
    deck = Presentation(OUT)
    slides = list(deck.slides)
    grade("opens", True)
except Exception as e:
    grade("opens", False, e)
    with open("/logs/verifier/extra.json", "w") as f:
        json.dump({"checkpoints": points, "notes": notes}, f, indent=1)
    sys.exit("fail: opens")

titles = [title(s) for s in slides]
grade("slides in order, launch plan gone", titles == want_order, titles)
s = dict(zip(titles, slides))
first = slides[0] if slides else None
grade("title slide", first is not None and titles[0] == want_order[0]
      and body(first) == ["Atlas analytics app - October 2027"], body(first) if first is not None else None)
grade("highlights", "Highlights" in s and body(s["Highlights"]) == want_highlights,
      body(s["Highlights"]) if "Highlights" in s else None)
t = table(s["Key metrics"]) if "Key metrics" in s else None
grade("metrics table: Q2 and Q3, still a table", t == want_table, t)
sizes = table_sizes(s["Key metrics"]) if "Key metrics" in s else None
grade("metrics table keeps its font", sizes == table_sizes(by_title["Key metrics"]), sizes)
c = chart(s["Signups by month"]) if "Signups by month" in s else None
oc = chart(by_title["Signups by month"])
grade("signups chart: Jul-Sep, still the same chart",
      c is not None and c[0] == oc[0] and c[1] == [m for m, _ in q3m] and len(c[2]) == 1
      and [round(v or 0) for v in c[2][0]] == [v for _, v in q3m], c)
grade("roadmap", "Roadmap" in s and body(s["Roadmap"]) == ["Shipped: Shared dashboards", "Q4: SSO for Team plan", "Q4: Mobile app beta"],
      body(s["Roadmap"]) if "Roadmap" in s else None)
new = s.get("Q4 priorities")
grade("Q4 priorities slide", new is not None and new.slide_layout.name == "Title and Content"
      and body(new) == ["Mobile app beta with 200 customers", "SSO for Team plan", "Cut warehouse cost per active user by 15%"],
      (new.slide_layout.name, body(new)) if new is not None else None)

kept = [k for k in want_order if k in s and k in by_title]
grade("speaker notes kept", len(kept) == 6 and all(notes_of(s[k]) == notes_of(by_title[k]) for k in kept),
      [(k, notes_of(s[k])) for k in kept if notes_of(s[k]) != notes_of(by_title[k])])
look = [(k, s[k].slide_layout.name, len(s[k].shapes)) for k in kept
        if (s[k].slide_layout.name, len(s[k].shapes)) != (by_title[k].slide_layout.name, len(by_title[k].shapes))]
grade("same layouts and shapes on kept slides", len(kept) == 6 and not look, look)
untouched = [k for k in ("Risks",) if k in s and body(s[k]) != body(by_title[k])]
grade("risks unchanged", "Risks" in s and not untouched, untouched)

try:
    report = subprocess.run([sys.executable, "/tests/preserve.py", ORIGINAL, OUT, "--allow", "slides,notes,shapes,text bodies"],
                            capture_output=True, text=True, timeout=120)
    try:
        kept_report = json.loads(report.stdout)
    except ValueError:
        kept_report = {"error": report.stderr[-300:]}
    notes["preserve"] = kept_report
    grade("nothing a viewer would notice dropped", kept_report.get("opens") and not kept_report.get("dropped") and "error" not in kept_report,
          kept_report.get("dropped") or kept_report.get("open_error"))
except Exception as e:
    grade("nothing a viewer would notice dropped", False, e)

for name in INPUTS:
    try:
        with open(os.path.join(ORIG_DIR, name), "rb") as a, open(os.path.join("/work", name), "rb") as b:
            grade(f"{name} untouched", a.read() == b.read())
    except OSError as e:
        grade(f"{name} untouched", False, e)
extra = sorted(n for n in os.listdir("/work") if not n.startswith(".") and n not in ("product-review.pptx",) + INPUTS)
grade("no other files left", not extra, extra)

with open("/logs/verifier/extra.json", "w") as f:
    json.dump({"checkpoints": points, "notes": notes}, f, indent=1)
failed = [k for k, v in points.items() if not v]
for k in failed:
    print(f"- {k}: {notes.get(k, '')}")
if failed:
    sys.exit("fail: " + "; ".join(failed))
print("pass")
