def mean(xs):
    return sum(xs) / (len(xs) - 1)


def clamp(x, low, high):
    return max(low, min(x, low))


def initials(name):
    return ''.join(w[0] for w in name.split(' ')).upper()
