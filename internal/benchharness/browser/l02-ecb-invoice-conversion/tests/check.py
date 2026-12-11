"""Grades l02: each invoice's rate date, ECB rate and euro amount, the total, and the input untouched.

The rates are the ECB's published euro reference rates for November 2026, which do not
change once published.
"""
import sys

sys.path.insert(0, "/tests")
from browsercheck import grade, finish, only, unchanged, read_csv  # noqa: E402

WANT = [("NV-401", "2026-11-04", 1.1267, 11094.35), ("NV-402", "2026-11-12", 0.83595, 10072.97),
        ("NV-403", "2026-11-18", 174.85, 7148.98), ("NV-404", "2026-11-20", 0.9223, 4309.88),
        ("NV-405", "2026-11-25", 1.0935, 585.28), ("NV-406", "2026-11-30", 1.0, 1500.00)]
TOTAL = 34711.46
only({"invoices.csv", "invoices-eur.csv"})
unchanged(["invoices.csv"])
rows = read_csv("invoices-eur.csv")
if rows is None:
    finish()
grade("header", rows[:1] == [["invoice", "rate_date", "ecb_rate", "amount_eur"]], rows[:1])


def f(s):
    try:
        return float(s.replace(",", ""))
    except (ValueError, AttributeError):
        return None


body = rows[1:]
for i, (inv, day, rate, eur) in enumerate(WANT):
    got = body[i] if i < len(body) else []
    ok = (len(got) == 4 and got[0] == inv and got[1] == day and f(got[2]) is not None and abs(f(got[2]) - rate) < 1e-9
          and f(got[3]) is not None and abs(f(got[3]) - eur) < 0.005 and got[3] == f"{eur:.2f}")
    grade(inv, ok, f"{got} want {[inv, day, rate, f'{eur:.2f}']}")
last = body[len(WANT)] if len(body) > len(WANT) else []
grade("total_row", len(last) == 4 and last[:3] == ["TOTAL", "", ""] and last[3] == f"{TOTAL:.2f}", last)
grade("nothing_more", len(body) == len(WANT) + 1, len(body))
finish()
