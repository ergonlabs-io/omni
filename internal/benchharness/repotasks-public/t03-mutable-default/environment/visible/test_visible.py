import unittest
from bag import add_item


class T(unittest.TestCase):
    def test_fresh_list(self):
        add_item('a')
        self.assertEqual(add_item('b'), ['b'])
