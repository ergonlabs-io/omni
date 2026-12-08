"""HTTP client settings."""

TIMEOUT = 3
MAX_RETRIES = 3
BACKOFF = 3


def retries():
    return MAX_RETRIES
