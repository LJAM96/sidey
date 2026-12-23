"""Pairing must not claim success when the phone is unreachable wirelessly."""

import importlib.util
import sys
import types
import unittest
from pathlib import Path
from unittest import mock

SCRIPTS = Path(__file__).resolve().parent.parent


def load_pair_device():
    """Import pair-device.py without needing pymobiledevice3 installed."""
    stubs = {}
    for name in ("", ".exceptions", ".lockdown", ".pair_records", ".remote",
                 ".remote.tunnel_service", ".service_connection"):
        module = types.ModuleType(f"pymobiledevice3{name}")
        module.__getattr__ = lambda attr: type(attr, (Exception,), {})
        stubs[module.__name__] = module
    spec = importlib.util.spec_from_file_location("pair_device", SCRIPTS / "pair-device.py")
    module = importlib.util.module_from_spec(spec)
    with mock.patch.dict(sys.modules, stubs), mock.patch.object(sys, "path", [str(SCRIPTS), *sys.path]):
        spec.loader.exec_module(module)
    return module


class PairingResultTest(unittest.TestCase):
    @classmethod
    def setUpClass(cls):
        cls.pairing = load_pair_device()

    def test_unverified_wireless_is_not_reported_as_complete(self):
        message = self.pairing.completion_message(False)
        self.assertNotIn("complete", message.lower())
        self.assertIn("could not reach it wirelessly", message)

    def test_verified_wireless_is_reported_as_complete(self):
        self.assertIn("Pairing complete", self.pairing.completion_message(True))


if __name__ == "__main__":
    unittest.main()
