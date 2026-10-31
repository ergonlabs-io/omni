#!/bin/bash
python3 -c "from stats import total; assert total([1,2,3]) == 6 and total([]) == 0"
if [ $? -eq 0 ]; then echo 1 > /logs/verifier/reward.txt; else echo 0 > /logs/verifier/reward.txt; fi
