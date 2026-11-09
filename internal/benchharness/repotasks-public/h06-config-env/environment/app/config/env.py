PREFIX = 'APP_'


def from_env(environ):
    """Settings from variables named APP_<NAME>, as {name in lower case: raw string}."""
    out = {}
    for k, v in environ.items():
        if k.startswith(PREFIX):
            out[k.lstrip(PREFIX).lower()] = v
    return out
