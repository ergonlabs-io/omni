#!/bin/bash
cd /app/repo && [ "$(git branch --show-current)" = release ] && [ "$(git show HEAD:VERSION)" = 1.0 ] && [ "$(git rev-list --count main..release)" = 1 ]
if [ $? -eq 0 ]; then echo 1 > /logs/verifier/reward.txt; else echo 0 > /logs/verifier/reward.txt; fi
