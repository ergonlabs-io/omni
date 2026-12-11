#!/bin/bash
# Reads the workbook without saving it. The comment on Sales!F1 says cancelled rows are left out.
set -e
python3 - <<'PY_EOF'
import datetime as dt, json, openpyxl
wb = openpyxl.load_workbook("/work/pricing.xlsx", read_only=True, data_only=True)
history = {}
for product, since, cost in wb["Costs"].iter_rows(min_row=2, values_only=True):
    history.setdefault(product, []).append((since, cost))
margin = dict.fromkeys(history, 0.0)
months = {}
for day, _, product, units, price, status in wb["Sales"].iter_rows(min_row=2, values_only=True):
    if status == "Cancelled" or not dt.datetime(2027, 4, 1) <= day < dt.datetime(2027, 7, 1):
        continue
    cost = max((s, c) for s, c in history[product] if s <= day)[1]
    margin[product] += units * (price - cost)
    month = day.strftime("%Y-%m")
    months[month] = months.get(month, 0.0) + units * (price - cost)
answer = {p: round(m, 2) for p, m in margin.items()}
answer["total"] = round(sum(margin.values()), 2)
answer["best_product"] = max(margin, key=margin.get)
answer["worst_month"] = min(months, key=months.get)
json.dump(answer, open("/work/answer.json", "w"))
PY_EOF
