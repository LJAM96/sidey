"""Apple TV pairing: the PIN exists only after Sidey has contacted the TV."""

import importlib.util
import sys
import types
import unittest
from pathlib import Path
from unittest import mock

SCRIPTS = Path(__file__).resolve().parent.parent
DETAILS = {"udid": "TV-UDID", "model": "AppleTV11,1", "os_version": "26.2", "port": 49152}


class PairingError(Exception):
    pass


class FakeTV:
    """Stands in for the library's pairing client, which asks via input()."""

    def __init__(self, name, address, port, connect_timeout=None):
        self.name = name
        self.handshake_info = {"peerDeviceInfo": {"name": "Bedroom"}}

    async def open_stream(self): ...
    async def _attempt_pair_verify(self): ...
    async def close(self): ...

    async def _validate_pairing(self):
        return tunnel_service.trusted

    async def _pair(self):
        if tunnel_service.input("Enter PIN: ") != "123456":
            raise PairingError("AUTHENTICATION")


package = types.ModuleType("pymobiledevice3")
remote = types.ModuleType("pymobiledevice3.remote")
exceptions = types.ModuleType("pymobiledevice3.exceptions")
exceptions.PairingError = PairingError
tunnel_service = types.ModuleType("pymobiledevice3.remote.tunnel_service")
tunnel_service.RemotePairingManualPairingService = FakeTV
remote.tunnel_service = tunnel_service
STUBS = {m.__name__: m for m in (package, remote, exceptions, tunnel_service)}

spec = importlib.util.spec_from_file_location("tvos_pair", SCRIPTS / "tvos-pair.py")
tvos_pair = importlib.util.module_from_spec(spec)
spec.loader.exec_module(tvos_pair)


class TvosPairingTest(unittest.TestCase):
    def setUp(self):
        tunnel_service.trusted = False
        self.port = 59528

        async def find(_address, option, _first=()):
            return self.port if option == "allowsPairSetup" else 49152

        async def identify(_name, _address):
            return DETAILS

        for patcher in (
            mock.patch.dict(sys.modules, STUBS),
            mock.patch.object(tvos_pair, "find_service_port", find),
            mock.patch.object(tvos_pair, "identify", identify),
        ):
            patcher.start()
            self.addCleanup(patcher.stop)

    def start(self):
        return tvos_pair.handle({"op": "start", "address": "100.64.0.9"})

    def finish(self, session, pin="123456"):
        return tvos_pair.handle({"op": "finish", "session": session, "pin": pin})

    def test_pin_is_requested_after_contact_and_completes_pairing(self):
        started = self.start()
        self.assertTrue(started["needs_pin"])
        device = self.finish(started["session"])["device"]
        self.assertEqual((device["udid"], device["name"]), ("TV-UDID", "Bedroom"))
        self.assertEqual(device["identifier"], "tvos-100-64-0-9")

    def test_wrong_pin_ends_the_session(self):
        session = self.start()["session"]
        with self.assertRaisesRegex(tvos_pair.PairingFailure, "did not accept the PIN"):
            self.finish(session, "000000")
        with self.assertRaisesRegex(tvos_pair.PairingFailure, "has ended"):
            self.finish(session)

    def test_starting_again_replaces_the_waiting_session(self):
        first = self.start()["session"]
        second = self.start()["session"]
        with self.assertRaisesRegex(tvos_pair.PairingFailure, "has ended"):
            self.finish(first)
        self.assertFalse(self.finish(second)["needs_pin"])

    def test_a_tv_that_already_trusts_this_host_needs_no_pin(self):
        tunnel_service.trusted = True
        self.assertFalse(self.start()["needs_pin"])

    def test_tv_not_on_the_pairing_screen(self):
        self.port = None
        with self.assertRaisesRegex(tvos_pair.PairingFailure, "Remote App and Devices"):
            self.start()

    def test_finds_online_apple_tvs_on_the_tailnet(self):
        peers = {
            "a": {"HostName": "apple-tv", "OS": "tvOS", "Online": True, "TailscaleIPs": ["100.64.0.9"]},
            "b": {"HostName": "off", "OS": "tvOS", "Online": False, "TailscaleIPs": ["100.64.0.8"]},
            "c": {"HostName": "phone", "OS": "iOS", "Online": True, "TailscaleIPs": ["100.64.0.7"]},
        }
        self.assertEqual(
            tvos_pair.tailscale_tvs({"Peer": peers}), [{"name": "apple-tv", "addresses": ["100.64.0.9"]}]
        )


if __name__ == "__main__":
    unittest.main()
