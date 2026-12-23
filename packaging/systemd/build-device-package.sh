#!/usr/bin/env bash
set -euo pipefail

repo="$(cd "$(dirname "${BASH_SOURCE[0]}")/../.." && pwd)"
version="${1:?usage: build-device-package.sh VERSION [OUTPUT_DIR]}"
output="${2:-$repo/dist}"
[[ "$version" =~ ^[0-9A-Za-z][0-9A-Za-z.+-]*$ ]]
[[ "$(uname -s)" == Linux ]] || { echo "Build on the target Linux architecture." >&2; exit 1; }
case "$(uname -m)" in
    x86_64) architecture=amd64 ;;
    aarch64) architecture=arm64 ;;
    *) echo "Unsupported architecture." >&2; exit 1 ;;
esac
cargo build --locked --release --manifest-path "$repo/third_party/isideload/Cargo.toml" -p wireless
mkdir -p "$output"
stage="$(mktemp -d)"
trap 'rm -rf "$stage"' EXIT
name="sidey-device-$version-linux-$architecture"
mkdir -p "$stage/$name"/{bin,scripts,systemd}
install -m 0755 "$repo/third_party/isideload/target/release/wireless" "$stage/$name/bin/wireless"
install -m 0755 "$repo"/scripts/{sidey-device.py,pair-device.py,pairing_ports.py,tvos-pair.py,wireless-install.sh,wireless-tunnel.py,installed-apps.py,livecontainer-push.py,tvos-install.sh,tvos-tunnel.py,tvos-lib.sh,tvos-patch-ipa.py,tvos-install.py,tvos-uninstall.sh,tvos-uninstall.py} "$stage/$name/scripts/"
install -m 0755 "$repo/deploy/host/backup-sidey.sh" "$stage/$name/scripts/"
install -m 0644 "$repo"/deploy/host/{sidey-device.service,sidey-wireless-tunnel.service,sidey-pairing.socket,sidey-pairing@.service,sidey-tvos-pairing.service,sidey-backup.service,sidey-backup.timer,sidey.conf} "$stage/$name/systemd/"
install -m 0644 "$repo"/packaging/systemd/{requirements.lock,device.env.example,backup.env.example} "$stage/$name/"
install -m 0644 "$repo/LICENSE" "$stage/$name/LICENSE"
install -m 0644 "$repo/third_party/isideload/LICENSE" "$stage/$name/LICENSE-isideload"
tar -C "$stage" -czf "$output/$name.tar.gz" "$name"
(cd "$output" && sha256sum "$name.tar.gz" > "$name.tar.gz.sha256")
