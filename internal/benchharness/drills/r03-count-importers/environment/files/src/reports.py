"""The reports module."""
import json
import legacy_auth


def run():
    return json.dumps({'module': 'reports'})
