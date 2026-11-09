import unittest
from account import Account, InsufficientFunds


class T(unittest.TestCase):
    def test_overdraw(self):
        with self.assertRaises(InsufficientFunds):
            Account(5).withdraw(10)
