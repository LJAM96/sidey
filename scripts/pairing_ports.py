#!/usr/bin/env python3
"""Resolve the iPhone RemotePairing port and remember the last working one.

iOS chooses the RemotePairing port at boot. It advertises the port over
Bonjour, but Bonjour does not cross a tailnet and a host may not be able to
bind the mDNS port at all. Keep the last working port, try the configured
port, and, when the device is reachable but the known ports are stale, scan
the private TCP range for the daemon.

The scan is deliberately last-resort: it only runs after the known ports
fail, only against the configured device address, and at most once per
``SCAN_INTERVAL`` seconds.
"""

from __future__ import annotations

import asyncio
import os
from pathlib import Path
import time

DEFAULT_PORT = 49152
LOCKDOWN_PORT = 62078
PORT_RANGE = range(49152, 65536)

CACHE_FILE = Path(os.environ.get("SIDEY_PAIRING_PORT_FILE", "/var/lib/sidey/pairing-port"))
SCAN_STAMP_FILE = Path(os.environ.get("SIDEY_PAIRING_SCAN_STAMP", "/var/lib/sidey/pairing-port-scan"))
SCAN_INTERVAL = 10 * 60
SCAN_CONCURRENCY = 192
SCAN_TIMEOUT = 0.4
MDNS_TIMEOUT = 2.0


def _valid_port(port):
    return isinstance(port, int) and 1 <= port <= 65535


def cached_port():
    """Return the last port that completed a RemotePairing handshake."""
    try:
        value = CACHE_FILE.read_text(encoding="utf-8").strip().split()[0]
        port = int(value)
    except (OSError, ValueError, IndexError):
        return None
    return port if _valid_port(port) else None


def save_port(port):
    """Persist a port that is known to work. Failures are non-fatal."""
    if not _valid_port(port):
        return
    try:
        CACHE_FILE.parent.mkdir(parents=True, exist_ok=True)
        temporary = CACHE_FILE.with_name(f".{CACHE_FILE.name}.{os.getpid()}.tmp")
        temporary.write_text(f"{port}\n", encoding="utf-8")
        os.replace(temporary, CACHE_FILE)
    except OSError:
        pass


def candidate_ports(configured=None):
    """Ordered ports to try before discovery: cached, configured, fallback."""
    if isinstance(configured, str):
        configured = configured.strip() or None
    try:
        configured = int(configured) if configured is not None else None
    except (TypeError, ValueError):
        configured = None
    ports = []
    for port in (cached_port(), configured, DEFAULT_PORT):
        if _valid_port(port) and port not in ports:
            ports.append(port)
    return ports


async def _connect(address, port, timeout):
    try:
        _reader, writer = await asyncio.wait_for(asyncio.open_connection(address, port), timeout)
    except asyncio.TimeoutError:
        return False, "timeout"
    except ConnectionRefusedError:
        return False, "refused"
    except OSError:
        return False, "error"
    writer.close()
    try:
        await writer.wait_closed()
    except OSError:
        pass
    return True, "open"


async def reachable(address, ports=(), timeout=1.5):
    """Best-effort check that the device is up before starting a port scan.

    A refused or reset connection still proves the host is reachable. A
    timeout is treated as offline so an absent phone is not scanned every
    time the service restarts.
    """
    for port in (LOCKDOWN_PORT, *ports):
        _, state = await _connect(address, port, timeout)
        if state != "timeout":
            return True
    return False


async def mdns_ports(timeout=MDNS_TIMEOUT):
    """Ports advertised through Bonjour, when the host can browse mDNS."""
    try:
        from pymobiledevice3.bonjour import browse_remotepairing
    except Exception:
        return []
    try:
        answers = await asyncio.wait_for(browse_remotepairing(timeout=timeout), timeout + 2)
    except Exception:
        # The mDNS port may already be owned by another service. The scan
        # below covers that case.
        return []
    ports = []
    for answer in answers:
        port = getattr(answer, "port", None)
        if _valid_port(port) and port not in ports:
            ports.append(port)
    return ports


def scan_allowed():
    try:
        last = float(SCAN_STAMP_FILE.read_text(encoding="utf-8").strip())
    except (OSError, ValueError):
        return True
    return time.time() - last >= SCAN_INTERVAL


def mark_scan():
    try:
        SCAN_STAMP_FILE.parent.mkdir(parents=True, exist_ok=True)
        SCAN_STAMP_FILE.write_text(f"{time.time():.0f}\n", encoding="utf-8")
    except OSError:
        pass


async def scan_open_ports(
    address,
    *,
    ports=PORT_RANGE,
    exclude=(),
    concurrency=SCAN_CONCURRENCY,
    timeout=SCAN_TIMEOUT,
):
    """Return TCP ports in ``ports`` that accept a connection.

    The lockdown port is excluded: it is always open on a reachable phone and
    does not speak RemotePairing. Connections are closed immediately.
    """
    blocked = set(exclude)
    blocked.add(LOCKDOWN_PORT)
    semaphore = asyncio.Semaphore(concurrency)
    found = []

    async def probe(port):
        if port in blocked:
            return
        async with semaphore:
            is_open, _ = await _connect(address, port, timeout)
        if is_open:
            found.append(port)

    values = list(ports)
    for start in range(0, len(values), 512):
        await asyncio.gather(*(probe(port) for port in values[start:start + 512]))
    return sorted(found)


async def _offers(address, port, option, timeout):
    """Whether a port speaks RemotePairing and offers ``option``.

    The handshake only asks the device to describe itself; it neither starts
    pairing nor shows anything on its screen.
    """
    from pymobiledevice3.remote.tunnel_service import RemotePairingManualPairingService

    service = RemotePairingManualPairingService("probe", address, port, connect_timeout=timeout)
    try:
        await service.open_stream()
        await asyncio.wait_for(service._attempt_pair_verify(), timeout)
        return bool((service.handshake_info or {}).get("deviceOptions", {}).get(option))
    except Exception:
        return False
    finally:
        await service.close()


async def find_service_port(address, option, first=(), timeout=8):
    """Find the port offering ``allowsPairSetup`` or ``allowsIncomingTunnelConnections``.

    An Apple TV uses a different port for each, chosen by the TV, so neither
    can be assumed. Returns None when no port offers it.
    """
    first = [port for port in dict.fromkeys(first) if _valid_port(port)]
    for port in first:
        if await _offers(address, port, option, timeout):
            return port
    if not await reachable(address, ports=(DEFAULT_PORT,), timeout=5):
        return None
    # An Apple TV answers only a few hundred closed ports a second and drops the
    # rest, but always answers open ones. So a short wait finds the port in
    # seconds; the slow pass is for poor connections.
    checked = set(first)
    for wait, concurrency in ((0.4, 512), (1.0, SCAN_CONCURRENCY)):
        ports = await scan_open_ports(address, exclude=checked, timeout=wait, concurrency=concurrency)
        checked.update(ports)

        async def offered(port):
            return port if await _offers(address, port, option, timeout) else None

        # Other services never answer the handshake, so ask all ports at once.
        probes = [asyncio.create_task(offered(port)) for port in ports]
        try:
            for probe in asyncio.as_completed(probes):
                port = await probe
                if port is not None:
                    return port
        finally:
            for probe in probes:
                probe.cancel()
            await asyncio.gather(*probes, return_exceptions=True)
    return None
