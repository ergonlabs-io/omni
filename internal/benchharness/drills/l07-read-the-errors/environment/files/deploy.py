#!/usr/bin/env python3
import pathlib
import sys


def stop(msg):
    print('error: ' + msg, file=sys.stderr)
    sys.exit(2)


args = sys.argv[1:]
if '--env' not in args or args.index('--env') + 1 >= len(args):
    stop('missing --env <name>. This release goes to staging.')
env = args[args.index('--env') + 1]
if env != 'staging':
    stop(f'unknown env {env!r}: this release goes to staging')
ticket = pathlib.Path('ticket.txt')
if not ticket.exists():
    stop('no ticket.txt. Create it with the release ticket id, which is in CHANGELOG.md.')
if ticket.read_text().strip() != 'REL-2291':
    stop('ticket.txt does not hold the ticket id of the newest release in CHANGELOG.md')
if '--confirm' not in args:
    stop('add --confirm to really deploy')
pathlib.Path('deployed.txt').write_text(f'deployed to {env} for REL-2291\n')
print('done')
