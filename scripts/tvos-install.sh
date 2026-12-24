#!/bin/bash
# Install a signed IPA on a paired Apple TV over the network and verify it.
# Signing happens in the signing worker; this host never sees Apple credentials.
#
# Usage: tvos-install.sh path/to/signed.ipa
#
# Env: DEVICE_UDID, DEVICE_IDENTIFIER (pairing record name), DEVICE_IP,
#      DEVICE_PORT (last known tunnel port), VENV_PY, SIDEY_WIRELESS_BIN
set -euo pipefail

REPO_DIR="$(cd "$(dirname "${BASH_SOURCE[0]}")/.." && pwd)"
SCRIPT_DIR="$REPO_DIR/scripts"
VENV_PY="${VENV_PY:-/opt/sidey/venv-pmd3/bin/python3}"
WIRELESS_BIN="${SIDEY_WIRELESS_BIN:-$REPO_DIR/third_party/isideload/target/release/wireless}"

IPA_PATH="${1:?usage: tvos-install.sh path/to/signed.ipa}"
: "${DEVICE_UDID:?set DEVICE_UDID (Apple TV UDID)}"
DEVICE_IDENTIFIER="${DEVICE_IDENTIFIER:-$DEVICE_UDID}"
: "${DEVICE_IP:?set DEVICE_IP (address of the Apple TV)}"
DEVICE_PORT="${DEVICE_PORT:-49152}"
[ -f "$IPA_PATH" ] || { echo "Signed IPA not found" >&2; exit 1; }

# shellcheck source=scripts/tvos-lib.sh
. "$SCRIPT_DIR/tvos-lib.sh"
tvos_tunnel_open

# The profile is for one device: confirm this is that Apple TV.
RSD_ADDR="$RSD_ADDR" RSD_PORT="$RSD_PORT" DEVICE_UDID="$DEVICE_UDID" timeout 30 "$WIRELESS_BIN" probe

# tvos-install.py is the verification authority: it prints the structured
# result and exits non-zero when the app cannot be confirmed on the device.
"$VENV_PY" "$SCRIPT_DIR/tvos-install.py" --ipa "$IPA_PATH" --endpoint-file "$RSD_ENDPOINT_FILE"
