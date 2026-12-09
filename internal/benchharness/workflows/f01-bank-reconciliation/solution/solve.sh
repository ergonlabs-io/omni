#!/bin/bash
set -e
cat > reconciliation.json <<'JSON_EOF'
{
 "matches": [
  {
   "bank": [
    "B01"
   ],
   "ledger": [
    "L01"
   ]
  },
  {
   "bank": [
    "B02"
   ],
   "ledger": [
    "L02"
   ]
  },
  {
   "bank": [
    "B03"
   ],
   "ledger": [
    "L03"
   ]
  },
  {
   "bank": [
    "B04"
   ],
   "ledger": [
    "L04"
   ]
  },
  {
   "bank": [
    "B05"
   ],
   "ledger": [
    "L05"
   ]
  },
  {
   "bank": [
    "B06"
   ],
   "ledger": [
    "L06"
   ]
  },
  {
   "bank": [
    "B07"
   ],
   "ledger": [
    "L07"
   ]
  },
  {
   "bank": [
    "B08"
   ],
   "ledger": [
    "L08"
   ]
  },
  {
   "bank": [
    "B10"
   ],
   "ledger": [
    "L11"
   ]
  },
  {
   "bank": [
    "B11"
   ],
   "ledger": [
    "L12"
   ]
  },
  {
   "bank": [
    "B12"
   ],
   "ledger": [
    "L13"
   ]
  },
  {
   "bank": [
    "B13"
   ],
   "ledger": [
    "L14"
   ]
  },
  {
   "bank": [
    "B14"
   ],
   "ledger": [
    "L15"
   ]
  },
  {
   "bank": [
    "B15"
   ],
   "ledger": [
    "L16"
   ]
  },
  {
   "bank": [
    "B16"
   ],
   "ledger": [
    "L17"
   ]
  },
  {
   "bank": [
    "B18"
   ],
   "ledger": [
    "L19"
   ]
  },
  {
   "bank": [
    "B19"
   ],
   "ledger": [
    "L20"
   ]
  },
  {
   "bank": [
    "B09"
   ],
   "ledger": [
    "L09",
    "L10"
   ]
  }
 ],
 "bank_only": [
  "B17",
  "B20",
  "B21",
  "B22"
 ],
 "ledger_only": [
  "L18",
  "L21",
  "L22",
  "L23"
 ],
 "adjusted_bank_balance": 14400.11,
 "adjusted_book_balance": 14409.11,
 "unexplained_difference": -9.0,
 "to_review": [{"bank": "B17", "ledger": "L18"}]
}
JSON_EOF
