# Tool review, 24 December 2026

What comparable tools do today, and what Sidey does about it. This replaces the version statements in the [November iLoader review](iloader-compatibility.md).

## Versions

| Tool | Latest | Sidey |
|---|---|---|
| [isideload](https://github.com/nab138/isideload) (Apple sign-in, provisioning, signing) | 0.6.4, 14 December | 0.6.4, vendored with local patches |
| [pymobiledevice3](https://github.com/doronz88/pymobiledevice3) (device pairing and tunnels) | 11.83.0, 23 December | 11.83.0 |
| [iLoader](https://github.com/nab138/iloader/releases) (reference client) | 2.4.5, 13 December | Same client identity approach |
| [idevice](https://github.com/jkcoxson/idevice) | 0.1.68 released; newer commits unreleased | 0.1.68 in the signer |
| [Impactor](https://github.com/khcrysalis/Impactor) | 2.7.3, repository archived 17 November | Not used for signing |

## Apple sign-in

- **Error `-29004`, "possible environment mismatch".** At least 16 iLoader reports appeared on 22 and 23 December, including on its latest release. Several users recovered by resetting the anisette state, which is the simulated Mac Apple sees. The cause on Apple's side is not known. [#1600](https://github.com/nab138/iloader/issues/1600), [#1603](https://github.com/nab138/iloader/issues/1603)
- Sidey had no way to do that reset: each reconnect reused the refused identity. It now records the refusal, tells the operator to connect the account again, and creates a new identity on that attempt. Unattended jobs never reset it, because Apple then asks for a code. Certificates are kept. This is covered by unit tests; it has not been exercised against Apple.
- Sidey's identity depends on a public anisette provider. Unattended work stays on the provider that last signed in, so an outage delays a renewal and does not trigger a code. The two-day renewal lead absorbs short outages.

## Re-signing

- Free accounts still get seven-day profiles, ten App IDs and three apps per device. Sidey renews two days early and keeps the same App ID, so renewals do not use up the quota.
- Sidey reinstalls the whole app in place. Renewing only the profile is faster but remains an experiment, as in the November plan.

## Pairing

WebUSB is the chosen method for iPhone and a PIN over the network for Apple TV. See [initial pairing](../pairing/initial-pairing-options.md).

## Security advisory

[RUSTSEC-2026-0620](https://github.com/RustSec/advisory-db/blob/main/crates/curve25519-dalek/RUSTSEC-2026-0620.md) covers `curve25519-dalek` 4.1.3, which Sidey uses. It only affects x86-64 builds made with nightly Rust. Sidey builds with stable Rust, so it is not exposed. Take the fix with the next `idevice` release.
