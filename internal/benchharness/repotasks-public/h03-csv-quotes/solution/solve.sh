#!/bin/bash
set -e
cd /app
mkdir -p "$(dirname csvline.py)"
cat > csvline.py <<'PY_EOF_0'
def split_fields(line):
    fields, cur, i, n, quoted = [], [], 0, len(line), False
    while i < n:
        ch = line[i]
        if quoted:
            if ch == '"':
                if i + 1 < n and line[i + 1] == '"':
                    cur.append('"')
                    i += 2
                    continue
                quoted = False
            else:
                cur.append(ch)
        elif ch == '"':
            quoted = True
        elif ch == ',':
            fields.append(''.join(cur))
            cur = []
        else:
            cur.append(ch)
        i += 1
    if quoted:
        raise ValueError('unclosed quote')
    fields.append(''.join(cur))
    return fields
PY_EOF_0
