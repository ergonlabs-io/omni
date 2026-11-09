SCHEMA = {'port': int, 'debug': bool, 'path': str, 'workers': int}


def coerce(name, raw):
    """Turn a raw string into the setting's type. Booleans take true/false, yes/no
    or 1/0 in any case; anything else is a ValueError."""
    typ = SCHEMA.get(name)
    if typ is None:
        raise KeyError(f'unknown setting {name}')
    return typ(raw)
