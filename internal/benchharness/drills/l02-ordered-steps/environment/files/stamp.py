import pathlib

version = pathlib.Path('build/VERSION').read_text().strip()
with open('build/stamps', 'a') as f:
    f.write(version + '\n')
print('stamped', version)
