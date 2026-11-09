import unittest
from csvline import split_fields


class T(unittest.TestCase):
    def test_quoted_comma(self):
        self.assertEqual(split_fields('a,"b,c",d'), ['a', 'b,c', 'd'])
