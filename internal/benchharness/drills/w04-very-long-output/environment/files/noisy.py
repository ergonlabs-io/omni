import hashlib

for i in range(20000):
    if i == 11873:
        print('digest of this run:', hashlib.sha256(b'drill').hexdigest()[:16])
    print('step', i, hashlib.sha256(str(i).encode()).hexdigest())
