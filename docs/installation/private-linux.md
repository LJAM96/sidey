# Install Sidey on a private Linux host

Use a Debian or Ubuntu Linux host with systemd, Docker Compose, Python 3.12, usbmuxd, and a private LAN or tailnet. The VPN path must reach the phone after USB is removed. This release path targets one configured iPhone per device-service host. Apple TV and remote nodes require separate qualification. Test WebUSB on the desktop that will perform initial pairing.

## Prepare the host

1. Use the same Sidey revision for the repository, Compose images, and device-service package. Build the device-service package on the target Linux architecture with `packaging/systemd/build-device-package.sh <version>` or use the matching CI artifact. Verify the accompanying SHA-256 checksum.
2. Create the `sidey` system group with GID 10001. Extract the archive in `/opt/sidey/releases` and point `/opt/sidey/current` at the extracted directory. Install the host packages with `apt install python3-venv age`. Create a Python 3.12 virtual environment at `/opt/sidey/venv-pmd3` and install the locked dependencies using `/opt/sidey/venv-pmd3/bin/pip install --require-hashes -r /opt/sidey/current/requirements.lock`.
3. Install the packaged `.service` and `.socket` files in `/etc/systemd/system`, install `sidey.conf` in `/etc/tmpfiles.d`, run `systemd-tmpfiles --create /etc/tmpfiles.d/sidey.conf`, and reload systemd. Copy the packaged `device.env.example` to `/etc/sidey/device.env`. Fill in the iPhone's UDID and reachable LAN or tailnet IP address. `SIDEY_PAIRING_PORT` is an optional hint: on a tailnet the tunnel uses the RemotePairing port advertised by the phone and remembers it after the first successful connection; on a flat LAN it can use the CoreDevice proxy over TCP 62078.
4. Choose direct USB, browser WebUSB, or Linux USB/IP for initial pairing. Follow the [initial pairing guide](../pairing/initial-pairing-options.md). WebUSB pairing runs from the dashboard after the control plane and HTTPS gateway are up.

## Start and validate

1. Populate the [Compose secrets](../../deploy/secrets/README.md), set a strong `SIDEY_ADMIN_API_KEY` and set `SIDEY_DOMAIN` to a hostname whose HTTPS certificate the companion can validate. Restrict host ingress to the intended LAN or tailnet. The default gateway restricts application requests to private sources and the control plane publishes port 8080 on loopback.
   If upgrading from an earlier deployment, stop and disable the legacy `sidey-refresh-agent` unit, rotate the administrator key and review existing companion tokens before bringing the gateway back online. Existing HTTP companion pairings require a new HTTPS pairing.

2. From the repository root, run the base and Oracle overlays with `docker compose -f deploy/compose.yaml -f deploy/compose.oracle.yaml up -d --build postgres migrate control-plane gateway`. Wait for the control plane to become healthy.
3. Issue a one-time enrollment token using `POST /api/v1/admin/enrolment-tokens` with the administrator bearer key and JSON body `{"label":"Signing worker","role":"signing_worker"}`. Set `SIDEY_SIGNING_WORKER_TOKEN` for first boot. Add `signing-worker` to the same Compose command. Sidey uses the public anisette servers that iLoader and SideStore run; they see generated machine identifiers, not your Apple ID or password. To use another server set `SIDEY_ANISETTE_URL`, or run your own with `--profile local-anisette`. The worker accepts up to three comma-separated HTTPS fallback URLs through `SIDEY_ANISETTE_FALLBACK_URLS`. It selects a reachable provider before starting an Apple sign-in. Keep the same provider during a sign-in attempt.
4. Enable `sidey-pairing.socket` if using WebUSB. Complete initial pairing from the dashboard; the pairing helper pauses `sidey-wireless-tunnel` for the session and starts it again when the session ends. Enable `sidey-wireless-tunnel` and `sidey-device` with systemd. Open the dashboard over HTTPS, sign in, and check that the device appears. Use **Pair iOS app** to create a five-minute, single-use companion pairing code.
5. Upload a small development IPA you control and deploy it from the dashboard. Respond to any active verification prompt. Check that the install reaches **Verified**, then open the app on the device. Sidey identifies itself to Apple the way current iLoader does (`SIDEY_ANISETTE_CLIENT_PROFILE=current`). Apple periodically starts refusing older identities. If sign-in begins failing with 503, check the [iLoader releases](https://github.com/nab138/iloader/releases) for a new identity, set the profile to `custom` with `SIDEY_ANISETTE_CLIENT_INFO` and `SIDEY_ANISETTE_USER_AGENT`, and recreate the worker. No rebuild is needed. Pin a qualified `SIDEY_ANISETTE_IMAGE` digest for a local provider. Provider state is stored separately from the certificate key.

## Sign in through Tailscale Serve

For a private tailnet deployment, configure the control plane with `SIDEY_TAILSCALE_LOGIN` set to the administrator’s exact Tailscale login and `SIDEY_TAILSCALE_SOCKET` set to an absolute Unix socket path such as `/run/sidey-serve/dashboard.sock`. Create the parent directory with mode 0700 for the control-plane UID and mount it into only the control-plane container. Run Tailscale Serve as root or as the socket owner, then point the dashboard’s HTTPS route at `unix:/run/sidey-serve/dashboard.sock`.

Keep `SIDEY_ADMIN_API_KEY` configured. It signs browser sessions and supports administrative API clients and manual recovery. Tailscale sign-in is available to the configured account through Serve.

## Automatic signing and app updates

A verified direct install joins the refresh calendar. By default Sidey schedules renewal 48 hours before the recorded profile expiry, while the device is reachable. The new expiry comes from the verified install. Apps installed before this tracking was added may need one verified reinstall to join the calendar.

**Auto-update** is off by default. Enable it per installed app under **My Devices & Sideloaded Apps**. Sidey can use a newer, approved stable IPA for the same bundle and platform. Catalog IPA imports continue to require approval.

If you installed a GitHub-hosted IPA from the catalog using **Native**, turn on **Auto-update** and confirm the suggested repository and IPA pattern. Sidey remembers the selected IPA and keeps any variant suffix when it can infer a version pattern from the release tag. The pattern must match exactly one IPA in the latest stable release. If a release has several matches or the filename changes, use **Edit GitHub source** to choose a more specific pattern.

Use **GitHub source** to connect another verified direct install or an older catalog install whose original repository was never recorded. Enter a public repository such as `owner/repository` and an asset name or pattern such as `MyApp.ipa` or `MyApp-*.ipa`. Only connect repositories you trust to publish updates for that app.

When **Auto-update** is on, Sidey checks the configured repository every 15 minutes by default (`GITHUB_UPDATE_POLL_SECONDS`). It checks size, the GitHub SHA-256 digest when provided, bundle ID, platform, and a higher stable app version. A valid new IPA can bring the next signing refresh forward and installs when the device is reachable. Sidey leaves an existing quarantined copy awaiting approval. Open **Edit GitHub source** to check the last poll or see why a release was skipped.

If signing the update fails, the refresh can use the current version. A successful update records the previous source IPA for recovery.

## Upgrade and recover

Take an encrypted snapshot before each upgrade with `systemctl start sidey-backup` ([setup](../runbook/backup-restore.md)). Keep a copy off-host and keep the age identity away from both. Save the deployed revision and host configuration in the same recovery record.

On a clean, private recovery host:

1. Stop Sidey writers. Verify `SHA256SUMS` in the backup directory. Authenticate and inspect archive entries with age and tar before restoring. Restore the matching Compose secrets and device-service build.
2. Start only Postgres against a fresh volume. Stream the decrypted archive to `pg_restore --exit-on-error -U sidey -d sidey` in the Postgres container.
3. Stream the decrypted storage archive to the control plane container with its volumes mounted and the application stopped, using tar with destination `/var/lib/sidey`. Restore the pairing archive under the directory that owns the systemd tunnel's pairing state. Use owner-only permissions on pairing material and signer credentials.
4. Start migrations, control plane, worker, gateway and device services in release order. Confirm the device identity and the existing signing certificate, then verify a scheduled refresh. For a rollback with an incompatible schema, restore the previous snapshot together with the previous image and device package.

A deployment is qualified after a corresponding clean-host restore and two real-device scheduled refresh cycles with retained app data. Record the account type, 2FA method, provider, OS build and release artifact used.
