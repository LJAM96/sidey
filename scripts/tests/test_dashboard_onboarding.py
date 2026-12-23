"""Dashboard navigation + guided-onboarding model tests.

Extracts the pure onboardingSteps() model from web/index.html and runs
it in Node (when available) against staged setup states, and asserts
the five-destination navigation contract in the markup: every primary
destination exists as a nav button and the main blocks carry data-dest
tags. Run: python3 -m unittest discover -s scripts/tests
"""

import re
import shutil
import subprocess
import tempfile
import unittest
from pathlib import Path

HTML = Path(__file__).resolve().parent.parent.parent / "web" / "index.html"
DESTINATIONS = ["overview", "library", "devices", "activity", "settings"]


def extract_function(source, name):
    """Return the brace-balanced text of `function name(...) {...}`."""
    start = source.index(f"function {name}(")
    depth = 0
    for i in range(source.index("{", start), len(source)):
        if source[i] == "{":
            depth += 1
        elif source[i] == "}":
            depth -= 1
            if depth == 0:
                return source[start:i + 1]
    raise AssertionError(f"unterminated function {name}")


class NavigationMarkupTest(unittest.TestCase):
    @classmethod
    def setUpClass(cls):
        cls.html = HTML.read_text()

    def test_five_destination_nav_buttons(self):
        for dest in DESTINATIONS:
            self.assertIn(f'data-nav-dest="{dest}"', self.html,
                          f"missing nav button for {dest}")
            self.assertIn(f"showDestination('{dest}')", self.html)

    def test_main_blocks_tagged_with_destinations(self):
        for dest in DESTINATIONS:
            self.assertIn(f'data-dest="', self.html)
            self.assertRegex(self.html, rf'data-dest="[^"]*\b{dest}\b',
                             f"no block tagged for destination {dest}")

    def test_onboarding_uses_pure_step_model(self):
        self.assertIn("function onboardingSteps(state)", self.html)
        self.assertIn('id="onboardingSteps"', self.html)
        self.assertIn("dismissOnboarding", self.html)
        self.assertIn("resumeOnboarding", self.html)


@unittest.skipUnless(shutil.which("node"), "node not available")
class OnboardingStepsModelTest(unittest.TestCase):
    @classmethod
    def setUpClass(cls):
        cls.fn = extract_function(HTML.read_text(), "onboardingSteps")

    def run_steps(self, state_js):
        script = (
            self.fn
            + f"\nconst steps = onboardingSteps({state_js});\n"
            + "console.log(JSON.stringify(steps));\n"
        )
        with tempfile.NamedTemporaryFile("w", suffix=".js", delete=False) as f:
            f.write(script)
            path = f.name
        out = subprocess.run(["node", path], capture_output=True, text=True, timeout=30)
        self.assertEqual(out.returncode, 0, out.stderr)
        import json
        return json.loads(out.stdout.strip().splitlines()[-1])

    def test_fresh_install_all_todo_except_server(self):
        steps = self.run_steps(
            "{serverLive:true, accountCount:0, devices:[], refRows:[]}")
        self.assertEqual([s["key"] for s in steps],
                         ["server", "account", "pair", "wireless", "install", "renew"])
        self.assertTrue(steps[0]["done"])
        self.assertFalse(any(s["done"] for s in steps[1:]))

    def test_mid_setup_resumes_at_install(self):
        steps = self.run_steps(
            "{serverLive:true, accountCount:1,"
            " devices:[{pairing_status:'paired', last_connected_at:new Date().toISOString()}],"
            " refRows:[]}")
        done = {s["key"]: s["done"] for s in steps}
        self.assertEqual(done, {"server": True, "account": True, "pair": True,
                                "wireless": True, "install": False, "renew": False})

    def test_complete_setup_all_done(self):
        steps = self.run_steps(
            "{serverLive:true, accountCount:2,"
            " devices:[{pairing_status:'paired', last_connected_at:new Date().toISOString()}],"
            " refRows:[{next_refresh_due_at:'2030-01-01T00:00:00Z'}]}")
        self.assertTrue(all(s["done"] for s in steps))

    def test_stale_device_not_wireless_done(self):
        steps = self.run_steps(
            "{serverLive:true, accountCount:1,"
            " devices:[{pairing_status:'paired', last_connected_at:'2000-01-01T00:00:00Z'}],"
            " refRows:[]}")
        done = {s["key"]: s["done"] for s in steps}
        self.assertTrue(done["pair"])
        self.assertFalse(done["wireless"])


if __name__ == "__main__":
    unittest.main()
