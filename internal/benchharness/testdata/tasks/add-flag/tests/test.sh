#!/bin/bash
[ "$(bash /app/greet.sh --loud world)" = "HELLO WORLD" ] && [ "$(bash /app/greet.sh world)" = "hello world" ]
if [ $? -eq 0 ]; then echo 1 > /logs/verifier/reward.txt; else echo 0 > /logs/verifier/reward.txt; fi
