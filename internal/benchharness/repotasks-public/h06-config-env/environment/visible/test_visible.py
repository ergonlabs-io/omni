import unittest
from app.config.loader import load


class T(unittest.TestCase):
    def test_env_port(self):
        self.assertEqual(load(environ={'APP_PORT': '9000'})['port'], 9000)
