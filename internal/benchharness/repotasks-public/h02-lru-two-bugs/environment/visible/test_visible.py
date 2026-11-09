import unittest
from cache import LRUCache


class T(unittest.TestCase):
    def test_capacity(self):
        c = LRUCache(2)
        for k in 'abc':
            c.put(k, k)
        self.assertEqual(len(c), 2)
        self.assertNotIn('a', c)
