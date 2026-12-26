# Threat model

Status: Phase A definition. Revise during Phase M (security hardening) and whenever the topology changes.

## 1. Assets

| Asset | Location | Highest consequence |
|---|---|---|
| Apple account credentials | signing worker, encrypted at rest (Phase M) | Full control of the user's Apple developer identity; irreversible certificate actions |
| Signing certificate private keys | signing worker, envelope encrypted (Phase M) | Signing abuse; certificates linked to the user's identity |
| Provisioning profiles | DB + devices | Short lived by design (7 days free); drift if compromised |
| Pairing records | device service vault on the VPS, encrypted (Phase M) | Device impersonation; access to device services |
| Original IPA repository | artifact store | Supply chain tampering of distributed apps |
| Signed derivatives | artifact store cache | Tampered applications installed on devices |
| Web session credentials | control plane | Full administrative access |
| Job queue and audit log | PostgreSQL | Obfuscating unauthorised actions |
| GitHub access (GitHub App sign-in or pasted token) | control plane, private file on the signing-state volume | Read-only access to the selected private repositories |
| LiveContainer guest manifests (Phase L) | device service + device Documents | Unauthorised guest installs/removals on devices |
| Backup archives | storage volumes | Offline disclosure of everything above |

## 2. Actors

| Actor | Trust level |
|---|---|
| Administrator (single user, D4) | Fully trusted; the only human principal in v1 |
| Device service | Trusted process alongside the control plane on the VPS, limited to device services and pairing records; must not access Apple or GitHub credentials |
| Remote node (optional mode) | Copy of the device service on a separate host connected over Tailscale; same limits as the device service, exposure reduced by Tailscale ACLs |
| External internet attacker | Untrusted; faces the gateway, API, webhooks (post-v1) |
| Compromised container | Untrusted; workload isolation is the boundary |
| Malicious IPA author | Untrusted; IPA parsing happens in quarantine with validation before approval |
| Network observer | Untrusted; all external traffic should be TLS, inter-host traffic via Tailscale |

## 3. Threats and mitigations

### 3.1 Credentials and signing keys

| Threat | Mitigation | Phase |
|---|---|---|
| Database leak exposes raw Apple credentials | Store only encrypted credential references; envelope encryption with a separate key encryption key not stored in the database | M |
| Signing private key read by control plane | Keys live only in signing worker storage, encrypted; control plane has no path to raw keys | M, F |
| Key loss makes certificates unrecoverable | Backup of encrypted keys with separate backup encryption key; certificate revocation and recovery path | F, M, N |
| Credential brute force / lockout | Account lockout protection, failure counting on Apple account records | M |
| Secrets leak via logs | Structured redaction of secrets and pairing material | M |
| Apple credential compromise during agent enrolment | Enrolment uses one time tokens; the device service never receives Apple credentials | D, M |

### 3.2 Pairing records

| Threat | Mitigation | Phase |
|---|---|---|
| Pairing record theft enables device impersonation | Encrypted at rest in the device service vault on the VPS; separate vault; redacted from logs | H, M |
| Lost pairing record bricks remote device management | Recovery workflow; pairing records backed up separately | H, N |
| Device service compromise exposes device services | Default (same VPS) mode: device service scoped to minimum secrets and reachable only from the control plane over localhost; remote-node mode: Tailscale ACLs reduce exposure | M |

### 3.3 IPA repository and signing pipeline

| Threat | Mitigation | Phase |
|---|---|---|
| Malformed or malicious IPA breaks parsers | Quarantine before inspection; ZIP structure validation; reject malformed archives | E |
| Tampered IPA distributed to devices | Content addressed store keyed by SHA256; byte identical originals; hash verification of signed derivatives | E, N |
| Wrong platform/bundle identifier deployed | Inspector validates platform, bundle identifier, minimum OS, entitlements against source config | E, J |
| Same version re-signed with changed content | Changed artifact with same displayed version treated as suspicious, requires approval | J (post-v1) |
| Unauthorised upload | Single admin auth; audit events on every state change | D, M |

### 3.4 Device communication

| Threat | Mitigation | Phase |
|---|---|---|
| Devices reached from the wrong host | Default mode: device service is the only process with device mounts, adjacent to the control plane over localhost; remote-node mode: only the remote node carries device mounts | M |
| Tailscale loss mid-installation | Job resumption, idempotent job claims, per device locks | B, D |
| Locked/offline device causes endless retry | Explicit connection capability state; retry backoff; critical expiry alerts | H, I |
| tvOS discovery privileges leak to control plane | Avahi/DBus/usbmuxd mounts exist only in the device service container | C |

### 3.5 Web and API

| Threat | Mitigation | Phase |
|---|---|---|
| Brute force on admin login | MFA for administrators (v1: single admin), account lockout | M |
| Session theft | Session signing key as a Docker secret; short lived sessions | C, M |
| Webhook spoofing (post-v1) | Webhook signature validation and replay protection shipped with the webhook feature, not later | J |
| CSRF on dashboard | Standard dashboard CSRF protection | D |

### 3.6 Supply chain

| Threat | Mitigation | Phase |
|---|---|---|
| Malicious dependency in an image | Dependency manifests, SBOM per release, container scanning | C, M, O |
| Untrusted upstream component | Pinned commits in third_party/versions.lock; licence register in LICENSING.md | A |
| Modified upstream (LiveContainer fork, Phase L) | Pinned fork commit; manifest signature verification; hash verification | A, L |

### 3.7 LiveContainer guest delivery (Phase L)

| Threat | Mitigation | Phase |
|---|---|---|
| Unauthorised job placed in the inbox | Signed job manifest verified by LiveContainer | L |
| Altered IPA in the inbox | Hash verification against the signed manifest | L |
| Failed update destroys guest data | Install/update/remove actions preserve data containers; failed update leaves previous guest usable | L |

## 4. Process boundaries

The default deployment runs every process on the Oracle VPS. The three worker processes are isolated from each other so that a compromise of one never overlaps another's secrets, even though the hosts are shared.

```text
Internet ──TLS──► gateway ──► control-plane ──┬── postgres (DB: no raw keys)
                                             ├── signing-worker (Apple creds + keys only)
                                             └── device-service (pairing vault + device services only)
                                                  │
                                             Tailscale / USB
                                                  ▼
                                               devices
```

In the default VPS mode the control plane and device service run on the same host and talk over a localhost/Unix socket; in the optional remote-node mode the device service runs on a separate host connected over the tailnet.

- Control plane: never holds raw signing keys or Apple credential plaintext after enrolment; never has USB/Avahi device mounts.
- Signing worker: never holds pairing records; never talks to devices.
- Device service: never holds Apple account credentials, signing keys or GitHub credentials; receives only signed IPAs and pairing records.
- Devices: only accept installs from the device service using validated pairing.
- Remote node (optional mode): same device service limits, exposed across the tailnet; tailnet ACLs restrict it to its own device communication.

## 5. Residual risks

- Free team Apple accounts impose short profile lifetimes; a long outage can let all profiles lapse simultaneously. Mitigated by critical expiry alerts and backup of profiles, but a full lapse requires an online Apple interaction to recover.
- iOS determines whether suspended applications receive execution time; Phase L automation is best effort by design.
- atvloadly licensing is resolved (Sidey is AGPL-3.0, D11); the LiveContainer README licence discrepancy is a documentation bug to raise upstream, not an operational risk.
- The optional remote-node mode reintroduces remote device exposure compared with the default same-VPS mode; the tailnet is the compensating control, so remote-node deployments must keep Tailscale ACLs tight and the node free of other workloads.
