# Backup & restore runbook

`deploy/host/backup-sidey.sh` captures all Sidey state, encrypted with age
and listed in `SHA256SUMS`:

| Archive | Contents | Why it matters |
|---|---|---|
| `postgres.dump.age` | PostgreSQL dump (`pg_dump -Fc`) | Deployments, installation records, jobs, devices, accounts |
| `sidey-storage.tar.age` | Artifact storage and signing-worker state | Original IPAs, signed derivatives, encrypted certificate material |
| `signing-key.tar.age` | Key that decrypts the signing-worker state | Without it the certificate material is unusable |
| `host.tar.age` | Pairing records, `/etc/sidey`, last RemotePairing port | Device trust; without it every device must re-pair |

It runs while Sidey is up. The database is dumped before the files it refers
to, so every row in a snapshot has its file.

## Turn on daily backups

1. On another machine run `age-keygen -pq=false -o sidey-backup-identity.txt` (drop `-pq=false` on age older than 1.3; Ubuntu 24.04 cannot encrypt to the newer post-quantum keys) and keep
   that file there. It is the only way to open a backup.
2. On the Sidey host install `age`, copy `backup.env.example` to
   `/etc/sidey/backup.env` and set the public key.
3. `systemctl enable --now sidey-backup.timer`, then
   `systemctl start sidey-backup` and check that `/var/backups/sidey` has a
   snapshot.
4. Copy snapshots off the host. A backup on the same disk does not survive
   losing the disk.

Set `SIDEY_BACKUP_DIR` on the control plane to the directory holding
these backup outputs (one timestamped directory per backup). The
dashboard Service status card (`GET /api/v1/dashboard/service-status`)
then reports backup freshness and flags backups older than 7 days as
degraded; unset means “not configured” (no freshness signal).

## Restore on a clean host

1. Provision the host and install Sidey per
   [docs/installation/private-linux.md](../installation/private-linux.md)
   (do not start the control plane against an empty database yet, or
   start it only to run migrations — the restore below overwrites).
2. Decrypt the archives with your age private key and verify
   `SHA256SUMS`.
3. Restore PostgreSQL:

   ```bash
   createdb sidey   # fresh database, correct owner/password per compose
   pg_restore --no-owner --no-privileges -d sidey postgres.dump
   ```

4. Put `apple_credential_key` back in `deploy/secrets`, then untar storage and host records into the paths from the original
   host’s environment (`/var/lib/sidey/...`, pairing home), preserving
   permissions — the device service runs the install wrappers as root
   and reads pairing records from these paths.
5. Start the stack (`docker compose up -d` + device service units).
6. Verify:
   - Dashboard shows the same devices/apps as before the move.
   - `GET /healthz` and the refresh calendar show the same next-due
     dates (no deployment should come up “unknown” or unlinked).
   - Run one manual refresh per device family and confirm it verifies
     (bundle + real profile expiry) before trusting unattended renewal.

## Automated exercise (database portion)

`scripts/backup-restore-exercise.sh` dumps a source database, restores
it into a fresh database, and compares row counts for all core tables
plus an orphan check on installation records:

```bash
PGHOST=localhost PGPORT=5432 PGUSER=sidey \
SOURCE_DB=sidey RESTORE_DB=sidey_restore_exercise \
  scripts/backup-restore-exercise.sh
# -> RESTORE EXERCISE: PASS
```

After restoring, the exercise database can be smoke-tested with the
integration suite, e.g.
`DATABASE_URL=postgres://sidey@localhost:5432/sidey_restore_exercise go test ./internal/api/ -run TestRefreshCompletedUsesReportedExpiry`
(note the suite truncates tables between tests — use a throwaway
restore target, never the restored production database).

## Exercise record

| Date | Host | Source → restored | Result |
|---|---|---|---|
| 2026-12-16 | Local dev machine, PostgreSQL 16 (brew), port 5433 | `sidey_test` (seeded exercise device/deployment/record + leftover suite data) → `sidey_restore_exercise` via `pg_dump -Fc`/`pg_restore` | **PASS** — row counts matched for `schema_migrations` (20), `devices` (2), `agents` (2), `apple_accounts` (2), `artifacts` (2), `signed_artifacts` (2), `deployments` (1), `installation_records` (1), `jobs` (1), `audit_events` (6); 0 orphan installation records; restored DB then passed `TestRefreshCompletedUsesReportedExpiry` and `TestRestartDuringSigningRequeuesAndCompletes` |

## Still pending (physical)

This proves the database dump/restore path on a clean database. It does
**not** by itself prove a clean-host move with real devices: pairing
records restored to different paths/hosts, tunnel re establishment, and
a verified refresh after the move still need a physical-device run
(see [phase-b-live-scenarios.md](phase-b-live-scenarios.md)). Until
that run passes, treat clean-host restore as *database-proven,
device-unproven*.
