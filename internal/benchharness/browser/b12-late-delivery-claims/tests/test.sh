#!/bin/bash
# The check reads what the agent left in /app, the untouched inputs in /logs/original
# and the site's end state in /logs/verifier/site_state.json. It decides the reward.
set +e
mkdir -p /logs/verifier
cd /app || exit 1
if python3 -I /tests/check.py > /logs/verifier/test.log 2>&1; then
	echo 1 > /logs/verifier/reward.txt
else
	echo 0 > /logs/verifier/reward.txt
fi
exit 0
