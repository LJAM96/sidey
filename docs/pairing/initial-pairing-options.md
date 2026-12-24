# Initial pairing without VirtualHere

Sidey stores the iPhone's trusted Lockdown and RemotePairing records on the Linux host that runs the wireless tunnel. On a flat LAN the tunnel can use Apple's CoreDevice proxy over the Wi-Fi Lockdown service (TCP 62078). When the phone is only reachable over a tailnet, its lockdown listener may not accept remote connections and the tunnel uses RemotePairing instead. iOS chooses the RemotePairing port at boot; Sidey remembers the last working port and discovers a new one with Bonjour or a bounded scan. The phone needs a reachable LAN or tailnet address after USB is removed.

## Which method to use

Use **WebUSB**. It needs only desktop Chrome or Edge and a cable, installs nothing on the computer, and is needed once: afterwards everything is wireless. Use **USB/IP** only when the browser can't claim the phone and a Linux machine is available. VirtualHere and other virtual USB products are not needed; they add a permanently running service to solve a one-time step.

Evidence: a WebUSB session wrote the current iPhone record on 30 November 2026. On 23 December the tunnel still connected with it over the tailnet, with no cable. USB/IP is documented but has not been tried on the current release. Apple TV never uses USB; it pairs with a PIN.

## Pair from desktop Chrome or Edge

1. Configure `SIDEY_DEVICE_UDID` and `SIDEY_DEVICE_IP` in `/etc/sidey/device.env`. `SIDEY_PAIRING_PORT` is an optional hint; iOS changes the port at boot and the tunnel discovers it automatically. Install the updated device-service package and its systemd socket and service files. Enable `sidey-pairing.socket`. The control plane reaches it over the existing `/run/sidey` mount.
2. Sign in to the HTTPS dashboard and select **Pair iPhone over USB**. Connect and unlock the phone, choose it in the browser’s USB picker, and approve **Trust** on the phone when prompted. The pairing helper pauses `sidey-wireless-tunnel` for the session so it cannot hold a second lockdown session on the phone.
3. Wait for **Pairing complete**. Sidey verifies the staged record over the configured private network, saves it, and starts the wireless tunnel again. Unplug the phone and check that the device appears online in the dashboard. If the phone reboots, the tunnel finds the new RemotePairing port on its own.

The dashboard uses desktop WebUSB and the pinned MIT-licensed webmuxd transport. Pairing messages travel through a temporary same-origin administrator WebSocket to the Linux host. The browser never receives the saved keys. Chrome needs to claim the iPhone USB interface. The OS or another application can hold that interface. If this happens, use the USB/IP or direct USB path. Chrome on iPhone and iPad lacks this API. [Chrome WebUSB](https://developer.chrome.com/docs/capabilities/usb), [Chrome for iPhone and iPad](https://support.google.com/chrome/answer/12576972), [webmuxd](https://github.com/hack-different/webmuxd)

## Pair using direct USB or Linux USB/IP

Direct USB requires the iPhone on the Sidey host with `usbmuxd` running. USB/IP can present the same device to `usbmuxd` when the cable is connected to another Linux host. Use an access-controlled private network for TCP port 3240. [Linux USB/IP protocol](https://docs.kernel.org/usb/usbip_protocol.html)

| Computer | Action |
|---|---|
| Linux host with the cable | Load `usbip-host` and start `usbipd` on the private network. Use `usbip list --local` to identify the iPhone and `sudo usbip bind --busid BUS_ID` to export it. |
| Sidey VPS | Load `vhci-hcd` and run `sudo usbip attach --remote EXPORTER_IP --busid BUS_ID`. Confirm that `usbip port` and `usbmuxd` see the phone. |
| Sidey VPS | Run the command below, then approve **Trust** on the unlocked phone if prompted. |
| Both hosts | After success, detach on the VPS with `sudo usbip detach --port PORT`, using the port shown by `usbip port`. Unbind on the cable host with `sudo usbip unbind --busid BUS_ID`. |

Run the same pairing helper on the Sidey host for either attachment method:

```sh
sudo systemd-run --wait --pipe --collect \
  --property=EnvironmentFile=/etc/sidey/device.env \
  --property=Environment=SIDEY_TUNNEL_SERVICE=sidey-wireless-tunnel.service \
  /opt/sidey/venv-pmd3/bin/python3 /opt/sidey/current/scripts/pair-device.py
```

## Pair an Apple TV from the dashboard

1. Enable the tvOS device service: install the packaged `sidey-tvos-pairing.service` and the updated `sidey-device.service`, then reload systemd. Run `systemctl enable --now sidey-tvos-pairing.service`. The control plane reaches it over `/run/sidey/tvos-pairing.sock`; no PIN or key is ever stored in the browser.
2. On the Apple TV open **Settings → Remotes and Devices → Remote App and Devices** and leave that screen open.
3. In the dashboard open **Devices** and select **Find Apple TVs**, or enter the TV's address. Select **Connect**. The TV shows its six-digit PIN only after Sidey connects.
4. Enter the PIN and select **Pair**. Sidey writes the RemotePairing record on the host, registers the device as `tvos`, and stores its address for install and refresh jobs.

Close an app on the TV before updating it. tvOS holds the replacement while the app is open.

The pair record is network-scoped: it must be created by the same host that runs the tvOS tunnel. Re-pair if the pairing state on the host is replaced.

## Hardware qualification

Test with the target desktop OS and iPhone. After success, close the browser, disconnect USB or USB/IP, and verify an install after both the phone and the Sidey host restart. The browser and USB/IP paths have separate hardware requirements. [iLoader pairing research](../research/iloader-compatibility.md)

## Rebuild the browser dependency

From a checkout of webmuxd commit `02f25f70370385f261438f2e0cde903f4c22ad7f`, run esbuild 0.28.2 and copy the upstream license alongside the bundle:

```sh
esbuild src/MobileDevice.ts --bundle --format=esm --target=es2022 --minify --outfile=webmuxd.js
```
