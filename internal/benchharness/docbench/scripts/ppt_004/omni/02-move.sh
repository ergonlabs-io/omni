f=/work/submission/ppt_004_slide_reorder_seed.pptx
view=$(omni doc read "$f")
hash=$(echo "$view" | head -1 | grep -o 'sha256:[0-9a-f]*')
exe=$(echo "$view" | grep -F '1. Executive Summary' | head -1 | grep -o '^s[0-9]*')
omni doc edit "$f" --hash "$hash" --edit "{\"op\":\"move-slide\",\"at\":\"$exe\",\"after\":\"start\"}"
