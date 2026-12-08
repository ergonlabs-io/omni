from shop.pricing.rules import compute_tax


def total(items):
    net = sum(items)
    return net + compute_tax(net)
