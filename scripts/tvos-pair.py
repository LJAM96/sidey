#!/usr/bin/env python3
"""Pair an Apple TV with this host over the network.

Runs as root on the Sidey host and answers newline-delimited JSON requests on
a private Unix socket. The control plane calls it from the dashboard.

  {"op":"discover"}
  {"op":"start","address":"100.64.0.9"}      the TV shows a PIN
  {"op":"finish","session":"…","pin":"123456"}

Pairing takes two requests because the TV shows its PIN only after a host has
connected and asked to pair; the connection stays open while the user reads it.

A successful pairing is then used: Sidey opens a tunnel with it, which proves
installs will work and yields the UDID Apple needs for provisioning.
"""

import argparse
import asyncio
import json
import os
from pathlib import Path
import queue
import re
import socketserver
import subprocess
import sys
import threading
import uuid

sys.path.insert(0, str(Path(__file__).resolve().parent))
from pairing_ports import DEFAULT_PORT, find_service_port  # noqa: E402

DEFAULT_SOCKET = "/run/sidey/tvos-pairing.sock"
PIN_TIMEOUT = 180
STEP_TIMEOUT = 100

NOT_REACHABLE = (
    "No Apple TV is ready to pair at {address}. On the TV, open Settings → Remotes and Devices → "
    "Remote App and Devices and keep that screen open. Check the address too: the Sidey host must be able to reach it."
)


class PairingFailure(Exception):
    """An error that is safe to show in the dashboard."""


def record_name(address):
    """Name of the pairing record. The TV gives no identifier while pairing, so
    use the address: pairing the same TV again then replaces its record."""
    return "tvos-" + re.sub(r"[^0-9A-Za-z]+", "-", address).strip("-")


def tailscale_tvs(status):
    """Apple TVs that are online in `tailscale status --json` output."""
    return [
        {"name": peer.get("HostName") or "Apple TV", "addresses": peer.get("TailscaleIPs") or []}
        for peer in (status.get("Peer") or {}).values()
        if peer.get("OS") == "tvOS" and peer.get("Online") and peer.get("TailscaleIPs")
    ]


async def discover(_request):
    devices = []
    try:
        output = subprocess.run(
            ["tailscale", "status", "--json"], capture_output=True, timeout=5, check=True
        ).stdout
        devices += tailscale_tvs(json.loads(output))
    except (OSError, subprocess.SubprocessError, ValueError):
        pass  # Tailscale is optional; Bonjour covers a shared LAN.
    try:
        from pymobiledevice3.bonjour import browse_remotepairing_manual_pairing

        for answer in await asyncio.wait_for(browse_remotepairing_manual_pairing(), 6):
            addresses = [a.full_ip for a in answer.addresses if a.full_ip and ":" not in a.full_ip]
            if addresses:
                devices.append({"name": (answer.properties or {}).get("name") or "Apple TV", "addresses": addresses})
    except Exception as exc:  # a host may be unable to use mDNS at all
        print(f"Sidey tvOS pairing: Bonjour unavailable ({type(exc).__name__})", file=sys.stderr, flush=True)
    return {"devices": devices}


async def identify(name, address):
    """Use the new pairing to connect, and read what the TV is."""
    from pymobiledevice3.remote.common import TunnelProtocol
    from pymobiledevice3.remote.remote_service_discovery import RemoteServiceDiscoveryService
    from pymobiledevice3.remote.tunnel_service import RemotePairingTunnelService, start_tunnel_over_remotepairing

    port = await find_service_port(address, "allowsIncomingTunnelConnections", (DEFAULT_PORT,))
    if port is None:
        raise PairingFailure("The Apple TV is paired, but it does not accept connections for installing apps. Restart the TV and try again.")
    service = RemotePairingTunnelService(name, address, port, connect_timeout=15)
    try:
        await service.connect(autopair=False)
        async with start_tunnel_over_remotepairing(service, protocol=TunnelProtocol.TCP) as tunnel:
            rsd = RemoteServiceDiscoveryService((tunnel.address, tunnel.port))
            await rsd.connect()
            try:
                properties = rsd.peer_info.get("Properties", {})
                return {
                    "udid": rsd.udid,
                    "model": rsd.product_type,
                    "os_version": properties.get("OSVersion", ""),
                    "port": port,
                }
            finally:
                await rsd.close()
    finally:
        await service.close()


class Session(threading.Thread):
    """One pairing attempt, holding its connection open across two requests."""

    def __init__(self, address, port=None):
        super().__init__(daemon=True)
        self.id = uuid.uuid4().hex
        self.address = address
        self.port = port
        self.pins = queue.Queue()
        self.events = queue.Queue()

    def run(self):
        try:
            self.events.put(("paired", asyncio.run(asyncio.wait_for(self.pair(), PIN_TIMEOUT + STEP_TIMEOUT))))
        except PairingFailure as exc:
            self.events.put(("failed", str(exc)))
        except Exception as exc:
            print(f"Sidey tvOS pairing error: {type(exc).__name__}: {exc}", file=sys.stderr, flush=True)
            self.events.put(("failed", f"The Apple TV ended pairing ({type(exc).__name__}). Start again."))

    def ask_pin(self, _prompt=""):
        self.events.put(("pin", None))
        try:
            pin = self.pins.get(timeout=PIN_TIMEOUT)
        except queue.Empty:
            pin = None
        if pin is None:
            raise PairingFailure("No PIN was entered in time. Start again.")
        return pin

    def next_event(self):
        try:
            return self.events.get(timeout=STEP_TIMEOUT)
        except queue.Empty:
            raise PairingFailure("The Apple TV stopped responding. Start again.") from None

    async def pair(self):
        from pymobiledevice3.exceptions import PairingError
        from pymobiledevice3.remote import tunnel_service

        name = record_name(self.address)
        first = (self.port,) if self.port else ()
        port = await find_service_port(self.address, "allowsPairSetup", first)
        if port is None:
            raise PairingFailure(NOT_REACHABLE.format(address=self.address))

        # The library reads the PIN with input(). Give it ours; pairing runs in
        # one session at a time, and nothing else in this process uses input().
        tunnel_service.input = self.ask_pin
        service = tunnel_service.RemotePairingManualPairingService(name, self.address, port, connect_timeout=15)
        # Same steps as the library's connect(autopair=True), which reports
        # success by raising. The library version is pinned by requirements.lock.
        try:
            await service.open_stream()
            await service._attempt_pair_verify()
            tv_name = service.handshake_info.get("peerDeviceInfo", {}).get("name") or "Apple TV"
            if not await service._validate_pairing():
                await service._pair()
        except PairingError as exc:
            print(f"Sidey tvOS pairing refused: {exc}", file=sys.stderr, flush=True)
            raise PairingFailure("The Apple TV did not accept the PIN. Start again to get a new one.") from exc
        finally:
            await service.close()
        try:
            details = await identify(name, self.address)
        except PairingFailure:
            raise
        except Exception as exc:
            print(f"Sidey tvOS tunnel error: {type(exc).__name__}: {exc}", file=sys.stderr, flush=True)
            raise PairingFailure(
                "The Apple TV accepted the PIN, but Sidey could not open a connection for installing apps. "
                "Keep the TV on and start again; it may not ask for a PIN."
            ) from exc
        return {"name": tv_name, "address": self.address, "identifier": name, **details}


_lock = threading.Lock()
_session = None


def begin(session):
    """Make this the only session, ending one that is still waiting."""
    global _session
    with _lock:
        previous, _session = _session, session
        if previous is not None and previous.is_alive():
            previous.pins.put(None)
            previous.join(timeout=10)
        session.start()


def outcome(session):
    kind, value = session.next_event()
    if kind == "failed":
        raise PairingFailure(value)
    if kind == "pin":
        return {"session": session.id, "needs_pin": True}
    return {"needs_pin": False, "device": value}


def start(request):
    address = str(request.get("address") or "").strip()
    if not address:
        raise PairingFailure("Enter the Apple TV address.")
    port = request.get("port") or None
    if port is not None and not (isinstance(port, int) and 1 <= port <= 65535):
        raise PairingFailure("Invalid port.")
    session = Session(address, port)
    begin(session)
    return outcome(session)


def finish(request):
    pin = str(request.get("pin") or "").strip()
    if len(pin) != 6 or not pin.isdigit():
        raise PairingFailure("Enter the 6-digit PIN shown on the Apple TV.")
    session = _session
    if session is None or session.id != request.get("session") or not session.is_alive():
        raise PairingFailure("This pairing has ended. Start again to get a new PIN.")
    session.pins.put(pin)
    return outcome(session)


def handle(request):
    if not isinstance(request, dict):
        raise PairingFailure("Invalid request.")
    op = request.get("op")
    if op == "ping":
        return {}
    if op == "discover":
        return asyncio.run(discover(request))
    if op == "start":
        return start(request)
    if op == "finish":
        return finish(request)
    raise PairingFailure(f"Unknown operation: {op}")


class Handler(socketserver.StreamRequestHandler):
    def handle(self):
        try:
            line = self.rfile.readline(1024 * 128)
            if not line:
                return
            response = {"ok": True, **handle(json.loads(line))}
        except PairingFailure as exc:
            response = {"ok": False, "error": str(exc)}
        except json.JSONDecodeError:
            response = {"ok": False, "error": "Invalid JSON request."}
        except Exception as exc:
            print(f"Sidey tvOS pairing error: {type(exc).__name__}: {exc}", file=sys.stderr, flush=True)
            response = {"ok": False, "error": f"Pairing failed: {type(exc).__name__}"}
        self.wfile.write((json.dumps(response) + "\n").encode())


class Server(socketserver.ThreadingUnixStreamServer):
    daemon_threads = True
    allow_reuse_address = True


def main():
    parser = argparse.ArgumentParser(description=__doc__)
    parser.add_argument("--socket", default=os.environ.get("SIDEY_TVOS_PAIRING_SOCKET", DEFAULT_SOCKET))
    args = parser.parse_args()
    path = Path(args.socket)
    path.parent.mkdir(parents=True, exist_ok=True)
    path.unlink(missing_ok=True)
    os.chmod(path.parent, 0o770)
    server = Server(str(path), Handler)
    os.chmod(path, 0o660)
    print(f"Sidey tvOS pairing listening on {path}", file=sys.stderr, flush=True)
    try:
        server.serve_forever()
    except KeyboardInterrupt:
        pass
    finally:
        server.server_close()
        path.unlink(missing_ok=True)


if __name__ == "__main__":
    main()
