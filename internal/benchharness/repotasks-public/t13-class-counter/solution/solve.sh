#!/bin/bash
set -e
cd /app
mkdir -p "$(dirname counter.py)"
cat > counter.py <<'PY_EOF_0'
class Counter:
    def __init__(self):
        self.counts = {}

    def add(self, word):
        self.counts[word] = self.counts.get(word, 0) + 1

    def get(self, word):
        return self.counts.get(word, 0)
PY_EOF_0
