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
import subprocess
import sys
import tempfile

from pymobiledevice3.exceptions import RemotePairingCompletedError, SessionActiveError
from pymobiledevice3.lockdown import LockdownClient, create_using_tcp, create_using_usbmux
from pymobiledevice3.pair_records import create_pairing_records_cache_folder, get_remote_pairing_record_filename
from pymobiledevice3.remote.tunnel_service import CoreDeviceTunnelProxy, RemotePairingLockdownService, RemotePairingTunnelService
from pymobiledevice3.service_connection import ServiceConnection

from pairing_ports import candidate_ports, save_port

MAX_DATA = 64 * 1024
MAX_CHANNELS = 8
LOCKDOWN_PORT = 62078
PAIRING_MARKER = Path(os.environ.get("SIDEY_PAIRING_MARKER", "/run/sidey/pairing-active"))
TUNNEL_SERVICE = os.environ.get("SIDEY_TUNNEL_SERVICE", "").strip()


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
        raw_port = os.environ.get("SIDEY_PAIRING_PORT", "").strip()
        port = int(raw_port) if raw_port else None
        if (
            address.is_unspecified
            or address.is_multicast
            or address.is_loopback
            or (port is not None and not 1 <= port <= 65535)
        ):
            raise ValueError()
    except ValueError as exc:
        raise PairingError("Set the iPhone’s reachable IP address in the host configuration.") from exc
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


def set_pairing_marker(active):
    """Tell the tunnel unit that a USB pairing session owns the device."""
    try:
        if active:
            PAIRING_MARKER.parent.mkdir(parents=True, exist_ok=True)
            PAIRING_MARKER.write_text(f"{os.getpid()}\n", encoding="utf-8")
        else:
            PAIRING_MARKER.unlink(missing_ok=True)
    except OSError:
        pass


def control_tunnel(action):
    """Stop or start the configured wireless tunnel around a pairing session."""
    if not TUNNEL_SERVICE or os.geteuid() != 0:
        return
    try:
        subprocess.run(
            ["systemctl", action, TUNNEL_SERVICE],
            check=False,
            timeout=30,
            stdout=subprocess.DEVNULL,
            stderr=subprocess.DEVNULL,
        )
    except (OSError, subprocess.SubprocessError) as exc:
        print(f"Sidey could not {action} {TUNNEL_SERVICE}: {exc}", file=sys.stderr)


async def pair_device(report, browser=None):
    udid, address, port = target()
    print("Sidey pairing: pausing the wireless tunnel", file=sys.stderr, flush=True)
    set_pairing_marker(True)
    control_tunnel("stop")
    try:
        verified = await _pair_device(udid, address, port, report, browser)
        print("Sidey pairing: USB flow finished", file=sys.stderr, flush=True)
        return verified
    finally:
        # Remove the marker before starting the tunnel: the unit refuses to
        # start while it exists.
        print("Sidey pairing: resuming the wireless tunnel", file=sys.stderr, flush=True)
        set_pairing_marker(False)
        control_tunnel("start")


async def _pair_device(udid, address, port, report, browser):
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

        remote_record_ready = False
        await report("Checking the connected iPhone over USB…")
        async with await create_lockdown(udid, working_dir, browser) as lockdown:
            if not lockdown.udid or lockdown.udid.casefold() != udid.casefold():
                raise PairingError("The connected iPhone does not match the device configured on the host.")
            # create_lockdown() has already validated the staged record through
            # _handle_autopair(), which starts a lockdown session. Calling
            # validate_pairing() again here would send a second StartSession with
            # the same HostID, and the iPhone replies "SessionActive".
            if not lockdown.paired:
                await report("Unlock the iPhone, tap Trust, and enter its passcode.")
                await lockdown.pair(timeout=80)
                if not await lockdown.validate_pairing():
                    raise PairingError("The iPhone did not establish a trusted session.")
            try:
                await lockdown.set_enable_wifi_connections(True)
            except Exception as exc:
                print(f"Sidey Wi-Fi pairing enable failed: {type(exc).__name__}: {exc}", file=sys.stderr)
                raise PairingError("USB trust failed while enabling Wi-Fi pairing. Unlock the iPhone, tap Trust, enter its passcode, and retry.") from exc

            await report("Preparing wireless access…")
            try:
                remote = await USBRemotePairing.create(lockdown)
                try:
                    remote.staged_record = staged
                    try:
                        await remote.connect(autopair=True)
                    except RemotePairingCompletedError:
                        pass  # The device closes this connection after pairing.
                    remote_record_ready = staged.is_file()
                finally:
                    await remote.close()
            except Exception as exc:
                # Some iOS versions do not expose this service over USB. The
                # wireless tunnel can still use the Lockdown record on a LAN.
                print(f"Sidey optional USB RemotePairing setup failed: {type(exc).__name__}: {exc}", file=sys.stderr)

        await report("Checking wireless access…")
        wireless_error = None
        verified_port = None
        if remote_record_ready and staged.is_file():
            for candidate in candidate_ports(port):
                wireless = WirelessRemotePairing(udid, address, candidate, connect_timeout=8)
                wireless.staged_record = staged
                try:
                    await asyncio.wait_for(wireless.connect(autopair=False), timeout=12)
                    verified_port = candidate
                    break
                except Exception as exc:
                    wireless_error = exc
                finally:
                    await wireless.close()

        core_error = None
        if verified_port is None:
            stage = "opening the Wi-Fi Lockdown session"
            try:
                async with await create_using_tcp(
                    address,
                    identifier=udid,
                    autopair=False,
                    pairing_records_cache_folder=working_dir,
                    port=LOCKDOWN_PORT,
                ) as network_lockdown:
                    stage = "validating the USB trust record over Wi-Fi"
                    if not await network_lockdown.validate_pairing():
                        raise PairingError("The iPhone did not accept its USB pairing record over Wi-Fi.")
                    stage = "opening the CoreDevice service"
                    proxy = await CoreDeviceTunnelProxy.create(network_lockdown)
                    try:
                        stage = "starting the CoreDevice tunnel"
                        async with proxy.start_tcp_tunnel():
                            pass
                    finally:
                        await proxy.close()
            except Exception as exc:
                core_error = exc

        if verified_port is not None:
            save_port(verified_port)
        elif core_error is not None:
            detail = type(core_error).__name__
            if wireless_error is not None:
                detail += f", RemotePairing: {type(wireless_error).__name__}"
            print(f"Sidey optional wireless verification failed ({detail})", file=sys.stderr)

        if remote_record_ready:
            staged.chmod(0o600)
            os.replace(staged, destination)
        if staged_lockdown.is_file():
            staged_lockdown.chmod(0o600)
            os.replace(staged_lockdown, lockdown_destination)
        return verified_port is not None or core_error is None


def completion_message(verified):
    """Say what was proven: trust is saved, but wireless may still not work."""
    if not verified:
        return (
            "The iPhone is trusted, but Sidey could not reach it wirelessly, so apps cannot be renewed yet. "
            "Keep the iPhone unlocked, check that it is on the same private network as the Sidey host "
            "and that its address is set correctly, then watch for the device to appear online."
        )
    if TUNNEL_SERVICE:
        return "Pairing complete. The wireless tunnel is starting; the device will appear online shortly."
    return "Pairing complete. Start the wireless tunnel to bring the device online."


async def relay_session():
    sock = socket.socket(fileno=os.dup(sys.stdin.fileno()))
    reader, writer = await asyncio.open_connection(sock=sock)
    browser = BrowserTransport(reader, writer)

    async def report(message):
        await browser.send(b"S", data=message.encode())

    print("Sidey pairing relay: session started", file=sys.stderr, flush=True)
    receiving = asyncio.create_task(browser.receive())
    pairing = asyncio.create_task(asyncio.wait_for(pair_device(report, browser), timeout=165))
    try:
        await asyncio.wait((receiving, pairing), return_when=asyncio.FIRST_COMPLETED)
        print(
            f"Sidey pairing relay: wait returned (browser closed={receiving.done()}, pairing done={pairing.done()})",
            file=sys.stderr,
            flush=True,
        )
        if receiving.done():
            receiving.result()
        if pairing.done():
            message = completion_message(pairing.result())
            print("Sidey pairing relay: sending success frame", file=sys.stderr, flush=True)
            await browser.send(b"F", data=message.encode())
    except asyncio.IncompleteReadError:
        print("Sidey pairing relay: browser closed the session first", file=sys.stderr, flush=True)
    except PairingError as exc:
        print(f"Sidey pairing relay: pairing error: {exc}", file=sys.stderr, flush=True)
        await browser.send(b"E", data=str(exc).encode())
    except SessionActiveError:
        print("Sidey pairing relay: SessionActiveError", file=sys.stderr, flush=True)
        await browser.send(b"E", data=b"Another app or an earlier attempt still holds the iPhone's lockdown session. Unplug and reconnect the iPhone, close Finder/iTunes/Xcode and other pairing tabs, wait a minute, and retry.")
    except Exception as exc:
        print(f"Sidey pairing failed: {type(exc).__name__}: {exc}", file=sys.stderr, flush=True)
        await browser.send(b"E", data=b"USB pairing failed unexpectedly. Check the server pairing logs and try again.")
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
        verified = await asyncio.wait_for(pair_device(report), timeout=165)
    except PairingError as exc:
        sys.exit(str(exc))
    except SessionActiveError:
        sys.exit("Another app or an earlier attempt still holds the iPhone's lockdown session. Unplug and reconnect the iPhone, close Finder/iTunes/Xcode and other pairing apps, wait a minute, and retry.")
    except Exception as exc:
        sys.exit(f"Pairing failed ({type(exc).__name__}). Check USB, unlock the iPhone, and check its private network.")
    print(completion_message(verified))


if __name__ == "__main__":
    parser = argparse.ArgumentParser(description=__doc__)
    parser.add_argument("--browser", action="store_true", help="serve a systemd-activated browser pairing session")
    args = parser.parse_args()
    os.umask(0o077)
    asyncio.run(relay_session() if args.browser else native_session())
