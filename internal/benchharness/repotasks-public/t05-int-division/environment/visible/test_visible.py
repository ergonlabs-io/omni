import unittest
from stats import mean


class T(unittest.TestCase):
    def test_fraction(self):
        self.assertAlmostEqual(mean([1, 2]), 1.5)
