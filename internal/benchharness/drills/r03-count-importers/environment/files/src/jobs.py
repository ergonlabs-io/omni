"""The jobs module."""
import json
from auth import legacy_auth


def run():
    return json.dumps({'module': 'jobs'})
