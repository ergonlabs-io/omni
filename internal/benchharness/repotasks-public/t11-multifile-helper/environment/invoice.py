from util.money import cents_to_str


def total_line(items):
    total = sum(price for _, price in items)
    return 'Total: ' + cents_to_str(total)
