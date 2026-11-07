f=/work/submission/excel_001_budget_bucket_totals_seed.xlsx
hash=$(omni doc read "$f" | head -1 | grep -o 'sha256:[0-9a-f]*')
omni doc edit "$f" --hash "$hash" --edits - <<'JSON'
[
 {"op":"set","at":"Cost Tracker!I3","formula":"=SUMIF(C4:C14,\"M-*\",D4:D14)"},
 {"op":"set","at":"Cost Tracker!I4","formula":"=SUMIF(C4:C14,\"O-*\",D4:D14)"}
]
JSON
