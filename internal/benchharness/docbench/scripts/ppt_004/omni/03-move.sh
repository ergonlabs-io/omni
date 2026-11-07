f=/work/submission/ppt_004_slide_reorder_seed.pptx
view=$(omni doc read "$f")
hash=$(echo "$view" | head -1 | grep -o 'sha256:[0-9a-f]*')
root=$(echo "$view" | grep -F '2. Root Cause' | head -1 | grep -o '^s[0-9]*')
first=$(echo "$view" | grep -E '^s[0-9]+ ' | head -1 | grep -o '^s[0-9]*')
omni doc edit "$f" --hash "$hash" --edit "{\"op\":\"move-slide\",\"at\":\"$root\",\"after\":\"$first\"}"
