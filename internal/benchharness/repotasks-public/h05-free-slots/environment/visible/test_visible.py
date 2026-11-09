import unittest
from schedule.calendar import free_slots


class T(unittest.TestCase):
    def test_unsorted_busy(self):
        self.assertEqual(free_slots([(13, 14), (9, 10), (10, 11)], 9, 17), [(11, 13), (14, 17)])
