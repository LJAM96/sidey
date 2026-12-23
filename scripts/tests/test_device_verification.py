"""Behavioural tests for the device-service verification contract.

These cover the P0 regressions from review.md:
  * tvOS install reporting success for a missing app (MISSING + exit 0),
  * exit-code-only success being accepted as a verified install,
  * scheduled tvOS jobs being routed as iOS when platform is absent.

Run: python3 -m unittest discover -s scripts/tests
No device, network, or pymobiledevice3 install is required: both modules
under test keep their pure helpers importable without third-party deps.
"""

import importlib.util
import json
import plistlib
import unittest
from datetime import datetime, timezone
from pathlib import Path

SCRIPTS = Path(__file__).resolve().parent.parent


def load_module(name, filename):
    spec = importlib.util.spec_from_file_location(name, SCRIPTS / filename)
    module = importlib.util.module_from_spec(spec)
    spec.loader.exec_module(module)
    return module


device = load_module("sidey_device", "sidey-device.py")
tvos_install = load_module("tvos_install", "tvos-install.py")

EXPIRY = "2030-01-02T03:04:05Z"
GOOD = json.dumps({
    "status": "ok",
    "verified": True,
    "signed_bundle_identifier": "com.example.app",
    "bundle_identifier": "com.example.app",
    "version": "1.4.2",
    "build": "142",
    "profile_expiry_at": EXPIRY,
})


class FakeControlPlane:
    def __init__(self):
        self.updates = []

    def update(self, job_id, state, **kwargs):
        self.updates.append((job_id, state, kwargs))


class VerifiedInstallTest(unittest.TestCase):
    def test_structured_result_passes(self):
        result = device._verified_install(["noise", GOOD], "com.example.app")
        self.assertIsNotNone(result)
        self.assertEqual(result["profile_expiry_at"], EXPIRY)

    def test_exit_code_only_output_is_not_verified(self):
        self.assertIsNone(device._verified_install(["INSTALL COMPLETE", "100% done"]))

    def test_missing_expiry_is_not_verified(self):
        line = json.dumps({
            "status": "ok", "verified": True,
            "signed_bundle_identifier": "com.example.app",
        })
        self.assertIsNone(device._verified_install([line]))

    def test_unparseable_expiry_is_not_verified(self):
        line = json.dumps({
            "status": "ok", "verified": True,
            "signed_bundle_identifier": "com.example.app",
            "profile_expiry_at": "not-a-date",
        })
        self.assertIsNone(device._verified_install([line]))

    def test_bundle_mismatch_is_not_verified(self):
        self.assertIsNone(device._verified_install([GOOD], "com.example.other"))

    def test_unverified_status_is_not_verified(self):
        line = json.dumps({
            "status": "missing", "verified": False,
            "signed_bundle_identifier": "com.example.app",
            "profile_expiry_at": EXPIRY,
        })
        self.assertIsNone(device._verified_install([line]))


class ReportTest(unittest.TestCase):
    def test_rc0_without_verification_fails(self):
        cp = FakeControlPlane()
        device._report(cp, "job-1", 0, ["MISSING com.example.app"], 5, False)
        self.assertEqual(cp.updates[-1][1], "failed")
        self.assertEqual(cp.updates[-1][2]["error_category"], "verification_failed")

    def test_rc0_with_verification_completes_with_contract_fields(self):
        cp = FakeControlPlane()
        device._report(cp, "job-1", 0, [GOOD], 5, False,
                       expected_bundle="com.example.app")
        _, state, kwargs = cp.updates[-1]
        self.assertEqual(state, "completed")
        result = kwargs["result"]
        self.assertTrue(result["verified"])
        self.assertEqual(result["profile_expiry_at"], EXPIRY)
        self.assertEqual(result["signed_bundle_identifier"], "com.example.app")
        self.assertEqual(result["version"], "1.4.2")

    def test_rc0_bundle_mismatch_fails(self):
        cp = FakeControlPlane()
        device._report(cp, "job-1", 0, [GOOD], 5, False,
                       expected_bundle="com.example.other")
        self.assertEqual(cp.updates[-1][1], "failed")

    def test_uninstall_rc0_completes_without_install_verification(self):
        cp = FakeControlPlane()
        device._report(cp, "job-1", 0, ["GONE com.example.app"], 5, False,
                       require_verified=False)
        self.assertEqual(cp.updates[-1][1], "completed")
        self.assertTrue(cp.updates[-1][2]["result"]["removed"])

    def test_nonzero_rc_fails(self):
        cp = FakeControlPlane()
        device._report(cp, "job-1", 1, [GOOD], 5, False)
        self.assertEqual(cp.updates[-1][1], "failed")


class JobTargetTest(unittest.TestCase):
    def test_explicit_tvos_platform_preserved(self):
        platform, _, _, _, _ = device._job_target(
            {"parameters": {"platform": "tvos", "device_udid": "TV1"}})
        self.assertEqual(platform, "tvos")

    def test_tvOS_capitalisation_normalised(self):
        platform, _, _, _, _ = device._job_target(
            {"parameters": {"platform": "tvOS", "device_udid": "TV1"}})
        self.assertEqual(platform, "tvos")

    def test_missing_platform_with_tvos_udid_inferred(self):
        original = device.TVOS_UDID
        device.TVOS_UDID = "TV-CONFIGURED"
        try:
            platform, udid, _, _, _ = device._job_target(
                {"parameters": {"device_udid": "TV-CONFIGURED"}})
        finally:
            device.TVOS_UDID = original
        self.assertEqual(platform, "tvos")
        self.assertEqual(udid, "TV-CONFIGURED")

    def test_missing_platform_defaults_ios(self):
        platform, _, _, _, _ = device._job_target({"parameters": {}})
        self.assertEqual(platform, "ios")

    def test_scheduler_style_tvos_params(self):
        # Mirrors the parameters the Go scheduler now emits for a due
        # tvOS deployment (platform + network target).
        platform, udid, ip, port, params = device._job_target({"parameters": {
            "platform": "tvos",
            "device_udid": "TV1",
            "udid": "TV1",
            "device_ip": "100.64.0.9",
            "device_port": 49152,
            "device_identifier": "pairing-id-1",
        }})
        self.assertEqual((platform, udid, ip), ("tvos", "TV1", "100.64.0.9"))
        self.assertEqual(port, 49152)
        self.assertEqual(params["device_identifier"], "pairing-id-1")


class TvosVerificationTest(unittest.TestCase):
    INFO = {"bundle_identifier": "com.example.app", "version": "1.4.2",
            "build": "142", "profile_expiry_at": EXPIRY}

    def test_present_bundle_with_expiry_is_verified(self):
        observed = {"CFBundleShortVersionString": "1.4.2", "CFBundleVersion": "142"}
        result = tvos_install.build_verification("com.example.app", observed, self.INFO)
        self.assertTrue(result["verified"])
        self.assertEqual(result["status"], "ok")
        self.assertEqual(result["profile_expiry_at"], EXPIRY)
        self.assertEqual(result["build"], "142")

    def test_missing_bundle_is_not_verified(self):
        result = tvos_install.build_verification("com.example.app", None, self.INFO)
        self.assertFalse(result["verified"])
        self.assertEqual(result["status"], "missing")

    def test_present_without_expiry_is_not_verified(self):
        info = dict(self.INFO, profile_expiry_at=None)
        result = tvos_install.build_verification(
            "com.example.app", {"CFBundleShortVersionString": "1.4.2"}, info)
        self.assertFalse(result["verified"])

    def test_version_mismatch_is_not_verified(self):
        observed = {"CFBundleShortVersionString": "9.9.9", "CFBundleVersion": "142"}
        result = tvos_install.build_verification("com.example.app", observed, self.INFO)
        self.assertFalse(result["verified"])
        self.assertEqual(result["status"], "mismatch")

    def test_mobileprovision_expiry_parsed_from_cms_blob(self):
        plist = plistlib.dumps({
            "ExpirationDate": datetime(2030, 1, 2, 3, 4, 5, tzinfo=timezone.utc),
            "Name": "test profile",
        })
        blob = b"\x30\x82binary-cms-prefix" + plist + b"cms-suffix"
        self.assertEqual(
            tvos_install.profile_expiry_from_mobileprovision(blob),
            "2030-01-02T03:04:05Z",
        )


if __name__ == "__main__":
    unittest.main()
