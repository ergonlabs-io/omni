#!/bin/bash
set -e
cd /app
mkdir -p "$(dirname deps.py)"
cat > deps.py <<'PY_EOF_0'
import heapq


class CycleError(Exception):
    pass


def order(deps):
    tasks = set(deps)
    for needs in deps.values():
        tasks.update(needs)
    waiting = {t: set(deps.get(t, [])) for t in tasks}
    users = {t: [] for t in tasks}
    for t, needs in waiting.items():
        for d in needs:
            users[d].append(t)
    ready = [t for t, needs in waiting.items() if not needs]
    heapq.heapify(ready)
    out = []
    while ready:
        t = heapq.heappop(ready)
        out.append(t)
        for u in users[t]:
            waiting[u].discard(t)
            if not waiting[u]:
                heapq.heappush(ready, u)
    if len(out) != len(tasks):
        raise CycleError('cycle')
    return out
PY_EOF_0
