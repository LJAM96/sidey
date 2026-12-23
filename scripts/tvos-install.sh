#!/bin/bash
# Wireless (no-USB) tvOS sign + install over a RemotePairing RSD tunnel,
# encoding the proven Phase G flow (plan.md status 2026-08-09):
#
#   1. patch the IPA for tvOS (UIDeviceFamily [3], CFBundleSupportedPlatforms
#      [TVOS], Mach-O LC_BUILD_VERSION platform 3)  - tvos-patch-ipa.py
#   2. sign with plumesign (register/device must exist; account session saved)
#   3. tunnel: RemotePairingTunnelService.connect(autopair=False) + TCP
#   4. install over the tunnel via InstallationProxy  - tvos-install.py
#   5. verify the bundle with get_apps
#
# The pair record must have been created from THIS host (it is
# network-scoped); the tunnel step needs root for the TUN device, while
# pair-verify/install run as an unprivileged user.
#
# Usage:
#   tvos-install.sh path/to/app.ipa [--refresh]
#
# Env: SIDEY_APPLE_ID (plumesign session), DEVICE_UDID (TV UDID),
#      DEVICE_IDENTIFIER (RemotePairing record identifier, optional =
#      DEVICE_UDID), DEVICE_IP, DEVICE_PORT (default 49152),
#      SIDEY_TVOS_DATA_DIR, VENV_PY (pmd3 venv python)
set -euo pipefail

REPO_DIR="$(cd "$(dirname "${BASH_SOURCE[0]}")/.." && pwd)"
SCRIPT_DIR="$REPO_DIR/scripts"
VENV_PY="${VENV_PY:-/opt/sidey/venv-pmd3/bin/python3}"

DEVICE_UDID="${DEVICE_UDID:?set DEVICE_UDID (Apple TV UDID)}"
DEVICE_IDENTIFIER="${DEVICE_IDENTIFIER:-$DEVICE_UDID}"
DEVICE_IP="${DEVICE_IP:?set DEVICE_IP (tailnet IP of the Apple TV)}"
DEVICE_PORT="${DEVICE_PORT:-49152}"
SIDEY_APPLE_ID="${SIDEY_APPLE_ID:?set SIDEY_APPLE_ID (plumesign session account)}"
WORK_DIR="${SIDEY_TVOS_DATA_DIR:-/var/lib/sidey/tvs}"
RSD_ENDPOINT_FILE="${RSD_ENDPOINT_FILE:-$WORK_DIR/tvs-endpoint}"

REFRESH=0
case "${2:-}" in
    --refresh | "") : ;;
    *) echo "usage: tvos-install.sh path/to/app.ipa [--refresh]" >&2; exit 2 ;;
esac
[ "${2:-}" = "--refresh" ] && REFRESH=1

IPA_PATH="${1:?usage: tvos-install.sh path/to/app.ipa}"
[ -f "$IPA_PATH" ] || { echo "IPA not found: $IPA_PATH" >&2; exit 1; }
command -v plumesign >/dev/null || { echo "plumesign not on PATH" >&2; exit 1; }
[ -x "$VENV_PY" ] || { echo "pmd3 venv python not found: $VENV_PY" >&2; exit 1; }

mkdir -p "$WORK_DIR"
IO_DIR="$WORK_DIR/io-$(basename "$IPA_PATH" .ipa)-$$"

BUNDLE_ID="$("$VENV_PY" - "$IPA_PATH" <<'PY'
import plistlib, sys, zipfile
ipa = sys.argv[1]
with zipfile.ZipFile(ipa) as z:
    name = next(n for n in z.namelist() if n.endswith("/Info.plist"))
    info = plistlib.loads(z.read(name))
print(info["CFBundleIdentifier"])
PY
)"
VERSION="$("$VENV_PY" - "$IPA_PATH" <<'PY'
import plistlib, sys, zipfile
ipa = sys.argv[1]
with zipfile.ZipFile(ipa) as z:
    name = next(n for n in z.namelist() if n.endswith("/Info.plist"))
    info = plistlib.loads(z.read(name))
print(info.get("CFBundleShortVersionString", ""))
PY
)"
BUILD="$("$VENV_PY" - "$IPA_PATH" <<'PY'
import plistlib, sys, zipfile
ipa = sys.argv[1]
with zipfile.ZipFile(ipa) as z:
    name = next(n for n in z.namelist() if n.endswith("/Info.plist"))
    info = plistlib.loads(z.read(name))
print(info.get("CFBundleVersion", ""))
PY
)"
echo "bundle id: $BUNDLE_ID"

# Confirm the paired TV is reachable and has the expected identity before signing.
# shellcheck source=scripts/tvos-lib.sh
# shellcheck source=scripts/tvos-lib.sh
. "$SCRIPT_DIR/tvos-lib.sh"
tvos_tunnel_ensure
tvos_tunnel_wait

WIRELESS_BIN="${SIDEY_WIRELESS_BIN:-$REPO_DIR/third_party/isideload/target/release/wireless}"
RSD_ADDR="$RSD_ADDR" RSD_PORT="$RSD_PORT" DEVICE_UDID="$DEVICE_UDID" timeout 12 "$WIRELESS_BIN" probe

# 1. Patch the IPA for tvOS.
"$VENV_PY" "$SCRIPT_DIR/tvos-patch-ipa.py" "$IPA_PATH" "$IO_DIR/patched.ipa"

# 2. Sign with plumesign. The device must be registered on the team
#    (plumesign account register-device --platform tvos in Phase G); this
#    signs only, never `sign-rsd` (which fails pair-verify for pmd3 records).
export SIDEY_TVOS_IO_DIR="$IO_DIR"
plumesign sign --apple-id --udid "$DEVICE_UDID" -u "$SIDEY_APPLE_ID" \
    -p "$IO_DIR/patched.ipa" -o "$IO_DIR/signed.ipa" \
    --output-provision "$IO_DIR/embedded.mobileprovision"

# 4. Install (or upgrade/refresh) over the tunnel (unprivileged).
# tvos-install.py is the verification authority: it emits the structured
# JSON contract (status/verified/bundle/version/build/profile_expiry_at)
# and exits non-zero when the bundle is missing or unverifiable. Under
# `set -e` that failure aborts this wrapper before any success lines.
REFRESH_ARGS=()
[ "$REFRESH" = 1 ] && REFRESH_ARGS+=(--refresh)
"$VENV_PY" "$SCRIPT_DIR/tvos-install.py" \
    --ipa "$IO_DIR/signed.ipa" \
    --bundle-identifier "$BUNDLE_ID" \
    --endpoint-file "$RSD_ENDPOINT_FILE" \
    "${REFRESH_ARGS[@]}"

# Machine-readable result lines for callers; the JSON contract line from
# tvos-install.py above is the authoritative verification result.
echo "SIDEY_BUNDLE_ID=$BUNDLE_ID"
echo "SIDEY_VERSION=$VERSION"
echo "SIDEY_BUILD=$BUILD"
echo "SIDEY_SIGNED_IPA=$IO_DIR/signed.ipa"
echo "SIDEY_PROVISION=$IO_DIR/embedded.mobileprovision"
echo "Done."