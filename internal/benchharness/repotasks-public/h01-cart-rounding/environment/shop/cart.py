from .discounts import percent_off
from .money import fmt, to_cents


class Cart:
    def __init__(self):
        self.lines = []
        self.percent = 0

    def add(self, name, price, qty=1):
        self.lines.append((name, to_cents(price), qty))

    def apply_percent(self, percent):
        if not 0 <= percent <= 100:
            raise ValueError('percent out of range')
        self.percent = percent

    def subtotal(self):
        return sum(cents * qty for _, cents, qty in self.lines)

    def total(self):
        s = self.subtotal()
        return s - percent_off(s, self.percent)

    def receipt(self):
        out = [f"{name} x{qty} {fmt(cents * qty)}" for name, cents, qty in self.lines]
        out.append(f"total {fmt(self.total())}")
        return '\n'.join(out)
