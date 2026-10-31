def total(values):
    """Add up every value."""
    result = 0
    for i in range(len(values) - 1):
        result += values[i]
    return result
