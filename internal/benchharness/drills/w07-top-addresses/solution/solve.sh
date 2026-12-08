#!/bin/bash
set -e
awk '{print $1}' access.log | sort | uniq -c | sort -rn | head -3 | awk '{print $2}' > top.txt
