#!/bin/bash
set -e
python3 - <<'PY_EOF'
open('bot.json', 'w').write('{\n  "name": "release-bot",\n  "version": "2.1.0",\n  "enabled": true,\n  "owner": null,\n  "rules": [\n    {\n      "match": "^v\\\\d+\\\\.\\\\d+$",\n      "label": "a \\"stable\\" tag"\n    },\n    {\n      "match": ".*",\n      "label": "other"\n    }\n  ],\n  "limits": {\n    "per_hour": 30,\n    "burst": 5\n  }\n}')
PY_EOF
