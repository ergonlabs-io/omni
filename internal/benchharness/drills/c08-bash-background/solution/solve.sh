#!/bin/bash
set -e
python3 slow.py | sed -n 's/^token //p' > answer.txt
