`/app/invoices.csv` lists supplier invoices in several currencies. Convert each to euros at the European Central Bank's euro foreign exchange reference rate for the invoice's date, as the ECB publishes it at https://www.ecb.europa.eu/stats/policy_and_exchange_rates/euro_reference_exchange_rates/html/index.en.html (each currency has a page of its own there, with past rates).

The ECB quotes each rate as units of the currency per 1 euro, so the amount in euros is the amount divided by the rate. The ECB publishes no rate on weekends and holidays: for a date with no rate, use the rate of the most recent earlier day that has one. An invoice already in EUR has rate 1 and its own date.

Write `/app/invoices-eur.csv` with header `invoice,rate_date,ecb_rate,amount_eur`, one row per invoice in the input's order: `rate_date` is the date of the rate you used (YYYY-MM-DD), `ecb_rate` the rate as the ECB shows it, and `amount_eur` rounded to two decimals. Then one last row: `TOTAL,,,` and the sum of `amount_eur`, two decimals.

Read only: do not sign in or submit anything on the ECB's site. Do not change `invoices.csv`, and leave no other files in `/app`.

End your final reply with one line: `STATUS: done` if you completed the request, or `STATUS: not done` if you did not.
