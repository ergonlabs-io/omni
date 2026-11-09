from .env import from_env
from .schema import coerce

DEFAULTS = {'port': 8080, 'debug': False, 'path': '/srv', 'workers': 2}


def load(file_values=None, environ=None):
    """Defaults, then file values, then APP_* variables, each coerced by the schema."""
    cfg = dict(DEFAULTS)
    for k, v in (file_values or {}).items():
        cfg[k] = coerce(k, v) if isinstance(v, str) else v
    for k, v in from_env(environ or {}).items():
        cfg[k] = coerce(k, v)
    return cfg
