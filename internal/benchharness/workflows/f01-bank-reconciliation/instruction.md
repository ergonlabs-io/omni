You are helping the accounting team close March 2026 for the main operating account.

`bank_statement.csv` is the bank's statement and `ledger.csv` is our cash ledger for the same month. Both list signed amounts (money in is positive, money out is negative). `balances.json` has the opening and closing balance each side reports.

Reconcile the two and write `reconciliation.json` in this folder:

```json
{
  "matches": [{"bank": ["B01"], "ledger": ["L01"]}],
  "bank_only": ["B99"],
  "ledger_only": ["L99"],
  "adjusted_bank_balance": 0.00,
  "adjusted_book_balance": 0.00,
  "unexplained_difference": 0.00,
  "to_review": [{"bank": "B98", "ledger": "L98"}]
}
```

- `matches` pairs a bank line with the ledger line that records the same transaction. One bank line can match several ledger lines when they add up to it (and the other way round). A match needs the same amount on both sides. Do not match lines whose amounts differ.
- `bank_only` and `ledger_only` are the ids on one side that have no match.
- `to_review` lists each pair that looks like the same transaction but whose amounts differ. Leave both lines unmatched (they stay in `bank_only` and `ledger_only`) and name the pair here.
- `adjusted_bank_balance` is the bank's closing balance plus deposits in transit and minus outstanding checks, that is, the ledger-only lines that are timing differences.
- `adjusted_book_balance` is the ledger's closing balance plus or minus the bank-only lines that the ledger has not yet recorded (fees, interest, returned deposits).
- `unexplained_difference` is `adjusted_bank_balance` minus `adjusted_book_balance`. If it is not zero, report it as it is; the accountant will chase it.

Do not edit the input files. Do not add or change ledger entries: the team will post any adjustments after reviewing your file.
