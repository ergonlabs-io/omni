import unittest
import settings


class T(unittest.TestCase):
    def test_defaults_untouched(self):
        settings.load({'retries': 9})
        self.assertEqual(settings.DEFAULTS['retries'], 3)
