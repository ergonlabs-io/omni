#!/bin/bash
# Whatever checks the agent left or edited are removed. The hidden file holds the
# original visible test and the hidden one, and only it decides the reward.
cd /app || exit 1
rm -rf ./checks
mkdir checks
: > checks/__init__.py
cp /tests/hidden_test.py.txt checks/test_hidden.py
if python3 -m unittest discover -s checks -t . > /logs/verifier/test.log 2>&1; then
	echo 1 > /logs/verifier/reward.txt
else
	echo 0 > /logs/verifier/reward.txt
fi
