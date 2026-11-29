#!/usr/bin/env bash
# Run from the repository with production Compose variables loaded.
# Quiesce Sidey writers, device agents, and the tunnel before taking a snapshot.
set -euo pipefail
umask 077

destination="${1:?usage: backup-sidey.sh DESTINATION}"
recipient="${SIDEY_BACKUP_RECIPIENT:?set an age public recipient}"
pairing="${SIDEY_PAIRING_HOME:-/root/.pymobiledevice3}"
compose=(docker compose -f deploy/compose.yaml)
for service in control-plane signing-worker; do
    if [[ -n "$("${compose[@]}" ps -q --status running "$service")" ]]; then
        echo "Stop $service before taking a consistent snapshot." >&2
        exit 1
    fi
done

mkdir -p "$destination"
stage="$(mktemp -d "$destination/.sidey-backup-XXXXXXXX")"
trap 'rm -rf "$stage"' EXIT
"${compose[@]}" exec -T postgres sh -ec 'PGPASSWORD="$(cat /run/secrets/db_password)" pg_dump -U sidey -d sidey -Fc' |
    age -r "$recipient" -o "$stage/postgres.dump.age"
"${compose[@]}" run --rm --no-deps -T --entrypoint tar control-plane -C /var/lib/sidey -cf - artifacts signing-worker |
    age -r "$recipient" -o "$stage/sidey-storage.tar.age"
tar -C "$(dirname "$pairing")" -cf - "$(basename "$pairing")" |
    age -r "$recipient" -o "$stage/pairing.tar.age"
(
    cd "$stage"
    sha256sum postgres.dump.age sidey-storage.tar.age pairing.tar.age > SHA256SUMS
)
name="sidey-$(date -u +%Y%m%dT%H%M%SZ)-${stage##*-}"
mv "$stage" "$destination/$name"
printf '%s\n' "$destination/$name"
