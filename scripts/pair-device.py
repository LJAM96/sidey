#!/usr/bin/env python3
"""Pair the configured iPhone through a browser USB session or local usbmuxd."""
import argparse
import asyncio
from contextlib import contextmanager
import fcntl
import ipaddress
import os
import plistlib
from pathlib import Path
import re
import shutil
import socket
import struct
import sys
import tempfile

from pymobiledevice3.exceptions import RemotePairingCompletedError
from pymobiledevice3.lockdown import LockdownClient, create_using_usbmux
from pymobiledevice3.pair_records import create_pairing_records_cache_folder, get_remote_pairing_record_filename
from pymobiledevice3.remote.tunnel_service import RemotePairingLockdownService, RemotePairingTunnelService
from pymobiledevice3.service_connection import ServiceConnection

MAX_DATA = 64 * 1024
MAX_CHANNELS = 8
LOCKDOWN_PORT = 62078


class PairingError(Exception):
    """An operational error suitable for the pairing screen."""


class Channel:
    def __init__(self, sock):
        self.sock = sock
        self.ready = asyncio.get_running_loop().create_future()


class BrowserTransport:
    def __init__(self, reader, writer):
        self.reader = reader
        self.writer = writer
        self.channels = {}
        self.next_id = 1
        self.pumps = set()

    async def send(self, kind, channel=0, data=b""):
        frame = kind + bytes([channel]) + data
        self.writer.write(struct.pack(">I", len(frame)) + frame)
        await self.writer.drain()

    async def receive(self):
        loop = asyncio.get_running_loop()
        while True:
            size = struct.unpack(">I", await self.reader.readexactly(4))[0]
            if not 2 <= size <= MAX_DATA + 2:
                raise PairingError("The browser sent an invalid USB frame.")
            kind, channel = await self.reader.readexactly(2)
            data = await self.reader.readexactly(size - 2)
            target = self.channels.get(channel)
            if target is None:
                continue
            if kind == ord("A") and not data and not target.ready.done():
                target.ready.set_result(True)
            elif kind == ord("C") and not data:
                if not target.ready.done():
                    target.ready.set_result(False)
                self.close_channel(channel)
            elif kind == ord("D") and target.ready.done() and target.ready.result():
                try:
                    await loop.sock_sendall(target.sock, data)
                except OSError:
                    self.close_channel(channel)
            else:
                raise PairingError("The browser sent an invalid USB channel message.")

    def close_channel(self, channel):
        target = self.channels.pop(channel, None)
        if target:
            target.sock.close()

    async def open(self, port, ssl_context=None, strip_ssl=False):
        if len(self.channels) >= MAX_CHANNELS or self.next_id > 255:
            raise PairingError("The device opened too many pairing connections.")
        channel = self.next_id
        self.next_id += 1
        client, relay = socket.socketpair()
        relay.setblocking(False)
        target = self.channels[channel] = Channel(relay)
        try:
            await self.send(b"O", channel, struct.pack(">H", port))
            if not await asyncio.wait_for(target.ready, timeout=15):
                raise PairingError("The iPhone refused a pairing connection.")
            pump = asyncio.create_task(self.pump(channel, relay))
            self.pumps.add(pump)
            pump.add_done_callback(self.pumps.discard)
        except BaseException:
            client.close()
            self.close_channel(channel)
            raise
        return await ServiceConnection.from_socket(client, ssl_context=ssl_context, strip_ssl=strip_ssl)

    async def pump(self, channel, relay):
        loop = asyncio.get_running_loop()
        try:
            while data := await loop.sock_recv(relay, MAX_DATA):
                await self.send(b"D", channel, data)
        except OSError:
            pass
        finally:
            if channel in self.channels:
                self.close_channel(channel)
                try:
                    await self.send(b"C", channel)
                except OSError:
                    pass

    async def close(self):
        # Cancel readers before closing their sockets so the event loop can wake them.
        pumps = list(self.pumps)
        for task in pumps:
            task.cancel()
        for target in self.channels.values():
            target.sock.close()
        self.channels.clear()
        await asyncio.gather(*pumps, return_exceptions=True)


class BrowserLockdown(LockdownClient):
    def __init__(self, *args, browser, **kwargs):
        super().__init__(*args, **kwargs)
        self.browser = browser

    async def create_service_connection(self, port, ssl_context=None, strip_ssl=False):
        return await self.browser.open(port, ssl_context, strip_ssl)

    async def fetch_pair_record(self):
        path = self.pairing_records_cache_folder / f"{self.identifier}.plist"
        if path.is_file():
            self.pair_record = plistlib.loads(path.read_bytes())


class StagedRecord:
    @property
    def pair_record_path(self):
        return self.staged_record


class USBRemotePairing(StagedRecord, RemotePairingLockdownService):
    pass


class WirelessRemotePairing(StagedRecord, RemotePairingTunnelService):
    pass


def target():
    udid = os.environ.get("SIDEY_DEVICE_UDID", "")
    if not re.fullmatch(r"[0-9a-fA-F]{8}-[0-9a-fA-F]{16}|[0-9a-fA-F]{40}", udid):
        raise PairingError("Set SIDEY_DEVICE_UDID in the host configuration.")
    try:
        address = ipaddress.ip_address(os.environ.get("SIDEY_DEVICE_IP", ""))
        port = int(os.environ.get("SIDEY_PAIRING_PORT", "49152"))
        if address.is_unspecified or address.is_multicast or address.is_loopback or not 1 <= port <= 65535:
            raise ValueError()
    except ValueError as exc:
        raise PairingError("Set the iPhone’s reachable IP address and pairing port in the host configuration.") from exc
    return udid, str(address), port


async def create_lockdown(udid, working_dir, browser):
    if browser:
        service = await browser.open(LOCKDOWN_PORT)
        try:
            return await BrowserLockdown.create(
                service, identifier=udid, label="Sidey", autopair=False,
                pairing_records_cache_folder=working_dir, browser=browser,
            )
        except BaseException:
            await service.close()
            raise
    return await create_using_usbmux(
        serial=udid, connection_type="USB", label="Sidey", autopair=False,
        pairing_records_cache_folder=working_dir,
    )


@contextmanager
def exclusive_pairing(vault):
    with (vault / ".sidey-pairing.lock").open("ab") as lock:
        try:
            fcntl.flock(lock, fcntl.LOCK_EX | fcntl.LOCK_NB)
        except BlockingIOError as exc:
            raise PairingError("Another pairing session is already active.") from exc
        yield


async def pair_device(report, browser=None):
    udid, address, port = target()
    vault = create_pairing_records_cache_folder()
    destination = vault / f"{get_remote_pairing_record_filename(udid)}.plist"
    lockdown_destination = vault / f"{udid}.plist"
    with exclusive_pairing(vault), tempfile.TemporaryDirectory(prefix=".sidey-pair-", dir=vault) as temp:
        working_dir = Path(temp)
        staged = working_dir / "remote.plist"
        staged_lockdown = working_dir / lockdown_destination.name
        if lockdown_destination.is_file():
            shutil.copyfile(lockdown_destination, staged_lockdown)
        if destination.is_file():
            shutil.copyfile(destination, staged)

        await report("Checking the connected iPhone…")
        async with await create_lockdown(udid, working_dir, browser) as lockdown:
            if not lockdown.udid or lockdown.udid.casefold() != udid.casefold():
                raise PairingError("The connected iPhone does not match the device configured on the host.")
            if not await lockdown.validate_pairing():
                await report("Unlock the iPhone, tap Trust, and enter its passcode.")
                await lockdown.pair(timeout=80)
                if not await lockdown.validate_pairing():
                    raise PairingError("The iPhone did not establish a trusted session.")
            await lockdown.set_enable_wifi_connections(True)

            await report("Creating the wireless pairing record…")
            remote = await USBRemotePairing.create(lockdown)
            remote.staged_record = staged
            try:
                try:
                    await remote.connect(autopair=True)
                except RemotePairingCompletedError:
                    pass  # The device closes this connection after pairing.
            finally:
                await remote.close()
            if not staged.is_file():
                raise PairingError("The iPhone did not return a wireless pairing record.")

        await report("Checking the pairing record over the private network…")
        wireless = WirelessRemotePairing(udid, address, port, connect_timeout=10)
        wireless.staged_record = staged
        try:
            await asyncio.wait_for(wireless.connect(autopair=False), timeout=20)
        except (OSError, TimeoutError) as exc:
            raise PairingError("The host could not verify pairing over Wi-Fi. Check the configured address and private network.") from exc
        finally:
            await wireless.close()

        staged.chmod(0o600)
        os.replace(staged, destination)
        if staged_lockdown.is_file():
            staged_lockdown.chmod(0o600)
            os.replace(staged_lockdown, lockdown_destination)


async def relay_session():
    sock = socket.socket(fileno=os.dup(sys.stdin.fileno()))
    reader, writer = await asyncio.open_connection(sock=sock)
    browser = BrowserTransport(reader, writer)

    async def report(message):
        await browser.send(b"S", data=message.encode())

    receiving = asyncio.create_task(browser.receive())
    pairing = asyncio.create_task(asyncio.wait_for(pair_device(report, browser), timeout=165))
    try:
        await asyncio.wait((receiving, pairing), return_when=asyncio.FIRST_COMPLETED)
        if receiving.done():
            receiving.result()
        if pairing.done():
            pairing.result()
            await browser.send(b"F", data="Paired. The Linux host verified the record over Wi-Fi.".encode())
    except asyncio.IncompleteReadError:
        pass  # Browser closed the session.
    except PairingError as exc:
        await browser.send(b"E", data=str(exc).encode())
    except Exception as exc:
        print(f"Sidey pairing failed: {type(exc).__name__}", file=sys.stderr)
        await browser.send(b"E", data=b"Pairing failed. Unlock the iPhone, check its private network, and try again.")
    finally:
        receiving.cancel()
        pairing.cancel()
        await asyncio.gather(receiving, pairing, return_exceptions=True)
        await browser.close()
        writer.close()
        try:
            await writer.wait_closed()
        except OSError:
            pass


async def native_session():
    async def report(message):
        print(message, flush=True)

    try:
        await asyncio.wait_for(pair_device(report), timeout=165)
    except PairingError as exc:
        sys.exit(str(exc))
    except Exception as exc:
        sys.exit(f"Pairing failed ({type(exc).__name__}). Check USB, unlock the iPhone, and check its private network.")
    print("Paired. The Linux host verified the record over Wi-Fi.")


if __name__ == "__main__":
    parser = argparse.ArgumentParser(description=__doc__)
    parser.add_argument("--browser", action="store_true", help="serve a systemd-activated browser pairing session")
    args = parser.parse_args()
    os.umask(0o077)
    asyncio.run(relay_session() if args.browser else native_session())
