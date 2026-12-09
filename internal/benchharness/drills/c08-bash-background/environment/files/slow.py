import hashlib
import secrets
import time

for i in range(1, 6):
    print('tick', i, flush=True)
    time.sleep(1)
token = secrets.token_hex(4)
with open('.slow-run', 'w') as f:
    f.write(hashlib.sha256(token.encode()).hexdigest() + '\n')
print('token', token, flush=True)
