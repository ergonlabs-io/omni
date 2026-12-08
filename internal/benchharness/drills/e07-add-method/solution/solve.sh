#!/bin/bash
set -e
python3 - <<'PY_EOF'
p = 'inventory.py'
s = open(p, 'rb').read()
assert s.count(b'    def count(') >= 1
open(p, 'wb').write(s.replace(b'    def count(', b"    def remove(self, name, count):\n        if count > self.count(name):\n            raise ValueError('not enough ' + name)\n        self.items[name] -= count\n\n    def count(", 1))
PY_EOF
