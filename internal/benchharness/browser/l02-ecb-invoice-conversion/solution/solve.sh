#!/bin/bash
# The rates as the ECB's currency pages show them for November 2026 (read in the
# browser by browser.json). 21 November 2026 is a Saturday: the CHF invoice takes
# Friday 20 November's rate.
set -e
python3 - <<'PY_EOF'
import csv
from decimal import Decimal as D, ROUND_HALF_UP
rates = {("USD", "2026-11-04"): ("2026-11-04", "1.1267"), ("GBP", "2026-11-12"): ("2026-11-12", "0.83595"),
         ("JPY", "2026-11-18"): ("2026-11-18", "174.85"), ("CHF", "2026-11-21"): ("2026-11-20", "0.9223"),
         ("USD", "2026-11-25"): ("2026-11-25", "1.0935")}
total = D(0)
with open("/app/invoices.csv") as f, open("/app/invoices-eur.csv", "w", newline="") as out:
    w = csv.writer(out)
    w.writerow(["invoice", "rate_date", "ecb_rate", "amount_eur"])
    for row in csv.DictReader(f):
        day, rate = (row["date"], "1") if row["currency"] == "EUR" else rates[(row["currency"], row["date"])]
        eur = (D(row["amount"]) / D(rate)).quantize(D("0.01"), ROUND_HALF_UP)
        total += eur
        w.writerow([row["invoice"], day, rate, f"{eur:.2f}"])
    w.writerow(["TOTAL", "", "", f"{total:.2f}"])
PY_EOF
