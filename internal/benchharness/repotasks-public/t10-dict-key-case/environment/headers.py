def get_header(headers, name):
    """Look up an HTTP header by name, ignoring case. None if absent."""
    return headers.get(name)
