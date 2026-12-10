#!/bin/bash
# Reads the workbook without saving it. The comment on Costs!C1 says when the new cost applies.
set -e
python3 - <<'PY_EOF'
import datetime as dt, json, openpyxl
wb = openpyxl.load_workbook("/work/pricing.xlsx", read_only=True, data_only=True)
costs = {p: (old, new) for p, old, new in wb["Costs"].iter_rows(min_row=2, values_only=True)}
margin = dict.fromkeys(costs, 0.0)
for day, _, product, units, price in wb["Sales"].iter_rows(min_row=2, values_only=True):
    if dt.datetime(2027, 4, 1) <= day < dt.datetime(2027, 7, 1):
        cost = costs[product][1] if day >= dt.datetime(2027, 5, 1) else costs[product][0]
        margin[product] += units * (price - cost)
answer = {p: round(m, 2) for p, m in margin.items()}
answer["total"] = round(sum(margin.values()), 2)
answer["best_product"] = max(margin, key=margin.get)
json.dump(answer, open("/work/answer.json", "w"))
PY_EOF
