#!/bin/bash
# Install or verify a signed IPA on the target's authenticated RSD endpoint.
set -euo pipefail

REPO_DIR="$(cd "$(dirname "${BASH_SOURCE[0]}")/.." && pwd)"
BIN="${SIDEY_WIRELESS_BIN:-$REPO_DIR/third_party/isideload/target/release/wireless}"
RSD_ENDPOINT_FILE="${RSD_ENDPOINT_FILE:-/run/sidey/rsd-endpoint}"
IPA_PATH="${1:?pass a signed IPA}"
: "${DEVICE_UDID:?set the target device UDID}"

[ -x "$BIN" ] || { echo "Sidey wireless installer is missing: $BIN" >&2; exit 1; }
[ -f "$IPA_PATH" ] || { echo "Signed IPA not found" >&2; exit 1; }
[ -r "$RSD_ENDPOINT_FILE" ] || { echo "Device offline. Check the Sidey wireless tunnel." >&2; exit 1; }
read -r RSD_ADDR RSD_PORT < "$RSD_ENDPOINT_FILE"

mode=install
if [ "${VERIFY_ONLY:-0}" = "1" ]; then mode=verify; fi
exec env RSD_ADDR="$RSD_ADDR" RSD_PORT="$RSD_PORT" DEVICE_UDID="$DEVICE_UDID" "$BIN" "$mode" "$IPA_PATH"
