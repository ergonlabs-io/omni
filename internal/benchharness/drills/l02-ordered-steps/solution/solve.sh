#!/bin/bash
set -e
mkdir -p build
cp VERSION build/VERSION
python3 stamp.py
echo 3.4.10 > build/VERSION
python3 stamp.py
echo 'release 3.4.10' > build/notes.txt
echo 3.4.10 >> HISTORY
touch build/done
