import unittest
from invoice import total_line


class T(unittest.TestCase):
    def test_small_cents(self):
        self.assertEqual(total_line([('pen', 105)]), 'Total: 1.05')
