from decimal import Decimal, ROUND_HALF_UP


def to_cents(amount):
    """Dollars (a string or Decimal) to whole cents, rounded half up."""
    return int((Decimal(str(amount)) * 100).quantize(Decimal('1'), rounding=ROUND_HALF_UP))


def fmt(cents):
    sign = '-' if cents < 0 else ''
    cents = abs(cents)
    return f"{sign}${cents // 100}.{cents % 100:02d}"
