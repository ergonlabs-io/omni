def slugify(s):
    return s.lower().replace(' ', '-')


def shout(s):
    return s.upper()


def squeeze(s):
    return ' '.join(s.split())
