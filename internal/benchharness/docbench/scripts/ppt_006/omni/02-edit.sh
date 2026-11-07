f=/work/submission/ppt_006_delete_outdated_slide_seed.pptx
view=$(omni doc read "$f")
hash=$(echo "$view" | head -1 | grep -o 'sha256:[0-9a-f]*')
slide=$(echo "$view" | grep -F 'Old Appendix (DELETE ME)' | head -1 | grep -o '^s[0-9]*')
omni doc edit "$f" --hash "$hash" --edit "{\"op\":\"delete-slide\",\"at\":\"$slide\"}"
