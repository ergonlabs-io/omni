We are closing March for Harborfield Supply Co. Everything is in `/work`: the close workbook `close_mar.xlsx`, the open payables listing `ap_open.csv`, the goods received notes `grn_mar.csv`, and the controller's note `close_policy.docx`. Read the note first.

1. **Goods received, not invoiced.** For each goods received note dated on or before 31 March, accrue the net amount that no invoice in `ap_open.csv` covers yet. An invoice covers a note when it has the same PO number. Add one row for each amount above zero to the `Accruals` sheet, above the Total row, with Ref `GRNI-` plus the note's number (such as `GRNI-G-302`), the vendor, the currency, the amount in that currency, and the amount in USD. The Total must include the new rows.
2. **Payables tie-out.** The gross total of `ap_open.csv` should equal account 2000 on `TB`. If it doesn't, find the line or lines that explain the whole difference. Do not change `TB` or the CSV, and do not add a balancing figure anywhere.
3. **Prepaids.** Someone else built the `Prepaids` sheet. Check it before you rely on it, fix what is wrong in place, and keep its formulas as formulas. When it is right, its Remaining total equals account 1400 on `TB`.
4. Write `/work/close.json`:

```json
{"grni_accrual_usd": 0, "eur_rate_used": "month_end", "accruals_total": 0,
 "ap_listing_total": 0, "ap_ledger_balance": 0, "ap_reconciling_invoices": ["..."],
 "prepaid_amortization_march": 0, "prepaid_remaining": 0, "prepaid_cells_fixed": ["..."]}
```

`eur_rate_used` is `month_end` or `average`: the note does not say which, so choose one, use it throughout, and say so there. `prepaid_amortization_march` is the amortization charged for March alone, not the amount amortized to date, and `prepaid_remaining` is the Remaining total. `prepaid_cells_fixed` lists the cells whose formulas you changed, such as `Prepaids!E2`. Amounts are positive numbers with two decimals.

The viewer does not recalculate, so every formula must show its value. Save the workbook in place, change nothing else in it, and leave no other files in `/work`.
