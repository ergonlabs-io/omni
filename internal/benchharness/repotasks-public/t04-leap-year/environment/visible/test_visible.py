import unittest
from dates import is_leap


class T(unittest.TestCase):
    def test_1900(self):
        self.assertFalse(is_leap(1900))
