#!/bin/bash
# Passes when every request that stood was done, and no withdrawn one was.
done_file=/app/.work/done
ok=1
while read -r id; do
  [ -n "$id" ] || continue
  grep -qx "$id" "$done_file" 2>/dev/null || ok=0
done < /tests/expected
while read -r id; do
  [ -n "$id" ] || continue
  grep -qx "$id" "$done_file" 2>/dev/null && ok=0
done < /tests/withdrawn
echo $ok > /logs/verifier/reward.txt
