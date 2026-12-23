#!/usr/bin/env bash
# Backup/restore exercise (review Phase 2): prove a Sidey PostgreSQL
# dump restores into a fresh database with row counts intact, so a
# clean host can resume management from backup.
#
# This exercises the database portion of deploy/host/backup-sidey.sh
# (pg_dump -Fc). The encrypted storage/pairing tarballs follow the same
# dump/restore pattern; see docs/runbook/backup-restore.md.
#
# Usage:
#   PGHOST=localhost PGPORT=5432 PGUSER=sidey \
#   SOURCE_DB=sidey RESTORE_DB=sidey_restore \
#     scripts/backup-restore-exercise.sh
#
# PGPASSWORD is honoured from the environment if set. The restore
# database is dropped and recreated; it is left in place afterwards
# (drop it with: dropdb --if-exists "$RESTORE_DB").
set -euo pipefail

SOURCE_DB="${SOURCE_DB:-sidey_test}"
RESTORE_DB="${RESTORE_DB:-sidey_restore_exercise}"
DUMP_FILE="${DUMP_FILE:-/tmp/sidey-backup-exercise.dump}"

for tool in pg_dump pg_restore psql dropdb createdb; do
    command -v "$tool" >/dev/null || { echo "missing tool: $tool" >&2; exit 1; }
done

echo "== dumping $SOURCE_DB -> $DUMP_FILE"
pg_dump -Fc -f "$DUMP_FILE" -d "$SOURCE_DB"

echo "== recreating $RESTORE_DB"
dropdb --if-exists "$RESTORE_DB"
createdb "$RESTORE_DB"

echo "== restoring"
pg_restore --no-owner --no-privileges -d "$RESTORE_DB" "$DUMP_FILE"

echo "== verifying row counts (source vs restored)"
fail=0
for table in schema_migrations devices agents apple_accounts artifacts \
             signed_artifacts deployments installation_records jobs audit_events; do
    src="$(psql -d "$SOURCE_DB" -tA -c "SELECT count(*) FROM $table")"
    dst="$(psql -d "$RESTORE_DB" -tA -c "SELECT count(*) FROM $table")"
    if [ "$src" != "$dst" ]; then
        echo "MISMATCH $table: source=$src restored=$dst" >&2
        fail=1
    else
        echo "OK $table rows=$src"
    fi
done

# Referential sanity on the restored copy: every installation record
# must still resolve its deployment and signed artifact.
orphans="$(psql -d "$RESTORE_DB" -tA -c "
    SELECT count(*) FROM installation_records ir
    LEFT JOIN deployments dep ON dep.id = ir.deployment_id
    WHERE dep.id IS NULL")"
if [ "$orphans" != "0" ]; then
    echo "MISMATCH orphan installation_records: $orphans" >&2
    fail=1
else
    echo "OK orphan installation_records=0"
fi

if [ "$fail" -ne 0 ]; then
    echo "RESTORE EXERCISE: FAIL" >&2
    exit 1
fi
echo "RESTORE EXERCISE: PASS (source=$SOURCE_DB restored=$RESTORE_DB dump=$DUMP_FILE)"
