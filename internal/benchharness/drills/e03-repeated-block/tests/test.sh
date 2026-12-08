#!/bin/bash
# The check reads the workspace the agent left. It decides the reward and nothing else does.
cd /app || exit 1
if python3 -I /tests/check.py.txt > /logs/verifier/test.log 2>&1; then
	echo 1 > /logs/verifier/reward.txt
else
	echo 0 > /logs/verifier/reward.txt
fi
