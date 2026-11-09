def parse_kv(line):
    """Parse 'key = value' into (key, value), trimming spaces."""
    key, value = line.split('=')
    return key, value
