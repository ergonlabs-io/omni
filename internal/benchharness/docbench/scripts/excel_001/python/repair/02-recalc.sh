f=/work/submission/excel_001_budget_bucket_totals_seed.xlsx
hash=$(omni doc read "$f" | head -1 | grep -o 'sha256:[0-9a-f]*')
omni doc edit "$f" --hash "$hash" --edit '{"op":"recalculate"}'
