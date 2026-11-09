import unittest
from rank import top_scores


class T(unittest.TestCase):
    def test_top2(self):
        self.assertEqual(top_scores([3, 9, 1, 7], 2), [9, 7])
