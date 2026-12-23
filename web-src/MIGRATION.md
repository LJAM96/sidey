# Dashboard replacement: migration & parity tracker

The legacy dashboard is the 3,100-line `web/index.html` single file.
This directory is its replacement: **Svelte 5 + TypeScript + Vite**,
built to `web/v2/` and embedded in the Go binary (`webassets.Sub`
serves it at `/v2/`; the legacy dashboard remains at `/` until parity).
The production deployment needs no Node.js — `npm run build` output is
committed, and CI (`web` job) rebuilds and fails if `web/v2/` drifts
from these sources.

```sh
npm ci            # install (esbuild install script is allowlisted in package.json)
npm run check     # svelte-check + tsc
npm test          # vitest unit tests (health, store, pairing, accounts, LiveContainer/GitHub, QR)
npm run build     # -> ../web/v2 (commit the result)
npm run dev       # local dev server (proxies nothing; run the Go server and use same-origin)
```

## Parity status

| Area (legacy `web/index.html`) | New app (`web-src/`) | Status |
|---|---|---|
| Session sign-in (admin key → cookie) | Sign-in form via `/api/v1/dashboard/session` | ✅ |
| 5-destination navigation | Pill nav with persisted destination | ✅ |
| Overview: health headline + counts | Ported `deploymentHealth`/`summarizeHealth` (vitest-covered) | ✅ |
| Guided onboarding stepper | Ported `onboardingSteps` model (vitest-covered) | ✅ |
| Service status (workers, queue age, last renewal, backup, auth) | `ServiceStatus.svelte` vs `/dashboard/service-status` | ✅ |
| Library: installed apps grouped by device + Re-sign | Grouped table + `POST /admin/refresh` | ✅ (basic) |
| Devices: registration table | Read-only table | ✅ (read) |
| Activity: jobs + refresh calendar | Both tables | ✅ (read) |
| Settings: accounts list | Read-only list | ✅ (read) |
| Apple account connect / 2FA prompts | `AccountPanel.svelte` + `lib/accounts.ts`: connect form, delete, 4s prompt polling with method choices (unit-tested validation mirrors server) | ✅ |
| Pairing: USB (WebUSB), tvOS PIN, manual register, iOS pairing codes/tokens | `PairingPanel.svelte` + `UsbPairingPanel.svelte` + `lib/pairing.ts` (frame helpers unit-tested; vendor `webmuxd.js` copied with LICENSE) | ✅ (QR rendered from the payload with the vendored qrcodejs build; payload text + copy also provided) |
| App Store + sources + updates/subscriptions | `StorePanel.svelte` + `lib/store.ts` (filtering, version selection, install payloads — unit-tested) | ✅ |
| Sideload wizard (file upload → deploy/push → job polling, native + LiveContainer modes, slot indicators, friendly errors) | `SideloadPanel.svelte` (poll phases unit-tested) | ✅ |
| LiveContainer runtime install/push/cert flows (outside sideload wizard) | `LiveContainerPanel.svelte` + `lib/livecontainer.ts`: runtime install, `.p12` download (password from `X-P12-Password`), push to a non-tvOS device; artifact → LiveContainer deeplink ported | ✅ |
| Artifacts repository/quarantine actions | `ArtifactsPanel.svelte`: list, approve (PATCH), LiveContainer install deeplink | ✅ |
| GitHub update sources, auto-update toggles | `UpdateControls.svelte` + `lib/livecontainer.ts`: per-app auto-update PATCH, GitHub source PUT/DELETE, catalog suggestion prefill, last-checked/error display (validation mirrors server regexes, unit-tested) | ✅ |
| Agent/certificate administration | Certificate export/push covered by `LiveContainerPanel.svelte`; the legacy dashboard exposes no agent-administration UI | ✅ |

Rule: nothing is removed from the legacy dashboard until its
replacement above is ✅ and exercised. All rows are now ported; the
final cutover still waits for the flows to be exercised against a real
deployment (live Apple account, paired device, actual install/refresh),
because unit and integration tests cannot prove Apple/device behaviour.
The cutover swaps `/` to the Svelte app and deletes `web/index.html` in
one change.

Note on pairing-code scopes: the server accepts exactly one scope per
code (`internal/api/pairing_codes.go`), so the legacy UI's combined
"read,control" option always failed against the current server. The
Svelte port offers a single-scope select (read/control) instead.

## Structure

```text
web-src/src/
  main.ts            mount point
  App.svelte         shell: nav, destinations, data loading/polling
  components/        HealthBadge, ServiceStatus, Onboarding, AccountPanel,
                     PairingPanel, UsbPairingPanel, StorePanel,
                     SideloadPanel, ArtifactsPanel, LiveContainerPanel,
                     UpdateControls
  vendor/            webmuxd.js + qrcode.min.js (with LICENSE files)
  lib/
    api.ts           typed dashboard API client
    health.ts        deploymentHealth, summarizeHealth, onboardingSteps (pure, tested)
    accounts.ts      account connect/delete + 2FA prompt flows (tested)
    pairing.ts       tvOS/manual/companion pairing + USB frame helpers (tested)
    store.ts         store filtering/versions, sideload phases, slot info,
                     friendly errors, install payloads (pure, tested)
    livecontainer.ts LiveContainer install/cert flows + GitHub source
                     validation/auto-update payloads (pure, tested)
    qr.ts            lazy QR renderer for pairing payloads (tested)
    types.ts         API row/response types mirroring internal/api
    *.test.ts        vitest unit tests
```
