# Initial pairing without VirtualHere

Sidey stores its trusted RemotePairing record on the Linux host that runs the wireless tunnel. The phone needs a reachable LAN or tailnet address after USB is removed.

## Pair from desktop Chrome or Edge

1. Configure `SIDEY_DEVICE_UDID`, `SIDEY_DEVICE_IP`, and `SIDEY_PAIRING_PORT` in `/etc/sidey/device.env`. Install the updated device-service package and its systemd socket and service files. Enable `sidey-pairing.socket`. The control plane reaches it over the existing `/run/sidey` mount.
2. Sign in to the HTTPS dashboard and select **Pair iPhone over USB**. Connect and unlock the phone, choose it in the browser’s USB picker, and approve **Trust** on the phone when prompted.
3. Wait for **Paired**. Sidey verifies the staged record directly over the configured private network before saving it. Then unplug the phone and start or restart `sidey-wireless-tunnel` if it has yet to come up. Check that the device appears online in the dashboard.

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
  /opt/sidey/venv-pmd3/bin/python3 /opt/sidey/current/scripts/pair-device.py
```

## Hardware qualification

Test with the target desktop OS and iPhone. After success, close the browser, disconnect USB or USB/IP, and verify an install after both the phone and the Sidey host restart. The browser and USB/IP paths have separate hardware requirements. [iLoader pairing research](../research/iloader-compatibility.md)

## Rebuild the browser dependency

From a checkout of webmuxd commit `02f25f70370385f261438f2e0cde903f4c22ad7f`, run esbuild 0.28.2 and copy the upstream license alongside the bundle:

```sh
esbuild src/MobileDevice.ts --bundle --format=esm --target=es2022 --minify --outfile=webmuxd.js
```
