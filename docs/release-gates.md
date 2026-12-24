# Release gates — physical-device evidence tracker

Sidey 1.0 (see `review.md` §9) requires evidence that automated tests
cannot produce. This file tracks each gate explicitly: **pending**
means no qualifying run has been recorded yet. Do not mark a gate
passed on the basis of CI or simulator results.

| Gate | Acceptance criteria | Status | Recorded evidence |
|---|---|---|---|
| Automatic renewal | 3 consecutive real renewal cycles without intervention | ◐ partially proven | Apple TV, 2026-12-24, release `6b3dda4`: the scheduler picked up a due deployment, signed without a code and installed on the automatic retry after the TV was briefly unreachable. The due time was moved forward by hand, so it does not count toward the three. First natural renewal due 2026-12-29 |
| Installation verification | Zero false confirmations in failure testing | ◐ partially proven | Historical physical runs 2026-08-07: verify-v1 `matches_bundle=true`, verify-v2 version/build confirmed (phase-b scripts, see evidence below). Current product path: code-enforced structured contract + regression tests — no physical failure-injection run on the current device service yet |
| Data preservation | Existing app data survives every tested renewal | ⏳ pending hardware run | — (upgrade-path installs used in code; not observed on device) |
| Connectivity recovery | Automatic recovery after temporary disconnection | ◐ partially proven | Scheduler offline→return integration test; no physical tunnel-drop run |
| Restart recovery | Interrupted jobs recover without duplicate installs | ◐ partially proven | Lease-expiry/reap integration tests (restart mid-sign, mid-install) — server-side only, no device restart run (see `docs/runbook/phase-b-live-scenarios.md`, still PENDING) |
| Backup restoration | Clean host resumes management (DB + storage + pairing) | ◐ partially proven | DB dump/restore exercise PASS (`scripts/backup-restore-exercise.sh`, `docs/runbook/backup-restore.md`) — physical clean-host move with paired devices not yet run |
| Upgrade safety | Previous release upgrades without losing state | ◐ partially proven | Migration 000020 upgrade-safety integration test (seed on old schema → apply → backfill + scheduling) |
| Error handling | Every actionable failure gives a recovery path | ◐ partially proven | Attention/unverified states surfaced in dashboard + companion with next steps; full failure catalogue not yet exercised on hardware |
| Installation | New user completes setup without developer help | ⏳ pending | Onboarding guide implemented (dashboard + companion); no external-user trial recorded |
| Platform support | Each advertised platform has current physical-device evidence | ◐ partially proven (historical) | iOS: install/upgrade/verify/uninstall PASS on a physical iPhone 2026-08-07 (both USB and RSD transports, phase-b scripts + test IPA — not the current product workflow). Apple TV: Phase G 2026-08-09 tailnet remote pairing + RSD tunnel + tvOS-family install proven via plumesign (isideload registration 404s). Current workflow: Apple TV (AppleTV11,1, tvOS 27.4) pair, sign, install and verify PASS 2026-12-24. iPhone paired and reachable; install on the current release still pending |

## Recorded physical evidence (historical, from plan.md Phase B/G)

These runs predate the current product workflow (device service +
scheduler + verification contract). They prove transport/signing
primitives on real hardware, **not** the current end-to-end renewal
product. Run artifacts (`results/phase-b/…`) are gitignored and live
on the original VPS; the narrative record is in `plan.md`.

- **2026-08-07, RSD mode** (`rsd-20260807T202839Z`): D6 headless
  signonly signed test IPA `org.sidey.phasetest` (profile expiry
  captured in JSON); wireless-binary install PASS; build-bumped v2
  upgrade over v1 PASS with fresh profile.
- **2026-08-07, USB + RSD modes**: list/validate/info/apps via
  usbmuxd, install, verify-v1 (`matches_bundle=true`), upgrade
  v1→v2, verify-v2 (version 1.2/build 2), uninstall, final inventory
  — all PASS. House Arrest documents refused as expected (ADR-0006).
  First RSD run's verify/uninstall steps were blocked by usbmuxd
  being down (VirtualHere home server off); completed on re-run.
- **2026-08-09, Apple TV (Phase G)**: remote pairing over the
  tailnet, RSD tunnel, and tvOS-family install from the VPS proven;
  tvOS device registration works via plumesign (404 in isideload).
- **2026-12-24, Apple TV (AppleTV11,1, tvOS 27.4)**: PIN pairing from
  the dashboard, Apple signing through `isideload` 0.6.4, install and
  bundle/version verification over the tailnet; then a scheduler-driven
  renewal of the same app.
- **Explicitly not run**: locked-device and phone-restart scenarios
  (`plan.md`: “tests with locked/restarted phone still to run”;
  `docs/runbook/phase-b-live-scenarios.md` remains PENDING). No
  unattended Sidey-scheduler renewal cycle, and no app-data
  preservation assertion (test IPA carried no user data).

## How to record evidence

For each physical run, append a row (or extend the evidence cell) with:
date, host/device models + OS versions, Sidey version/commit, the exact
scenario (from `docs/runbook/phase-b-live-scenarios.md` or a new runbook
entry), and the observed result including job IDs. A gate moves to
✅ only when its acceptance criteria are met by recorded runs, not by
code inspection.
