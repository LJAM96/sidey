#!/usr/bin/env python3
"""Install a (signed) IPA on an Apple TV over an existing RSD tunnel.

Companion to scripts/tvos-tunnel.py. The tunnel daemon (run as root for the
TUN device) writes the RSD endpoint ("HOST PORT") into --endpoint-file; this
script connects to that endpoint as an unprivileged user and drives
InstallationProxy.

Follows the proven Phase G flow:
  RemoteServiceDiscoveryService((addr, port)).connect() then
  InstallationProxyService(lockdown=rsd).install_from_local(...)

After the install completes the bundle is looked up via `get_apps` and a
single structured verification result (JSON line) is emitted. The control
plane/device service must only report success when that result is
verified: a missing bundle, a mismatched version/build, or a missing
provisioning expiry exits non-zero. (Previously a missing bundle printed
MISSING but exited 0, so the dashboard showed a successful install for an
app that was not on the device.)

Usage:
  tvos-install.py --ipa PATH [--bundle-identifier BUNDLE_ID]
                  [--endpoint-file /run/sidey/tvs-endpoint]
"""

import argparse
import asyncio
import plistlib
import re
import sys
import zipfile
from datetime import datetime, timezone
from pathlib import Path


def profile_expiry_from_mobileprovision(data):
    """Return the embedded profile's ExpirationDate as ISO8601, or None.

    A .mobileprovision is a CMS-signed blob wrapping a plist; slice the
    XML plist out of it when present, otherwise parse the data directly.
    """
    if not data:
        return None
    candidates = [data]
    start = data.find(b"<?xml")
    end = data.rfind(b"</plist>")
    if start >= 0 and end > start:
        candidates.insert(0, data[start:end + len(b"</plist>")])
    for candidate in candidates:
        try:
            doc = plistlib.loads(candidate)
        except Exception:  # noqa: BLE001 - try the next slicing
            continue
        expiry = doc.get("ExpirationDate") if isinstance(doc, dict) else None
        if isinstance(expiry, datetime):
            if expiry.tzinfo is None:
                expiry = expiry.replace(tzinfo=timezone.utc)
            return expiry.astimezone(timezone.utc).isoformat().replace("+00:00", "Z")
        if isinstance(expiry, str) and expiry:
            return expiry
    return None


def read_ipa_info(ipa_path):
    """Read bundle id, version, build and profile expiry from a signed IPA."""
    info = {"bundle_identifier": "", "version": "", "build": "", "profile_expiry_at": None}
    with zipfile.ZipFile(ipa_path) as z:
        names = z.namelist()
        # Only the app itself: frameworks and extensions have an Info.plist too.
        app = next((m.group(0) for m in (re.match(r"Payload/[^/]+\.app/", n) for n in names) if m), None)
        plist_name = f"{app}Info.plist" if f"{app}Info.plist" in names else None
        if plist_name:
            doc = plistlib.loads(z.read(plist_name))
            info["bundle_identifier"] = doc.get("CFBundleIdentifier", "") or ""
            info["version"] = str(doc.get("CFBundleShortVersionString", "") or "")
            info["build"] = str(doc.get("CFBundleVersion", "") or doc.get("CFBundleDisplayVersion", "") or "")
        provision_name = f"{app}embedded.mobileprovision" if f"{app}embedded.mobileprovision" in names else None
        if provision_name:
            info["profile_expiry_at"] = profile_expiry_from_mobileprovision(z.read(provision_name))
    return info


def build_verification(expected_bundle, observed, info):
    """Build the structured verification contract from a get_apps result.

    observed is the get_apps entry for the bundle (a mapping, possibly
    None when the bundle is absent). Verified requires: bundle present,
    observed version/build (when the device reports them) matching the
    IPA, and a real profile expiry read from the signed IPA.
    """
    result = {
        "status": "missing",
        "verified": False,
        "bundle_identifier": expected_bundle,
        "signed_bundle_identifier": expected_bundle,
        "version": info.get("version", ""),
        "build": info.get("build", ""),
        "build_number": info.get("build", ""),
        "profile_expiry_at": info.get("profile_expiry_at"),
    }
    if not observed:
        return result
    result["status"] = "unverified"
    observed_version = str(
        observed.get("CFBundleShortVersionString", "") or observed.get("Version", "") or ""
    )
    observed_build = str(
        observed.get("CFBundleVersion", "") or observed.get("Build", "") or ""
    )
    if observed_version and info.get("version") and observed_version != info["version"]:
        result["status"] = "mismatch"
        result["observed_version"] = observed_version
        return result
    if observed_build and info.get("build") and observed_build != info["build"]:
        result["status"] = "mismatch"
        result["observed_build"] = observed_build
        return result
    if observed_version:
        result["version"] = observed_version
    if observed_build:
        result["build"] = observed_build
        result["build_number"] = observed_build
    if not result["profile_expiry_at"]:
        return result
    result["status"] = "ok"
    result["verified"] = True
    return result


class InstallWaiting(Exception):
    """The Apple TV accepted the app but has not installed it."""


async def run_install(start, notice_after=45, give_up_after=600):
    """Await ``start(handler)``, an install that reports progress to handler.

    tvOS does not replace an app that is in use: it holds the update, silently,
    until the app is closed. Say so, and stop waiting eventually so one open
    app cannot block other jobs. The TV may still finish the install later.
    """
    loop = asyncio.get_running_loop()
    last = loop.time()

    def progress(percent, *_):
        nonlocal last
        last = loop.time()
        print(f"{percent}%", flush=True)

    task = asyncio.ensure_future(start(progress))
    noticed = False
    try:
        while True:
            done, _ = await asyncio.wait({task}, timeout=min(5, notice_after))
            if done:
                return task.result()
            idle = loop.time() - last
            if idle >= give_up_after:
                raise InstallWaiting(
                    "The Apple TV is waiting to install this app. If the app is open on the TV, close it and try again."
                )
            if idle >= notice_after and not noticed:
                noticed = True
                print("Waiting for the Apple TV. If the app is open there, close it.", flush=True)
    finally:
        if not task.done():
            task.cancel()
            await asyncio.wait({task}, timeout=10)


async def main():
    # Imported lazily so the pure verification helpers above stay testable
    # without pymobiledevice3 installed.
    from pymobiledevice3.remote.remote_service_discovery import RemoteServiceDiscoveryService
    from pymobiledevice3.services.installation_proxy import InstallationProxyService

    parser = argparse.ArgumentParser(description=__doc__)
    parser.add_argument("--ipa", required=True, help="signed IPA to install")
    parser.add_argument("--bundle-identifier", default="", help="expected bundle id (default: read from the IPA)")
    parser.add_argument("--udid", default="", help="refuse to install on any other device")
    parser.add_argument("--endpoint-file", default="/run/sidey/tvs-endpoint", help="RSD endpoint file written by tvos-tunnel.py")
    parser.add_argument("--refresh", action="store_true", help="upgrade an existing install (Upgrade command) instead of Install")
    args = parser.parse_args()

    try:
        info = read_ipa_info(args.ipa)
    except Exception as exc:  # noqa: BLE001
        print(f"could not read signed IPA metadata: {exc}", flush=True)
        return 1
    args.bundle_identifier = args.bundle_identifier or info["bundle_identifier"]
    if not args.bundle_identifier:
        print("the IPA has no bundle identifier", flush=True)
        return 1
    if info["bundle_identifier"] and info["bundle_identifier"] != args.bundle_identifier:
        print(
            f"bundle mismatch: IPA is {info['bundle_identifier']}, expected {args.bundle_identifier}",
            flush=True,
        )
        return 1

    with open(args.endpoint_file) as f:
        host, port = f.read().split()
    port = int(port)

    rsd = RemoteServiceDiscoveryService((host, port))
    await rsd.connect()
    # Checked on this connection: after a separate client (wireless probe)
    # connects and leaves, tvOS refuses the next client's service ports.
    if args.udid and rsd.udid != args.udid:
        print("The connected Apple TV is not the one this app was signed for. Pair it again.", flush=True)
        return 1
    os_version = rsd.peer_info.get("Properties", {}).get("OSVersion", "?")
    print(f"RSD CONNECTED os={os_version}", flush=True)

    proxy = InstallationProxyService(lockdown=rsd)

    if args.refresh:
        await run_install(lambda handler: proxy.upgrade(Path(args.ipa), handler=handler))
        print("REFRESH COMPLETE", flush=True)
    else:
        await run_install(lambda handler: proxy.install_from_local(Path(args.ipa), handler=handler))
        print("INSTALL COMPLETE", flush=True)

    # Verify the bundle is present on the device. A missing or unverifiable
    # bundle is a failure: exit non-zero so callers cannot report success.
    import json

    apps = await proxy.get_apps(bundle_identifiers=[args.bundle_identifier])
    observed = apps.get(args.bundle_identifier) if isinstance(apps, dict) else None
    if observed is None and isinstance(apps, dict) and args.bundle_identifier in apps:
        observed = apps[args.bundle_identifier]
    result = build_verification(args.bundle_identifier, observed, info)
    print(json.dumps(result), flush=True)
    if result["verified"]:
        print(f"FOUND {args.bundle_identifier}", flush=True)
        return 0
    print(f"MISSING {args.bundle_identifier} status={result['status']}", flush=True)
    return 1


if __name__ == "__main__":
    try:
        sys.exit(asyncio.run(main()))
    except InstallWaiting as e:
        print(e, flush=True)
        sys.exit(1)
    except Exception as e:  # noqa: BLE001
        # One line: this is what the dashboard shows.
        print(f"Installing on the Apple TV failed: {type(e).__name__}: {e}", flush=True)
        sys.exit(1)
