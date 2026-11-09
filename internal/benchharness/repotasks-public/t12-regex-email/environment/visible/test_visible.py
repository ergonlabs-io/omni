import unittest
from validate import is_email


class T(unittest.TestCase):
    def test_trailing_junk(self):
        self.assertFalse(is_email('bob@example.com and more'))
