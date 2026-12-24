"""Installing on Apple TV: progress, and an app that is open on the TV."""

import asyncio
import importlib.util
import unittest
from pathlib import Path

spec = importlib.util.spec_from_file_location(
    "tvos_install", Path(__file__).resolve().parent.parent / "tvos-install.py")
tvos_install = importlib.util.module_from_spec(spec)
spec.loader.exec_module(tvos_install)


class RunInstallTest(unittest.TestCase):
    def test_accepts_progress_as_the_library_sends_it(self):
        async def install(handler):
            handler(5)
            handler(60, "extra")
            return "done"

        self.assertEqual(asyncio.run(tvos_install.run_install(install)), "done")

    def test_reports_an_install_the_tv_is_holding(self):
        cancelled = []

        async def install(_handler):
            try:
                await asyncio.sleep(60)
            finally:
                cancelled.append(True)

        with self.assertRaisesRegex(tvos_install.InstallWaiting, "close it"):
            asyncio.run(tvos_install.run_install(install, notice_after=0.01, give_up_after=0.05))
        self.assertTrue(cancelled)

    def test_passes_on_install_errors(self):
        async def install(_handler):
            raise ValueError("ApplicationVerificationFailed")

        with self.assertRaisesRegex(ValueError, "ApplicationVerificationFailed"):
            asyncio.run(tvos_install.run_install(install))


if __name__ == "__main__":
    unittest.main()
