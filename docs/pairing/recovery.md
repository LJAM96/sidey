# Pairing recovery procedure

Applies to iPhone, iPad and Apple TV. Phase B must verify this procedure; update it with the verified commands and timings.

## 1. Detect the failure state

Use the device connection capability states (ADR-0005):

| State | Meaning | Action |
|---|---|---|
| `paired_but_unreachable` | Pairing record exists, device unreachable (offline, network changed) | Wait/retry, verify network path (WiFi same LAN, Tailscale route) |
| `pairing_invalid` | Record exists but lockdown rejects the session | Re-pair (section 3) |
| `device_locked` | Device is locked; session may fail | Ask the user to unlock; retry after unlock |
| `developer_mode_required` | Developer Mode disabled on the device | Enable in Settings → Privacy & Security → Developer Mode, reboot the device |

`validate` in the transport spike prints whether the pairing record exists and whether a TLS session starts, which is the fast diagnostic:

```sh
transport-spike --udid <UDID> validate
# pair_record=present / session=ok
```

## 2. Backup the pairing state

The wireless refresh path depends on state that cannot be recreated without a
USB session or an Apple login: the RemotePairing (RPPairing) record used by
the RSD tunnel, and the isideload cert identity (the free team has a 3/3 cert
quota — a new cert name is rejected). Back these up together.

On the VPS, a daily backup runs automatically:

```sh
systemctl list-timers sidey-pairing-backup.timer
ls -lt /var/backups/sidey/
```

- `scripts/backup-pairing-state.sh` tars `/root/.pymobiledevice3`,
  `/home/ubuntu/.pymobiledevice3`, `/var/lib/usbmuxd` (if present),
  `/var/lib/sidey/isideload` and `/var/lib/sidey/refresh-agent`, encrypts
  with gpg (AES-256, passphrase at `/root/.sidey-backup-passphrase`), verifies
  the archive, and keeps the newest 7 (`SIDEY_BACKUP_RETENTION`).
- Run it manually: `sudo /home/ubuntu/git/sidey-server/scripts/backup-pairing-state.sh`
- The tarball is self-contained and encrypted: copy it off the host for real
  redundancy (e.g. any local machine via `scp`/tailscale). Keep the
  passphrase file together with it.

### 2.1 Restore on a rebuilt VPS

1. Install pymobiledevice3 and isideload state directories:

```sh
sudo mkdir -p /root/.pymobiledevice3 /var/lib/sidey
gpg --batch --decrypt --passphrase-file /root/.sidey-backup-passphrase \
    < pairing-state-*.tar.gz.gpg | sudo tar xzf - -C /
```

   The archive stores absolute paths, so this restores each file in place.

2. Verify the RPPairing record parses and the tunnel can start:

```sh
sudo python3 -c "import plistlib; plistlib.load(open('/root/.pymobiledevice3/remote_00008120-001E11211184C01E.plist','rb')); print('ok')"
sudo systemctl start sidey-wireless-tunnel.service
cat /run/sidey/rsd-endpoint   # a live listener appears
```

3. If the cert identity was restored, the next refresh reuses the existing
   certificate (no new name, no quota rejection).

If no backup exists, re-pairing requires a USB session (section 3) and the
cert identity must be re-created (it will consume the last free-team cert
slot unless an old one is revoked).

## 3. Re-pair USB (iPhone / iPad)

1. Connect the phone over USB with a cable that supports data.
2. Unlock the phone.
3. Pair again:

```sh
transport-spike --udid <UDID> pair
# accept the trust dialog on the phone
```

4. Validate:

```sh
transport-spike --udid <UDID> validate
```

### 3.1 VPS only topology bootstrap (D13)

The [initial pairing guide](initial-pairing-options.md) covers WebUSB and Linux USB/IP for VPS deployments. For existing VirtualHere installations:

1. Plug the phone into a machine running the VirtualHere server (or usbip); both machines must be on the tailnet. On the VPS, run the VirtualHere client so usbmuxd sees a virtual USB port.
2. Pair through the agent as if the device were local:

```sh
transport-spike --udid <UDID> pair
# accept the trust dialog on the phone
transport-spike --udid <UDID> validate
```

3. The pairing record is stored in the device service vault on the VPS directly.

Fallback path (record transfer), when VirtualHere is not available:

1. On the local machine (Mac or Linux with usbmuxd): pair per section 3, then export the record:

```sh
transport-spike --udid <UDID> pair
python3 - <<'EOF'
# usbmuxd stores records per device; export the record directory for <UDID>
# (Linux: /var/lib/usbmuxd/, macOS: ~/Library/Developer/PrivateFrameworks/
# CoreDevice.framework/.../pairairport/*.plist). Copy the matching record.
EOF
```

2. Transfer the record to the VPS (scp / tailscale serve / secret copy) and import it into the device service's pairing vault (vault path: `pairing-vault` volume, device service reads it at startup).
3. The device service validates with `validate` (it uses the vault record instead of usbmuxd for TCP connections).
4. The phone must be on the tailnet (Tailscale app or home subnet router) so the device service's Tailscale address reaches it.

Once a record exists on the VPS, it survives only if backed up; losing it means another USB session on a local machine.

5. If the device still rejects the record, clear the stale record first:

```sh
# Linux: remove the record file and restart usbmuxd
sudo rm /var/lib/usbmuxd/<UDID>
sudo systemctl restart usbmuxd
# or macOS: settings for the host pairing must be forgotten in Finder/Apple Configurator
```

6. If pairing still fails: on the phone, Settings → General → Transfer or Reset iPhone → Reset → Reset Network Settings (this forgets host trust), then repeat 1-4.

### 3.1 Wireless tunnel and USB pairing

The WebUSB pairing helper stops `sidey-wireless-tunnel.service` for the duration of a USB pairing session and starts it again when the session ends. Do not start the tunnel manually while the phone is plugged in for pairing: a second lockdown session under the same HostID makes the phone answer `SessionActiveError`. If that error still appears, unplug and reconnect the phone, close Finder/iTunes/Xcode and other pairing tabs, wait a minute, and retry.

### 3.2 RemotePairing port after a reboot

iOS chooses a new RemotePairing port at boot. The wireless tunnel tries the last working port first, then Bonjour, then a bounded scan of the private TCP range against the configured device address. The successful port is cached in `/var/lib/sidey/pairing-port`, and a scan is rate-limited to once every ten minutes. Check the tunnel log after a reboot:

```sh
sudo journalctl -u sidey-wireless-tunnel.service -n 50 --no-pager
sudo cat /run/sidey/rsd-endpoint
```

If the cached port is wrong but the phone is offline, the tunnel waits for the next retry. To force a fresh discovery once the phone is back, remove `/var/lib/sidey/pairing-port` and `/var/lib/sidey/pairing-port-scan`, then restart `sidey-wireless-tunnel.service`. The optional `SIDEY_PAIRING_PORT` in `/etc/sidey/device.env` is only a hint.

## 4. Wireless debugging

1. Pair over USB first (section 3).
2. On the phone: Settings → Developer → Wireless Debugging, or enable via Xcode / Apple Configurator.
3. Confirm the device appears in `transport-spike list` with a `Network` connection type.
4. Re-validate after the phone has moved to a different network; wireless debugging records are per network segment.
5. Note (plan): iOS 27 network onboarding records may be retained only while the onboarding application stays open; prefer persistent Lockdown pairing through usbmuxd for unattended operation.

## 5. Apple TV

1. Use **Pair Apple TV** in the dashboard. It drives `sidey-tvos-pairing.service` on the host and the six-digit PIN shown on the TV. The atvloadly derived helper remains available for operator recovery, but its separate web UI is not part of the dashboard.
2. Bonjour discovery only works when the Sidey host shares a LAN with the Apple TV. When the host is on a tailnet, enter the TV's reachable address and RemotePairing port manually; the pair record is still created on the Sidey host and reused by the RSD tunnel.

## 6. Replacing a lost device service

1. Deploy a replacement device service host (the VPS itself for same-host mode, or a fresh remote node) with the same Tailscale identity (restore the Tailscale state volume) or a new tailnet node.
2. Restore the pairing state from the section 2.1 backup.
3. Re-attach devices: for each device, run `validate`; devices whose records were lost are re-paired with section 3.
4. Update the device records' assignment in the control plane.

## 7. Post-recovery checks

- `transport-spike --udid <UDID> apps` shows the installed inventory (it must match the control plane's `InstallationRecord`).
- `transport-spike --udid <UDID> verify --bundle-id <id>` shows the profile expiry; the refresh scheduler reschedules from the new verified expiry.
- Log every recovery action as an audit event (Phase D).
