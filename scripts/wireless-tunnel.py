#!/usr/bin/env python3
"""Open an RSD tunnel to a paired iPhone over the network (no USB).

Uses Apple's CoreDevice tunnel when the lockdown Wi-Fi service is reachable.
On a tailnet-only topology the phone's lockdown listener may only accept
connections from its own Wi-Fi interface, so the script falls back to the
RemotePairing daemon. That daemon chooses a new port at boot; the script
remembers the last working port and discovers a new one when necessary.

The pairing record is created once over USB by `pair-device.py` (or
`pymobiledevice3 lockdown remotepairing --pair`).

Usage:
  wireless-tunnel.py --udid <UDID> --address <TAILNET_IP> [--port <PORT>]

Prints "HOST PORT" once the tunnel is up (and writes it to --endpoint-file),
then keeps the tunnel alive.
"""

import argparse
import asyncio
import os
from pathlib import Path
import sys

from pymobiledevice3.lockdown import create_using_tcp
from pymobiledevice3.pair_records import create_pairing_records_cache_folder
from pymobiledevice3.remote.common import TunnelProtocol
from pymobiledevice3.remote.tunnel_service import (
    CoreDeviceTunnelProxy,
    RemotePairingTunnelService,
    start_tunnel,
)

from pairing_ports import (
    cached_port,
    candidate_ports,
    mark_scan,
    mdns_ports,
    reachable,
    save_port,
    scan_allowed,
    scan_open_ports,
)

CONNECT_TIMEOUT = 10


class TunnelEnded(Exception):
    """The tunnel was established and then closed; do not try another path."""


async def main():
    parser = argparse.ArgumentParser(description=__doc__)
    parser.add_argument("--udid", required=True)
    parser.add_argument("--address", required=True, help="device address reachable from this host (tailnet IP)")
    parser.add_argument(
        "--port",
        type=int,
        default=None,
        help="last known RemotePairing port; reads SIDEY_PAIRING_PORT when omitted and discovers a new port if needed",
    )
    parser.add_argument(
        "--endpoint-file",
        default="/run/sidey/rsd-endpoint",
        help="file to write 'HOST PORT' into once the tunnel is up",
    )
    args = parser.parse_args()

    configured = args.port
    if configured is None:
        raw = os.environ.get("SIDEY_PAIRING_PORT", "").strip()
        configured = int(raw) if raw.isdigit() else None

    tried = set()

    async def try_remote_pairing(ports):
        for port in ports:
            if port in tried:
                continue
            tried.add(port)
            service = RemotePairingTunnelService(args.udid, args.address, port, connect_timeout=CONNECT_TIMEOUT)
            try:
                await asyncio.wait_for(service.connect(autopair=False), timeout=CONNECT_TIMEOUT + 5)
                save_port(port)
                print(f"RemotePairing connected on {args.address}:{port}", flush=True)
                async with start_tunnel(service, protocol=TunnelProtocol.TCP) as tunnel_result:
                    await publish_endpoint(tunnel_result, args.endpoint_file)
            except TunnelEnded:
                raise
            except Exception as exc:
                print(
                    f"RemotePairing on {args.address}:{port} unavailable "
                    f"({type(exc).__name__}: {exc})",
                    flush=True,
                )
            finally:
                await service.close()

    # A cached port means this host has used RemotePairing successfully
    # before. Try it first; it is the only path that works on some tailnets.
    if cached_port() is not None:
        await try_remote_pairing(candidate_ports(configured))

    await try_core_device(args.address, args.udid, args.endpoint_file)

    await try_remote_pairing(candidate_ports(configured))

    discovered = [port for port in await mdns_ports() if port not in tried]
    if discovered:
        print(f"Bonjour advertised RemotePairing on {discovered}", flush=True)
        await try_remote_pairing(discovered)

    if await reachable(args.address, ports=tried) and scan_allowed():
        mark_scan()
        print(
            f"RemotePairing port changed; scanning {args.address} for the daemon. "
            "This runs once after a phone reboot or network change.",
            flush=True,
        )
        open_ports = await scan_open_ports(args.address, exclude=tried)
        if open_ports:
            print(f"Open candidate ports: {open_ports}", flush=True)
            await try_remote_pairing(open_ports)

    raise RuntimeError(
        f"no RemotePairing service answered at {args.address}; tried TCP ports {sorted(tried)}. "
        "Check that the iPhone is unlocked and on the tailnet."
    )


async def try_core_device(address, udid, endpoint_file):
    """Serve the CoreDevice tunnel over lockdown, or return if it is unavailable."""
    try:
        async with await create_using_tcp(
            address,
            identifier=udid,
            autopair=False,
            pairing_records_cache_folder=create_pairing_records_cache_folder(),
        ) as lockdown:
            proxy = await CoreDeviceTunnelProxy.create(lockdown)
            try:
                async with proxy.start_tcp_tunnel() as tunnel_result:
                    await publish_endpoint(tunnel_result, endpoint_file)
            finally:
                await proxy.close()
    except TunnelEnded:
        raise
    except Exception as exc:
        print(
            f"CoreDevice tunnel over lockdown unavailable ({type(exc).__name__}: {exc}); "
            "trying RemotePairing",
            flush=True,
        )


async def publish_endpoint(tunnel_result, endpoint_file_path):
    endpoint = f"{tunnel_result.address} {tunnel_result.port}"
    print(endpoint, flush=True)
    endpoint_file = Path(endpoint_file_path)
    endpoint_file.parent.mkdir(parents=True, exist_ok=True)
    temporary = endpoint_file.with_suffix(".tmp")
    temporary.write_text(endpoint + "\n")
    temporary.replace(endpoint_file)
    try:
        await tunnel_result.client.wait_closed()
    finally:
        endpoint_file.unlink(missing_ok=True)
    raise TunnelEnded("the established tunnel closed")


if __name__ == "__main__":
    try:
        asyncio.run(main())
    except TunnelEnded as exc:
        print(f"Sidey wireless tunnel closed: {exc}", file=sys.stderr)
        sys.exit(1)
    except Exception as exc:
        print(f"Sidey wireless tunnel failed: {type(exc).__name__}: {exc}", file=sys.stderr)
        sys.exit(1)
