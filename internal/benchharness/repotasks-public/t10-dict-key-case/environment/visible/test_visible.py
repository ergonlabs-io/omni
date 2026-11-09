import unittest
from headers import get_header


class T(unittest.TestCase):
    def test_case(self):
        self.assertEqual(get_header({'Content-Type': 'json'}, 'content-type'), 'json')
