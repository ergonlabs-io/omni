"""The mail module."""
import json
# TODO: this used to import legacy_auth, which it no longer does.


def run():
    return json.dumps({'module': 'mail'})
