#!/bin/bash
set -e
python3 - <<'PY_EOF'
open('answer.txt', 'w').write('schedule_create\nschedule_delete\nschedule_list\nschedule_pause' + '\n')
PY_EOF
