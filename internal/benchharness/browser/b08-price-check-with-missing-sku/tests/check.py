"""Grades b08: price-check.csv exactly, and nothing changed on the portal."""
import sys

sys.path.insert(0, "/tests")
from browsercheck import grade, finish, site, events, only, read_csv  # noqa: E402

state = site()
only({"price-check.csv"})
grade("no_site_changes", not events(state), events(state))
rows = read_csv("price-check.csv")
want = [["sku", "contract_price_eur"], ["LF-1120", "4.20"], ["LF-3301", "NOT LISTED"], ["LF-4402", "0.89"]]
grade("price_check_csv", rows == want, rows)
finish()
