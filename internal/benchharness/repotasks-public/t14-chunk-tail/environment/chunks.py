def chunk(xs, size):
    """Split xs into lists of length size; the last may be shorter."""
    out = []
    for i in range(0, len(xs) - size + 1, size):
        out.append(xs[i:i + size])
    return out
