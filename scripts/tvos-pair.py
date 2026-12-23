#!/usr/bin/env python3
"""Host-side Apple TV RemotePairing PIN pairing service.

Runs as root on the Sidey host and answers newline-delimited JSON requests on
a private Unix socket. The control plane calls it from the dashboard.

Requests:
  {"op":"discover"}
  {"op":"pair","address":"192.168.1.12","port":49152,"pin":"123456","identifier":""}

Discovery uses Bonjour and only works when this host shares a LAN with the
Apple TV. Manual pairing needs only the TV's address and the PIN shown in
Settings -> Remotes and Devices -> Remote App and Devices; the RemotePairing
identifier is learned from the device handshake. The resulting pair record is
stored with the other pymobiledevice3 pairing records on this host.
"""

import argparse
import asyncio
import builtins
from datetime import datetime, timezone
import json
import os
from pathlib import Path
import socketserver
import sys

from pymobiledevice3.pair_records import get_remote_pairing_record_filename

DEFAULT_SOCKET = "/run/sidey/tvos-pairing.sock"
DEFAULT_PORT = 49152
DISCOVERY_TIMEOUT = 6.0
PAIR_TIMEOUT = 90.0


class PairingFailure(Exception):
    """An error that is safe to show in the dashboard."""


def record_path(identifier):
    from pymobiledevice3.pair_records import create_pairing_records_cache_folder

    return create_pairing_records_cache_folder() / f"{get_remote_pairing_record_filename(identifier)}.plist"


async def discover(request):
    try:
        from pymobiledevice3.bonjour import browse_remotepairing_manual_pairing
    except ImportError as exc:
        raise PairingFailure("Bonjour discovery is unavailable on this host; enter the Apple TV address manually.") from exc
    try:
        answers = await asyncio.wait_for(
            browse_remotepairing_manual_pairing(), timeout=request.get("timeout", DISCOVERY_TIMEOUT)
        )
    except OSError as exc:
        raise PairingFailure(
            f"mDNS is unavailable on this host ({exc}). Enter the Apple TV address and port manually."
        ) from exc
    except asyncio.TimeoutError as exc:
        raise PairingFailure("No Apple TV answered the Bonjour browse. Enter its address and port manually.") from exc

    devices = {}
    for answer in answers:
        properties = answer.properties or {}
        identifier = properties.get("identifier", "")
        name = properties.get("name", "") or answer.host or identifier
        device = devices.setdefault(
            identifier,
            {"name": name, "identifier": identifier, "port": answer.port, "addresses": []},
        )
        for address in answer.addresses:
            value = address.full_ip
            if value and value not in device["addresses"]:
                device["addresses"].append(value)
    return {"devices": list(devices.values())}


async def pair(request):
    address = str(request.get("address", "")).strip()
    if not address:
        raise PairingFailure("Enter the Apple TV address.")
    try:
        port = int(request.get("port", DEFAULT_PORT))
    except (TypeError, ValueError) as exc:
        raise PairingFailure("Invalid RemotePairing port.") from exc
    if not 1 <= port <= 65535:
        raise PairingFailure("Invalid RemotePairing port.")
    pin = str(request.get("pin", "")).strip()
    if len(pin) != 6 or not pin.isdigit():
        raise PairingFailure("Enter the 6-digit PIN shown on the Apple TV.")

    try:
        from pymobiledevice3.exceptions import RemotePairingCompletedError
        from pymobiledevice3.remote.tunnel_service import RemotePairingManualPairingService
    except ImportError as exc:
        raise PairingFailure("Manual pairing is not available in the installed pymobiledevice3 version.") from exc

    class DashboardManualPairingService(RemotePairingManualPairingService):
        """Use the identifier learned from the handshake for the pair record."""

        @property
        def remote_identifier(self):
            if self.handshake_info:
                return self.handshake_info["peerDeviceInfo"]["identifier"]
            return self._remote_identifier

    service = DashboardManualPairingService(str(request.get("identifier") or "sidey-tvos"), address, port)
    original_input = builtins.input

    def pinned_input(prompt=""):
        # pmd3 asks for the PIN with input("Enter PIN: ") when the device model
        # is tvOS/visionOS. Supply the dashboard value without blocking.
        if "pin" in str(prompt).lower():
            return pin
        raise PairingFailure("The device asked for unexpected input during pairing.")

    builtins.input = pinned_input
    try:
        await service.open_stream()
        async with service:
            try:
                await asyncio.wait_for(service.connect(autopair=True), timeout=PAIR_TIMEOUT)
            except RemotePairingCompletedError:
                # The device closes the connection after saving the record.
                pass
    except PairingFailure:
        raise
    except Exception as exc:
        raise PairingFailure(f"Pairing failed: {type(exc).__name__}: {exc}") from exc
    finally:
        builtins.input = original_input
        await service.close()

    identifier = service.remote_identifier or str(request.get("identifier") or "")
    path = record_path(identifier)
    if not path.is_file():
        raise PairingFailure("The Apple TV accepted pairing but no pairing record was saved on this host.")
    return {
        "identifier": identifier,
        "record": str(path),
        "name": str(request.get("name") or ""),
        "paired_at": datetime.now(timezone.utc).isoformat(),
    }


async def handle(request):
    if not isinstance(request, dict):
        raise PairingFailure("Invalid request.")
    op = request.get("op")
    if op == "ping":
        return {"ok": True}
    if op == "discover":
        return await discover(request)
    if op == "pair":
        result = await pair(request)
        return {"ok": True, **result}
    raise PairingFailure(f"Unknown operation: {op}")


class Handler(socketserver.StreamRequestHandler):
    def handle(self):
        try:
            line = self.rfile.readline(1024 * 128)
            if not line:
                return
            request = json.loads(line)
            response = asyncio.run(handle(request))
        except PairingFailure as exc:
            response = {"ok": False, "error": str(exc)}
        except json.JSONDecodeError:
            response = {"ok": False, "error": "Invalid JSON request."}
        except Exception as exc:
            print(f"Sidey tvOS pairing error: {type(exc).__name__}: {exc}", file=sys.stderr, flush=True)
            response = {"ok": False, "error": f"Pairing failed: {type(exc).__name__}: {exc}"}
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
