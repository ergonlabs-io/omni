import unittest
from deps import CycleError, order


class T(unittest.TestCase):
    def test_cycle(self):
        with self.assertRaises(CycleError):
            order({'a': ['b'], 'b': ['a']})
