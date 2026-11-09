import unittest
from seq import first_n_squares


class T(unittest.TestCase):
    def test_three(self):
        self.assertEqual(first_n_squares(3), [1, 4, 9])
