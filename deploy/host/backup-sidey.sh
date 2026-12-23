#!/usr/bin/env bash
# Encrypted snapshot of everything Sidey needs to resume on a clean host.
# Safe to run while Sidey is up: the database dump is transactionally
# consistent and is taken before the files it refers to, so every row in the
# snapshot has its file. Writes one timestamped directory per run.
#
# Usage: backup-sidey.sh [DESTINATION]      (default /var/backups/sidey)
#
# Env:
#   SIDEY_BACKUP_RECIPIENT  age public key (required). Keep the matching
#                           identity off this host.
#   SIDEY_BACKUP_KEEP       snapshots to retain (default 14)
#   SIDEY_COMPOSE_PROJECT   Compose project name (default sidey)
#   SIDEY_PAIRING_HOME      pairing records (default: wherever
#                           pymobiledevice3 keeps them for root)
set -euo pipefail
umask 077

destination="${1:-/var/backups/sidey}"
recipient="${SIDEY_BACKUP_RECIPIENT:?set an age public recipient}"
keep="${SIDEY_BACKUP_KEEP:-14}"
project="${SIDEY_COMPOSE_PROJECT:-sidey}"
[[ "$keep" =~ ^[1-9][0-9]*$ ]] || { echo "SIDEY_BACKUP_KEEP must be a positive integer" >&2; exit 1; }

container() {
    local id
    id="$(docker ps -q --filter "label=com.docker.compose.project=$project" \
        --filter "label=com.docker.compose.service=$1")"
    [[ -n "$id" ]] || { echo "Sidey $1 container is not running" >&2; return 1; }
    printf '%s\n' "$id"
}
postgres="$(container postgres)"
control_plane="$(container control-plane)"
signing_worker="$(container signing-worker)"

mkdir -p "$destination"
exec 9>"$destination/.lock"
flock -n 9 || { echo "A backup is already running" >&2; exit 1; }
stage="$(mktemp -d "$destination/.stage-XXXXXXXX")"
trap 'rm -rf "$stage"' EXIT

seal() { age -r "$recipient" -o "$stage/$1"; }

docker exec "$postgres" pg_dump -U sidey -d sidey -Fc | seal postgres.dump.age
docker exec "$control_plane" tar -C /var/lib/sidey -cf - artifacts signing-worker | seal sidey-storage.tar.age
# The signing identity is encrypted with this key; without it the storage
# archive cannot be used and a free team may have no certificate slot left.
docker exec "$signing_worker" tar -C /run/secrets -chf - apple_credential_key | seal signing-key.tar.age

# pymobiledevice3 moved its records from the first location to the second.
if [[ -n "${SIDEY_PAIRING_HOME:-}" ]]; then
    pairing_homes=("$SIDEY_PAIRING_HOME")
else
    pairing_homes=(/root/.pymobiledevice3 /root/.local/share/pymobiledevice3)
fi
host_paths=()
paired=0
for path in "${pairing_homes[@]}"; do
    if compgen -G "$path/*.plist" > /dev/null; then
        host_paths+=("${path#/}")
        paired=1
    fi
done
if ((!paired)); then
    echo "WARNING: no pairing records in ${pairing_homes[*]}; a restored host must re-pair" >&2
fi
for path in /etc/sidey /var/lib/sidey/pairing-port /var/lib/usbmuxd; do
    if [[ -e "$path" ]]; then host_paths+=("${path#/}"); fi
done
if ((${#host_paths[@]})); then
    tar -C / -cf - "${host_paths[@]}" | seal host.tar.age
fi

for file in "$stage"/*.age; do
    [[ "$(stat -c %s "$file")" -gt 256 ]] || { echo "Backup is implausibly small: ${file##*/}" >&2; exit 1; }
done
(cd "$stage" && sha256sum ./*.age > SHA256SUMS)
name="sidey-$(date -u +%Y%m%dT%H%M%SZ)"
mv "$stage" "$destination/$name"
# The control plane lists this directory to report backup freshness. Each
# snapshot inside stays owner-only.
chmod 0755 "$destination"
printf '%s\n' "$destination/$name"

find "$destination" -mindepth 1 -maxdepth 1 -type d -name 'sidey-*Z' -print |
    sort -r | tail -n "+$((keep + 1))" |
    while IFS= read -r old; do rm -rf -- "$old"; done
