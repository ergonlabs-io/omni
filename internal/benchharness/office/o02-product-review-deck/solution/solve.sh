#!/bin/bash
# The python way, done right: python-pptx changes the text run by run so its formatting
# stays, gives the chart new data, and moves and drops slides in the slide list.
set -e
cd /work
python3 - <<'PY_EOF'
import openpyxl
from pptx import Presentation
from pptx.chart.data import CategoryChartData

wb = openpyxl.load_workbook("q3-metrics.xlsx", data_only=True)
q = wb["Quarterly"]
head = [c.value for c in q[1]]
q2, q3 = head.index("Q2 2027"), head.index("Q3 2027")
m = {r[0].value: (r[q2].value, r[q3].value) for r in q.iter_rows(min_row=2, max_row=5)}
fmt = lambda v: f"{v:.1%}" if isinstance(v, float) and v < 1 else f"{v:,.0f}"

prs = Presentation("product-review.pptx")
S = {s.shapes.title.text: s for s in prs.slides}

def set_text(par, text):
    par.runs[0].text = text
    for r in par.runs[1:]:
        r._r.getparent().remove(r._r)

def set_lines(shape, lines):
    for par, line in zip(shape.text_frame.paragraphs, lines):
        set_text(par, line)

t = S["Q2 2027 Product Review"]
set_text(t.shapes.title.text_frame.paragraphs[0], "Q3 2027 Product Review")
set_text(t.placeholders[1].text_frame.paragraphs[0], "Atlas analytics app - October 2027")

w2, w3 = m["Weekly active users"]
set_lines(S["Highlights"].placeholders[1], [f"Weekly active users reached {w3:,}, up {round((w3 / w2 - 1) * 100)}% on Q2",
                                            f"Trial-to-paid conversion was {m['Trial-to-paid conversion'][1]:.1%}",
                                            "Shared dashboards launched to all customers in September"])

tbl = next(sh for sh in S["Key metrics"].shapes if sh.has_table).table
set_text(tbl.cell(0, 1).text_frame.paragraphs[0], "Q2 2027")
set_text(tbl.cell(0, 2).text_frame.paragraphs[0], "Q3 2027")
for r in range(1, len(tbl.rows)):
    a, b = m[tbl.cell(r, 0).text]
    set_text(tbl.cell(r, 1).text_frame.paragraphs[0], fmt(a))
    set_text(tbl.cell(r, 2).text_frame.paragraphs[0], fmt(b))

su = wb["Signups"]
q3m = [(r[0].value.split()[0], r[1].value) for r in su.iter_rows(min_row=2) if r[0].value.split()[0] in ("Jul", "Aug", "Sep")]
cd = CategoryChartData()
cd.categories = [k for k, _ in q3m]
cd.add_series("Signups", [v for _, v in q3m])
next(sh for sh in S["Signups by month"].shapes if sh.has_chart).chart.replace_data(cd)

road = S["Roadmap"].placeholders[1].text_frame.paragraphs
set_text(road[0], "Shipped: Shared dashboards")
set_text(road[1], "Q4: SSO for Team plan")

new = prs.slides.add_slide(next(l for l in prs.slide_layouts if l.name == "Title and Content"))
new.shapes.title.text = "Q4 priorities"
tf = new.placeholders[1].text_frame
items = ["Mobile app beta with 200 customers", "SSO for Team plan", "Cut warehouse cost per active user by 15%"]
tf.text = items[0]
for line in items[1:]:
    tf.add_paragraph().text = line

ids = prs.slides._sldIdLst
order = {id(s): i for i, s in enumerate(prs.slides)}
entries = list(ids)
launch = entries[[s.shapes.title.text for s in prs.slides].index("Launch plan: Exports")]
prs.part.drop_rel(launch.rId)
ids.remove(launch)
entries = list(ids)
titles = [s.shapes.title.text for s in prs.slides]
risks, road_e = entries[titles.index("Risks")], entries[titles.index("Roadmap")]
ids.remove(risks)
road_e.addprevious(risks)
prs.save("product-review.pptx")
PY_EOF
