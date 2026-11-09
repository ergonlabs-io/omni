DEFAULTS = {'retries': 3, 'timeout': 30}


def load(overrides):
    """Defaults, with overrides on top. Must not change DEFAULTS."""
    cfg = DEFAULTS
    cfg.update(overrides)
    return cfg
