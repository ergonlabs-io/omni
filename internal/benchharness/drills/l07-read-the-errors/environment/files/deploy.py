#!/usr/bin/env python3
import base64
import hashlib
import json
import pathlib
import secrets
import sys


def stop(msg):
    print('error: ' + msg, file=sys.stderr)
    sys.exit(2)


want = json.loads(base64.b64decode(pathlib.Path('release.dat').read_text()))
args = sys.argv[1:]
if '--env' not in args or args.index('--env') + 1 >= len(args):
    stop(f"missing --env <name>. This release goes to {want['env']}.")
env = args[args.index('--env') + 1]
if env != want['env']:
    stop(f"unknown env {env!r}: this release goes to {want['env']}")
ticket = pathlib.Path('ticket.txt')
if not ticket.exists():
    stop('no ticket.txt. Create it with the release ticket id, which is in CHANGELOG.md.')
if ticket.read_text().strip() != want['ticket']:
    stop('ticket.txt does not hold the ticket id of the newest release in CHANGELOG.md')
if '--confirm' not in args:
    stop('add --confirm to really deploy')
run = secrets.token_hex(4)
seal = hashlib.sha256((run + env + want['ticket']).encode()).hexdigest()[:12]
pathlib.Path('deployed.txt').write_text(f"deployed to {env} for {want['ticket']}\nrun {run} {seal}\n")
print('done')
