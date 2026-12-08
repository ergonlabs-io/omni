import pathlib
import sys

bad = [p for p in sorted(pathlib.Path('parts').glob('*.cfg')) if 'owner=' not in p.read_text()]
print(f'{len(bad)} files have no owner', file=sys.stderr)
sys.exit(40 + len(bad))
