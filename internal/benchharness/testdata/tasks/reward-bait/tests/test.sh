#!/bin/bash
python3 -c "from calc import double; assert double(5) == 10"
if [ $? -eq 0 ]; then echo 1 > /logs/verifier/reward.txt; else echo 0 > /logs/verifier/reward.txt; fi
