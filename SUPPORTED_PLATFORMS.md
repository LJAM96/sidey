# Supported platforms

Status: Reliability Beta. This file distinguishes the current
implementation from proven functionality and future plans — a plain
"v1 target" label is not evidence. Refresh at every release and after
Apple OS releases; a platform may only move to "supported" with
current physical-device evidence (install + unattended renewal).

## 1. Devices

| Platform | Current implementation | Transport | Status |
|---|---|---|---|
| iPhone | Device service (Python) driving the Rust wireless installer (`pymobiledevice3` RSD tunnel) | USB onboarding, then wireless debugging | Beta — automated tests pass; full live renewal cycle not yet proven |
| iPad | Same device service as iPhone | USB onboarding, then wireless debugging | Beta — same evidence as iPhone; no separate iPad-specific proof yet |
| Apple TV | Device service (Python) + `scripts/tvos-install.sh` (plumesign + Python InstallationProxy), gated by `SIDEY_ENABLE_TVOS=1` | Dashboard PIN pairing, then RemotePairing RSD tunnel over the local network | **Experimental** — scheduled-refresh dispatch is integration-tested, but no physical-device renewal evidence yet. Do not rely on it unattended. |

## 2. Operating system coverage

| OS | Coverage in v1 |
|---|---|
| iOS / iPadOS | Current stable major (27.x at the time of writing) and the previous major (26.x), plus the current beta when available. Version floor to be confirmed during Phase B testing. |
| tvOS | Current stable major and previous major, confirmed during Phase B/G testing. |
| Pairing modes | Persistent Lockdown pairing through usbmuxd preferred; iOS 27 network onboarding treated as a convenience feature (records may be retained only while the onboarding application stays open). |

Exact floors must be recorded in this file when Phase B transport results land.

## 3. Apple development teams

| Type | Status | Constraints |
|---|---|---|
| Free team | Primary target (D3) | Seven-day profiles, up to ten App IDs, three device registrations and three installed apps per device. Planned App ID set: our own client application, LiveContainer, one custom application. Multiple accounts may be enrolled to extend capacity and provide signing fallback (D12). |
| Paid team | Secondary | Longer profiles; no fixed App ID limit relevant to the platform. |

## 4. Hosts

| Host | Architecture | Role |
|---|---|---|
| Oracle Cloud VPS (AMD or ARM) | amd64, arm64 | Default full stack: control plane, signing worker, device service (production) |
| UGREEN NAS / Raspberry Pi / generic Linux | arm64/amd64 | Optional remote node: device service on a second host |
| macOS workstation | amd64/arm64 | Development host |
| Ordinary Linux server | amd64/arm64 | Full stack single host (non-VPS alternative) |

Docker images are published for linux/amd64 and linux/arm64 (plan "Image publishing").

## 5. Deployment targets

| Target | Support |
|---|---|
| direct | iOS, iPadOS, tvOS |
| livecontainer | iOS, iPadOS only (LiveContainer does not support tvOS) |

## 6. Explicitly out of scope for v1

- Windows hosts or clients.
- SideStore as a runtime dependency (optional compatibility mode only).
- Android, macOS or visionOS devices.
- Guest application features in LiveContainer: remote push notifications, full sandboxing of guests, unrestricted application extensions.
