import unittest
from mathx import factorial


class T(unittest.TestCase):
    def test_zero(self):
        self.assertEqual(factorial(0), 1)
