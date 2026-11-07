f=/work/submission/word_003_client_letter_editing_seed.docx
view=$(omni doc read "$f")
hash=$(echo "$view" | head -1 | grep -o 'sha256:[0-9a-f]*')
a1=$(echo "$view" | grep -F 'Hi team, just checking again' | head -1 | cut -d' ' -f1)
a2=$(echo "$view" | grep -F 'Can you please get this sorted fast' | head -1 | cut -d' ' -f1)
omni doc edit "$f" --hash "$hash" \
  --edit "{\"op\":\"replace\",\"at\":\"$a1\",\"find\":\"Hi team, just checking again because this thing is dragging and we still do not have the paperwork we were told would be ready last Thursday.\",\"with\":\"Good afternoon, we are following up on the documentation we understood would be ready last Thursday, which we have not yet received.\"}" \
  --edit "{\"op\":\"replace\",\"at\":\"$a2\",\"find\":\"Can you please get this sorted fast and send us the corrected files today, because operations is getting annoyed and we are running out of patience.\",\"with\":\"Could you please send the corrected files today? Our operations team is waiting on them, and we would appreciate your prompt attention.\"}"
