import re

_EMAIL = re.compile(r'[a-z]+@[a-z]+\.[a-z]+')


def is_email(s):
    return _EMAIL.match(s) is not None
