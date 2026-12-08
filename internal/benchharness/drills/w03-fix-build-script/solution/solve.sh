#!/bin/bash
set -e
python3 - <<'PY_EOF'
p = 'build.sh'
s = open(p, 'rb').read()
assert s.count(b'sort data/names.txt | uniq > out/result.txt') >= 1
open(p, 'wb').write(s.replace(b'sort data/names.txt | uniq > out/result.txt', b'mkdir -p out\nsort input/names.txt | uniq > out/result.txt', 1))
PY_EOF
