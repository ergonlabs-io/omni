import unittest
from counter import Counter


class T(unittest.TestCase):
    def test_separate(self):
        a, b = Counter(), Counter()
        a.add('x')
        self.assertEqual(b.get('x'), 0)
