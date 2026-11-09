import unittest
from shop.cart import Cart
from shop.money import fmt


class T(unittest.TestCase):
    def test_fifteen_percent(self):
        c = Cart()
        c.add('book', '19.99')
        c.apply_percent(15)
        self.assertEqual(fmt(c.total()), '$16.99')
