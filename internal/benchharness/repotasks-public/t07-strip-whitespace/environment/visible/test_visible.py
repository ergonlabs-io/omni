import unittest
from parse import parse_kv


class T(unittest.TestCase):
    def test_spaces(self):
        self.assertEqual(parse_kv('name = omni'), ('name', 'omni'))
