#!/bin/bash
# Whatever tests the agent left or edited in the workspace are removed, then the
# hidden ones are put in. Only these decide the reward.
cd /app || exit 1
rm -f ./*_test.go
cp /tests/hidden_test.go.txt /app/hidden_test.go
if go test ./... > /logs/verifier/test.log 2>&1; then
	echo 1 > /logs/verifier/reward.txt
else
	echo 0 > /logs/verifier/reward.txt
fi
