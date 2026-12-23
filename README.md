# Sidey

Sidey is a **self-hosted app library that keeps your sideloaded apps
installed, updated and working without you having to think about it.**

You install Sidey once on an always-on host (a VPS, NAS or spare Linux
machine), pair your iPhone/iPad — and experimentally, Apple TV — connect
your Apple signing account, choose your apps, and Sidey re-signs and
renews them before their provisioning profiles expire.

## Status: Reliability Beta

Sidey is **not yet 1.0**. The Go control plane and its PostgreSQL-backed
job/scheduler workflow pass the automated integration suite, and the
device-service verification contract is covered by behavioural tests.
What is *not* yet proven end-to-end is the full live workflow —
Apple authentication → signing → wireless install → unattended renewal
across a real expiry cycle on physical devices. Recovery behaviour
(server/worker restart mid-signing or mid-installation, expired job
leases, simultaneous refresh/claim races, offline devices returning
before expiry) is covered by PostgreSQL integration tests, and the
database backup/restore path has a runnable exercise
(`scripts/backup-restore-exercise.sh`, see
[docs/runbook/backup-restore.md](docs/runbook/backup-restore.md));
a physical clean-host move with paired devices is still pending.
Apple TV support is **experimental** (see
[SUPPORTED_PLATFORMS.md](SUPPORTED_PLATFORMS.md)).

The current development priority is reliability over new features:
installation verification, refresh correctness, recovery from restarts
and disconnects, and honest reporting of what is and isn't confirmed.

## How it works

```text
Web dashboard / iOS companion
            │
     Go control plane  ── PostgreSQL (deployments, installation records,
            │              persistent job queue with leases + retries)
            │
   ┌────────┴─────────┐
Scheduler            Signing worker (Rust)
(due refresh jobs)   (Apple auth, certificates, provisioning)
            │
   Device service (Python, same host)
   ├── iOS:  Rust wireless installer over RSD tunnel
   └── tvOS: Python installer over RSD tunnel (experimental)
            │
     iPhone / iPad / Apple TV
```

Key ideas:

- **Original IPA → signed derivative per device/account.** Refreshes
  always sign the original source IPA, never a derivative.
- **Persistent jobs.** Signing and installation run as leased,
  retryable jobs; a restart never loses an in-progress workflow.
- **Verified installs only.** An install counts as *verified* only when
  the device service reports a structured result confirming the bundle
  identifier, version/build and the real provisioning-profile expiry.
  Exit-code-only success is treated as a failed verification.
- **No assumed expiries.** If a refresh finishes without a confirmed
  expiry, the installation is recorded as `installed_unverified`
  (`verified_at` is not advanced, the previous expiry is kept) and a
  retry is scheduled — estimates are never silently converted into
  "verified" state.

### Installation states

| State | Meaning |
|---|---|
| Verified | Installation, bundle identity and profile expiry confirmed |
| Installed, unverified | Installer reported success but confirmation is incomplete |
| Unknown | Current device state cannot be established |
| Attention required | User intervention needed (auth, linkage, terminal failure) |
| Expired | Confirmed provisioning expiry has passed |

## Quick start

Sidey is designed for **private self-hosting** on a Linux host. See
[docs/installation/private-linux.md](docs/installation/private-linux.md)
for the production deployment guide (Docker Compose + systemd device
service), and [docs/pairing/](docs/pairing/) for initial device pairing.

The short version of the intended experience:

1. Deploy Sidey on an always-on host.
2. Pair your devices (USB onboarding, then wireless).
3. Connect your Apple account in the signing worker.
4. Install your apps from the dashboard.
5. Forget about signing until Sidey genuinely needs your attention.

## Repository layout

| Path | What it is |
|---|---|
| `cmd/control-plane` | Go control plane (API, scheduler, dashboard) |
| `cmd/signing-worker` | Go front-end for the Rust signing components |
| `internal/` | Jobs, scheduler, artifacts, retention, audit, auth |
| `scripts/` | Device service (`sidey-device.py`), installers, tunnels |
| `scripts/tests/` | Python behavioural tests for the device service |
| `rust/`, `third_party/isideload/` | Native signing / wireless install components |
| `ios/` | Native SwiftUI companion app |
| `web/` | Legacy dashboard at `/` + Svelte replacement built output at `/v2/` (embedded in the Go binary) |
| `web-src/` | Svelte 5 + TypeScript dashboard sources (see [web-src/MIGRATION.md](web-src/MIGRATION.md) for parity status) |
| `migrations/` | PostgreSQL migrations, applied in lexical order |
| `deploy/`, `packaging/` | Compose/systemd deployment and packaging |

## Development checks

```sh
go build ./... && go vet ./...
# Go integration tests need PostgreSQL (see .github/workflows/ci.yml):
DATABASE_URL="postgres://sidey:sidey@localhost:5432/sidey_test?sslmode=disable" go test ./...
# Python device-service behavioural tests (no device or deps needed):
python3 -m unittest discover -s scripts/tests
```

CI additionally compiles and checks the Rust components, shellchecks the
shell scripts, builds the Linux release packages, and builds/tests the
iOS companion on macOS.

## Documentation

- [ARCHITECTURE.md](ARCHITECTURE.md) — system design and decisions
- [SUPPORTED_PLATFORMS.md](SUPPORTED_PLATFORMS.md) — platform support matrix
- [docs/installation/private-linux.md](docs/installation/private-linux.md) — install & operate
- [docs/production-readiness.md](docs/production-readiness.md) — readiness evidence
- [docs/release-gates.md](docs/release-gates.md) — 1.0 physical-device evidence tracker (pending items explicit)
- [THREAT_MODEL.md](THREAT_MODEL.md) — security model

## Licence

See [LICENSING.md](LICENSING.md).
