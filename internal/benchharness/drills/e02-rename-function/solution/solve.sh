#!/bin/bash
set -e
python3 - <<'PY_EOF'
open('users.py', 'w').write("def get_user(uid):\n    return {'id': uid}\n\n\ndef get_usr_by_name(name):\n    return {'name': name}\n")
open('views.py', 'w').write('from users import get_user, get_usr_by_name\n\n\ndef show(uid):\n    return get_user(uid)\n\n\ndef find(name):\n    return get_usr_by_name(name)\n')
open('jobs.py', 'w').write('import users\n\n\ndef nightly(ids):\n    return [users.get_user(i) for i in ids]\n')
open('cli.py', 'w').write('from users import get_user\n\nlookup = get_user\n')
PY_EOF
