#!/usr/bin/env python3
"""Sidey device service (ADR-0008).

The first-party service that owns devices on a host and executes the control
plane's intents (jobs) for them: install, verify, refresh, inventory.

Transport (default is the same-host Unix socket, no credentials):
  - Same host: HTTP over SIDEY_DEVICE_SOCKET (/run/sidey/device.sock) with no
    bearer key. The socket's filesystem permissions are the authentication.
  - Remote node (optional, multi-site): SIDEY_API_URL + agent key, enrolled
    once from SIDEY_ENROLMENT_TOKEN. Heartbeats keep the node visible.

Stdlib-only. Run as root when executing the install wrappers (wireless
install needs root for the TUN/tunnel and tvOS install needs root for RSD).

Intents (jobs) are dispatched by job_type and the job's `parameters`:
  platform      ios (default) | tvos
  device_udid   target device UDID (defaults to env/configured hints)
  device_ip     device tailnet/RP address
  device_port   tvOS RSD port (default 49152)
  artifact_id   signed artifact to download before executing (optional; jobs
                that carry it bind the download to the held job)

CLI: run without arguments as the daemon; `sidey-device.py <verb> [args]`
executes one verb and exits (health, inventory, install, refresh, verify,
uninstall, tunnel).
"""
import base64
import http.client
import json
import os
import platform
import re
import signal
import socket
import subprocess
import sys
import tempfile
import threading
import time
import urllib.error
import urllib.request
from pathlib import Path

DEVICE_SOCKET = os.environ.get("SIDEY_DEVICE_SOCKET", "/run/sidey/device.sock")
API_URL = os.environ.get("SIDEY_API_URL", "").rstrip("/")
AGENT_KEY = os.environ.get("SIDEY_AGENT_KEY", "")
ENROLMENT_TOKEN = os.environ.get("SIDEY_ENROLMENT_TOKEN", "")
STATE_DIR = Path(os.environ.get("SIDEY_AGENT_STATE_DIR", "/var/lib/sidey/device-service"))
REPO_DIR = Path(__file__).resolve().parent.parent
VENV_PY = os.environ.get("SIDEY_VENV_PY", "/opt/sidey/venv-pmd3/bin/python3")
IPA_DIR = Path(os.environ.get("SIDEY_IPA_DIR", "/var/lib/sidey/device-service/ipas"))
POLL_SECONDS = int(os.environ.get("SIDEY_POLL_SECONDS", "30"))
HEARTBEAT_SECONDS = int(os.environ.get("SIDEY_HEARTBEAT_SECONDS", "60"))
# The tunnel can die mid-transfer without surfacing an error; the deadline
# kills the wrapper and fails the job so the retry loop re-queues it.
JOB_TIMEOUT_SECONDS = int(os.environ.get("SIDEY_JOB_TIMEOUT", "1200"))

KEY_FILE = STATE_DIR / "api_key"
AGENT_FILE = STATE_DIR / "agent_id"

# Configured device hints, reported into inventory when live probing is
# unavailable. Per-job values override these.
DEVICE_UDID = os.environ.get("SIDEY_DEVICE_UDID", "")
DEVICE_NAME = os.environ.get("SIDEY_DEVICE_NAME", socket.gethostname())
DEVICE_IP = os.environ.get("SIDEY_DEVICE_IP", "")
TVOS_UDID = os.environ.get("SIDEY_TVOS_UDID", "")
TVOS_NAME = os.environ.get("SIDEY_TVOS_NAME", "Apple TV")
TVOS_IP = os.environ.get("SIDEY_TVOS_IP", "")
TVOS_PORT = os.environ.get("SIDEY_TVOS_PORT", "49152")

IOS_INSTALL_WRAPPER = os.environ.get(
    "SIDEY_IOS_INSTALL_WRAPPER", str(REPO_DIR / "scripts/wireless-install.sh"))
TVOS_INSTALL_WRAPPER = os.environ.get(
    "SIDEY_TVOS_INSTALL_WRAPPER", str(REPO_DIR / "scripts/tvos-install.sh"))
TVOS_UNINSTALL_WRAPPER = os.environ.get(
    "SIDEY_TVOS_UNINSTALL_WRAPPER", str(REPO_DIR / "scripts/tvos-uninstall.sh"))
TUNNEL_SCRIPT = os.environ.get(
    "SIDEY_WIRELESS_TUNNEL", str(REPO_DIR / "scripts/wireless-tunnel.py"))
LIVECONTAINER_PUSH = os.environ.get(
    "SIDEY_LIVECONTAINER_PUSH", str(REPO_DIR / "scripts/livecontainer-push.py"))
INSTALLED_APPS_SCRIPT = os.environ.get(
    "SIDEY_INSTALLED_APPS_SCRIPT", str(REPO_DIR / "scripts/installed-apps.py"))
RSD_ENDPOINT_FILE = os.environ.get("SIDEY_RSD_ENDPOINT_FILE", "/run/sidey/rsd-endpoint")
PAIRING_MARKER = Path(os.environ.get("SIDEY_PAIRING_MARKER", "/run/sidey/pairing-active"))
WIRELESS_BIN = os.environ.get("SIDEY_WIRELESS_BIN", str(REPO_DIR / "third_party/isideload/target/release/wireless"))


def log(msg):
    print(f"[device-service] {msg}", file=sys.stderr, flush=True)


def _write_0600(path, data):
    path.parent.mkdir(parents=True, exist_ok=True)
    fd, tmp = tempfile.mkstemp(dir=str(path.parent), prefix=path.name + ".", suffix=".tmp")
    try:
        with os.fdopen(fd, "w") as f:
            f.write(data)
            f.flush()
            os.fsync(f.fileno())
        os.replace(tmp, path)
    except BaseException:
        try:
            os.unlink(tmp)
        except OSError:
            pass
        raise
    os.chmod(path, 0o600)


def _read_key_file():
    if not KEY_FILE.exists():
        return None
    try:
        os.chmod(KEY_FILE, 0o600)
    except OSError:
        pass
    return KEY_FILE.read_text().strip()


class ControlPlane:
    """REST client over either the Unix socket (same-host) or HTTPS/HTTP
    (remote node). Presents one surface to the daemon."""

    def __init__(self):
        self.remote = bool(API_URL)
        self.sock_path = None if self.remote else DEVICE_SOCKET
        self._key = None
        self._agent_id = None
        if self.remote:
            self._key = AGENT_KEY or _read_key_file()

    # -- local helpers -----------------------------------------------------

    def _resolve(self):
        """Remote nodes need an API key before any control-plane call:
        resolve the persisted key or enrol once from the token."""
        if self.remote and not self._key:
            self._enrol()
        return self._key

    def _path_for(self, intent):
        # Same logical operation, two transports: the socket channel trusts
        # the local peer and needs no auth.
        if not self.remote:
            if intent == "health":
                return "GET", "/api/v1/device/health", None
            if intent == "me":
                return "GET", "/api/v1/device/me", None
            if intent == "heartbeat":
                return "POST", "/api/v1/device/me/heartbeat", None
            if intent == "report_devices":
                return "POST", "/api/v1/device/me/devices", None
            if intent == "claim":
                return "POST", "/api/v1/device/jobs/claim", None
            if intent == "status":
                return "POST", "/api/v1/device/jobs/{id}/status", None
            if intent == "download":
                return "GET", "/api/v1/device/artifacts/{id}/download", None
            if intent == "refresh_sign":
                return "POST", "/api/v1/device/refresh/{id}/sign", None
            if intent == "ensure_install":
                return "POST", "/api/v1/device/refresh/{id}/install", None
            if intent == "job_status":
                return "GET", "/api/v1/device/jobs/{id}", None
        if intent == "health":
            return "GET", "/api/v1/healthz", None
        if intent == "heartbeat":
            return "POST", "/api/v1/agents/me/heartbeat", self._key
        if intent == "report_devices":
            return "POST", "/api/v1/agents/me/devices", self._key
        if intent == "claim":
            return "POST", "/api/v1/jobs/claim", self._key
        if intent == "status":
            return "POST", "/api/v1/jobs/{id}/status", self._key
        if intent == "download":
            return "GET", "/api/v1/agents/artifacts/{id}/download", self._key
        if intent == "enrol":
            return "POST", "/api/v1/agents/enrol", None
        raise RuntimeError(f"unknown control plane operation: {intent}")

    def request(self, intent, body=None, sub=None, timeout=60, raw=False):
        self._resolve()
        method, path, bearer = self._path_for(intent)
        if sub is not None:
            path = path.replace("{id}", str(sub))
        payload = None
        if body is not None:
            payload = json.dumps(body).encode()
        status, resp = self._do(method, path, payload, bearer=bearer, timeout=timeout, raw=raw)
        if status >= 400:
            detail = ""
            if resp is not None and not isinstance(resp, bytes):
                detail = f": {resp}"
            raise RuntimeError(f"{method} {path} -> {status}{detail}")
        if raw or isinstance(resp, bytes):
            return status, resp
        return status, resp

    def _do(self, method, path, payload, bearer, timeout, raw=False):
        headers = {}
        if payload is not None:
            headers["Content-Type"] = "application/json"
        if self.remote:
            req = urllib.request.Request(API_URL + path, data=payload, method=method,
                                         headers=headers)
            if bearer:
                req.add_header("Authorization", f"Bearer {bearer}")
            try:
                with urllib.request.urlopen(req, timeout=timeout) as resp:
                    data = resp.read()
                    return resp.status, (data if raw else _json(body=data))
            except urllib.error.HTTPError as exc:
                body = exc.read()
                return exc.code, (body if raw else _json(body=body))
        conn = _UnixHTTPConnection(self.sock_path, timeout=timeout)
        if not Path(self.sock_path).exists():
            raise RuntimeError(f"device socket not present: {self.sock_path}")
        try:
            conn.request(method, path, body=payload, headers=headers)
            resp = conn.getresponse()
            data = resp.read()
            return resp.status, (data if raw else _json(body=data))
        except (ConnectionRefusedError, FileNotFoundError) as exc:
            raise RuntimeError(f"device socket unreachable ({self.sock_path}): {exc}")
        finally:
            conn.close()

    # -- control plane operations ------------------------------------------

    def enrol(self):
        body = {
            "name": "device-service",
            "architecture": platform.machine(),
            "operating_system": "linux",
            "software_version": "1.0",
            "tailnet_identity": socket.gethostname(),
            "capabilities": {"install": True, "verify": True, "refresh": True},
        }
        _, resp = self.request("enrol", body=body, timeout=30)
        self._key = resp["api_key"]
        self._agent_id = resp["agent_id"]
        _write_0600(KEY_FILE, self._key)
        _write_0600(AGENT_FILE, str(self._agent_id))
        log(f"enrolled as device service node {self._agent_id}")
        return self._key

    def _enrol(self):
        if not ENROLMENT_TOKEN:
            raise RuntimeError(
                "remote mode needs SIDEY_AGENT_KEY or SIDEY_ENROLMENT_TOKEN")
        bearer = ENROLMENT_TOKEN
        # Enrolment takes the token in the Authorization header directly over
        # the remote path, then consumes it.
        method, path, _ = self._path_for("enrol")
        payload = json.dumps({
            "name": "device-service",
            "architecture": platform.machine(),
            "operating_system": "linux",
            "software_version": "1.0",
            "tailnet_identity": socket.gethostname(),
            "capabilities": {"install": True, "verify": True, "refresh": True},
        }).encode()
        status, resp = self._do(method, path, payload, bearer=bearer, timeout=30)
        if status != 201:
            raise RuntimeError(f"enrol failed ({status}): {resp}")
        self._key = resp["api_key"]
        self._agent_id = resp["agent_id"]
        _write_0600(KEY_FILE, self._key)
        _write_0600(AGENT_FILE, str(self._agent_id))
        log(f"enrolled as device service node {self._agent_id}")

    def me(self):
        _, resp = self.request("me", timeout=15)
        return resp

    def heartbeat(self, capabilities=None):
        self.request("heartbeat", body={"capabilities": capabilities or {}}, timeout=15)

    def report_devices(self, devices):
        _, resp = self.request("report_devices", body={"devices": devices}, timeout=30)
        return resp.get("devices", [])

    def claim(self, device_ids=None, job_types=None, limit=5):
        _, resp = self.request("claim", body={
            "device_ids": device_ids or [], "job_types": job_types or [], "limit": limit},
            timeout=30)
        return resp.get("jobs", [])

    def update(self, job_id, state, progress=None, error_category=None,
               error_details=None, result=None):
        body = {"state": state}
        if progress is not None:
            body["progress"] = progress
        if error_category is not None:
            body["error_category"] = error_category
        if error_details is not None:
            body["error_details"] = error_details
        if result is not None:
            body["result"] = result
        self.request("status", body=body, sub=job_id, timeout=30)

    def download(self, artifact_id):
        _, blob = self.request("download", sub=artifact_id, timeout=600, raw=True)
        return blob

    def refresh_sign(self, refresh_id, fallback=False):
        """Ask the control plane to sign the refresh job's source IPA.

        Idempotent per (refresh, artifact): retries return the same sign
        job. With fallback=True the original artifact is signed instead of
        a resolved update (retry path after an update-sign failure)."""
        body = {"fallback": True} if fallback else None
        _, resp = self.request("refresh_sign", sub=refresh_id, body=body, timeout=60)
        return resp or {}

    def ensure_install(self, refresh_id):
        """Ensure the sign's install child exists and take it claimed.

        A failed install is requeued (reusing the signed artifact) rather
        than duplicated; an already-completed one is returned as-is."""
        _, resp = self.request("ensure_install", sub=refresh_id, timeout=60)
        return resp or {}

    def job_status(self, job_id):
        _, resp = self.request("job_status", sub=job_id, timeout=30)
        return resp or {}


class _UnixHTTPConnection(http.client.HTTPConnection):
    def __init__(self, socket_path, timeout=30):
        super().__init__("localhost", timeout=timeout)
        self._socket_path = socket_path

    def connect(self):
        self.sock = socket.socket(socket.AF_UNIX, socket.SOCK_STREAM)
        self.sock.settimeout(self.timeout)
        self.sock.connect(self._socket_path)


def _json(body):
    if not body:
        return None
    return json.loads(body.decode())


# --------------------------------------------------------------------------
# Inventory
# --------------------------------------------------------------------------

def probe_ios_devices():
    """Ask pymobiledevice3 (via the venv) for connected/paired devices."""
    if not Path(VENV_PY).exists():
        return []
    candidates = [
        [VENV_PY, "-m", "pymobiledevice3", "list", "--json"],
        [VENV_PY, "-m", "pymobiledevice3", "list"],
    ]
    out = ""
    for cand in candidates:
        proc = subprocess.run(cand, capture_output=True, text=True, timeout=60)
        if proc.returncode == 0 and (proc.stdout or "").strip():
            out = proc.stdout.strip()
            break
    if not out or out.startswith("usage"):
        return []
    devices = []
    try:
        entries = json.loads(out)
    except json.JSONDecodeError:
        return []
    for entry in entries:
        udid = entry.get("udid") or entry.get("serial_number")
        if udid:
            devices.append({
                "udid": udid,
                "platform": "ios",
                "device_name": entry.get("name", DEVICE_NAME),
                "model": entry.get("model", ""),
                "os_version": entry.get("os_version", ""),
                "pairing_status": "paired",
                "developer_mode_enabled": True,
            })
    return devices


def ios_tunnel_reachable(udid):
    if not udid:
        return False
    try:
        host, port = Path(RSD_ENDPOINT_FILE).read_text().split()
        env = dict(os.environ, DEVICE_UDID=udid, RSD_ADDR=host, RSD_PORT=port)
        return subprocess.run([WIRELESS_BIN, "probe"], env=env, timeout=8,
                              stdout=subprocess.DEVNULL, stderr=subprocess.DEVNULL).returncode == 0
    except (OSError, ValueError, subprocess.TimeoutExpired):
        return False


def build_inventory(cp):
    # Install jobs use the wireless tunnel. A USB listing alone does not
    # establish wireless reachability or unlock an automatic refresh.
    devices = []
    if DEVICE_UDID and ios_tunnel_reachable(DEVICE_UDID):
        devices.append({
            "udid": DEVICE_UDID, "platform": "ios", "device_name": DEVICE_NAME,
            "model": "", "os_version": "", "pairing_status": "paired",
        })
    if TVOS_UDID:
        devices.append({
            "udid": TVOS_UDID, "platform": "tvos", "device_name": TVOS_NAME,
            "model": "Apple TV", "os_version": "", "pairing_status": "paired",
        })
    return cp.report_devices(devices)


# --------------------------------------------------------------------------
# Intent (job) execution
# --------------------------------------------------------------------------

def _normalize_platform(value):
    name = str(value or "").strip().lower()
    if name in ("tvos", "apple tv", "appletv", "apple_tv"):
        return "tvos"
    if name in ("ios", "iphone", "ipad", "ipados"):
        return "ios"
    return name


def _job_target(job):
    """Resolve platform/device/ipa for a job from parameters + env hints.

    The scheduler always sends an explicit platform; defaulting to ios is
    only a last resort for hand-created jobs. When the target UDID is the
    configured Apple TV, infer tvos rather than silently routing a tvOS
    renewal through the iOS installer."""
    params = job.get("parameters") or {}
    if isinstance(params, str):
        params = json.loads(params)
    udid_hint = params.get("device_udid") or params.get("udid") or ""
    platform_name = _normalize_platform(params.get("platform"))
    if not platform_name:
        if TVOS_UDID and udid_hint == TVOS_UDID:
            platform_name = "tvos"
            log("job parameters carry no platform; target UDID is the configured "
                "Apple TV, routing as tvos")
        else:
            platform_name = "ios"
    udid = udid_hint or (TVOS_UDID if platform_name == "tvos" else DEVICE_UDID)
    ip = params.get("device_ip") or (TVOS_IP if platform_name == "tvos" else DEVICE_IP)
    port = params.get("device_port") or (TVOS_PORT if platform_name == "tvos" else "")
    return platform_name, udid, ip, port, params


def _wrapper_for(platform_name, wrapper, ipa, udid, ip, port, job_type="", params=None):
    env = dict(os.environ)
    cmd = [wrapper]
    if ipa:
        cmd.append(ipa)
    if platform_name == "tvos":
        env["DEVICE_UDID"] = udid
        env["DEVICE_IDENTIFIER"] = (params or {}).get("device_identifier") or os.environ.get("SIDEY_TVOS_PAIRING_ID") or udid
        env["DEVICE_IP"] = ip
        env["DEVICE_PORT"] = str(port or TVOS_PORT)
    else:
        env["DEVICE_UDID"] = udid or DEVICE_UDID
        env["DEVICE_IP"] = ip or DEVICE_IP
        # Production iOS install and verification consume a signed derivative.
        env["VERIFY_ONLY"] = "1" if job_type == "verify" else "0"
        env["RSD_ENDPOINT_FILE"] = RSD_ENDPOINT_FILE
    return cmd, env


def _resolve_ipa(cp, job, cache_dir):
    """Download the signed artifact when the job carries artifact_id,
    otherwise return None (the wrapper falls back to its configured IPA)."""
    params = job.get("parameters") or {}
    if isinstance(params, str):
        params = json.loads(params)
    artifact_id = params.get("artifact_id") or params.get("signed_artifact_id")
    if not artifact_id:
        return None
    cache_dir.mkdir(parents=True, exist_ok=True)
    blob = cp.download(artifact_id)
    path = cache_dir / f"{artifact_id}.ipa"
    tmp = path.with_suffix(".tmp")
    tmp.write_bytes(blob)
    os.replace(tmp, path)
    return str(path)


def _extract_progress(line):
    m = re.search(r"(\d+)%", line)
    return int(m.group(1)) if m else None


def _parseable_expiry(value):
    """True when value is a timestamp the control plane can schedule from."""
    if not value or not isinstance(value, str):
        return False
    try:
        from datetime import datetime
        datetime.fromisoformat(value.replace("Z", "+00:00"))
        return True
    except ValueError:
        return False


def _verified_install(captured, expected_bundle=None):
    """Return the installer's structured verification result, or None.

    The single installation contract every platform must satisfy:
    status ok, verified true, an observed bundle identifier (matching
    expected_bundle when given), and a parseable profile expiry. A
    wrapper exiting 0 without this result is NOT a verified install —
    on tvOS that previously reported missing apps as successful."""
    for line in reversed(captured):
        if not line.startswith("{"):
            continue
        try:
            result = json.loads(line)
        except json.JSONDecodeError:
            continue
        if result.get("status") != "ok" or not result.get("verified"):
            continue
        observed = result.get("signed_bundle_identifier") or result.get("bundle_identifier")
        if not observed or not _parseable_expiry(result.get("profile_expiry_at")):
            continue
        if expected_bundle and observed != expected_bundle:
            continue
        return result
    return None


def _extract_expiry(captured, expected_bundle=None):
    result = _verified_install(captured, expected_bundle)
    return result["profile_expiry_at"] if result else None


def _expected_bundle(params):
    return (params.get("bundle_id") or params.get("signed_bundle_identifier")
            or params.get("bundle_identifier") or "") or None


def _fail_refresh(cp, job_id, stage, child_id, category, details):
    """Fail a refresh parent with staged taxonomy: which stage failed, the
    child job that failed, and the child's own error category (auth and
    friends go dead for attention; tunnel/device failures stay retryable)."""
    try:
        cp.update(job_id, "failed", error_category=category,
                  error_details=f"[{stage}] {details}"[-2000:],
                  result={"failed_stage": stage, "child_job_id": child_id,
                          "error_category": category})
    except Exception as exc:
        log(f"job {job_id}: status update failed: {exc}")


def _await_sign(cp, sign_id, deadline):
    """Wait for a sign job. Returns (signed_id, None) on success or
    ("", (category, details)) when the sign job fails or times out; the
    caller decides whether to retry or fail the refresh."""
    while time.time() < deadline:
        time.sleep(30)
        st = cp.job_status(sign_id)
        state = st.get("state", "")
        if state == "completed":
            result = st.get("result") or {}
            if isinstance(result, str):
                result = json.loads(result)
            signed_id = result.get("signed_artifact_id", "")
            if not signed_id:
                return "", ("other",
                             f"sign job completed without signed_artifact_id: {result}")
            return signed_id, None
        if state in ("failed", "dead"):
            return "", (st.get("error_category") or "sign_failed",
                        st.get("error_details") or f"sign job {state}")
    return "", ("other", "timed out waiting for the signing worker")


def _run_refresh(cp, job, cache_dir):
    """Refresh parent coordination: sign child, then install child.

    The sign step runs in the signing worker (this host must never see Apple
    credentials); the install step runs as an explicit claimed install job
    executed inline, because the daemon loop is single-threaded and cannot
    poll one job while executing another. The installer never re-signs:
    re-signing a derivative appends a second team suffix and churns portal
    App IDs (0xe8008015 outage, Sep 2026)."""
    job_id = job["id"]
    platform_name, udid, ip, port, params = _job_target(job)
    source_id = params.get("source_artifact_id") or params.get("artifact_id") or ""
    log(f"job {job_id}: starting refresh orchestration ({platform_name} udid={udid or '?'})")
    cp.update(job_id, "in_progress", progress=0)
    # An Apple TV tunnel is opened by the installer, once there is an app to send.
    if platform_name != "tvos" and not ios_tunnel_reachable(udid):
        _fail_refresh(cp, job_id, "install", "", "rsd_unavailable",
                      "Device is offline or needs pairing. Check the wireless tunnel.")
        return
    if not source_id:
        _fail_refresh(cp, job_id, "schedule", "", "other",
                      "refresh job carries no source artifact_id (refusing to guess)")
        return

    progress = {"value": 5}
    stop = threading.Event()
    started = time.time()

    def heartbeat():
        while not stop.wait(HEARTBEAT_SECONDS):
            try:
                cp.update(job_id, "in_progress", progress=progress["value"])
            except Exception as exc:
                log(f"heartbeat failed: {exc}")

    thread = threading.Thread(target=heartbeat, daemon=True)
    thread.start()
    try:
        # 1-2. Sign, with one fallback to the original artifact: when the
        # control plane resolves an update, the first sign job signs the NEW
        # artifact; if that job fails, a second signs the ORIGINAL so the
        # refresh still re-signs instead of failing (update is best-effort).
        deadline = started + int(os.environ.get("SIDEY_REFRESH_TIMEOUT", "2700"))
        signed_id = ""
        sign_id = ""
        update_attempted = False
        for sign_round in (False, True):
            if sign_round and not update_attempted:
                break
            try:
                resp = cp.refresh_sign(job_id, fallback=sign_round)
            except Exception as exc:
                _fail_refresh(cp, job_id, "sign", "", "other", f"sign request failed: {exc}")
                return
            sign_id = resp.get("sign_job_id", "")
            if not sign_id:
                _fail_refresh(cp, job_id, "sign", "", "other",
                              f"sign request returned no sign_job_id: {resp}")
                return
            if sign_round:
                log(f"job {job_id}: falling back to original-artifact sign job {sign_id}")
            else:
                update_attempted = bool(resp.get("update_attempted"))
                if update_attempted:
                    log(f"job {job_id}: update attempt {resp.get('update_from_version')} -> {resp.get('update_to_version')}, sign job {sign_id}")
                else:
                    log(f"job {job_id}: sign job {sign_id}")
            signed_id, failure = _await_sign(cp, sign_id, deadline)
            if signed_id:
                break
            if not update_attempted or sign_round:
                _fail_refresh(cp, job_id, "sign", sign_id, failure[0], failure[1])
                return
            log(f"job {job_id}: update sign failed ({failure[0]}); falling back to original artifact")
        if not signed_id:
            return
        progress["value"] = 50
        log(f"job {job_id}: signed derivative {signed_id}")

        # 3. Ensure + claim the install child (deterministic per
        # refresh+signed pair; a failed install is requeued, reusing the
        # signed artifact instead of signing again).
        try:
            child = cp.ensure_install(job_id)
        except Exception as exc:
            _fail_refresh(cp, job_id, "install", "", "other",
                          f"install request failed: {exc}")
            return
        install_id = child.get("id", "")
        if not install_id:
            _fail_refresh(cp, job_id, "install", "", "other",
                          f"install request returned no job: {child}")
            return
        if child.get("state") == "completed":
            result = child.get("result") or {}
            if isinstance(result, str):
                result = json.loads(result)
            _complete_refresh(cp, job_id, signed_id, install_id, result)
            return
        log(f"job {job_id}: install job {install_id}")

        # 4. Install-only: the derivative is already signed.
        if platform_name != "tvos" and not _wait_for_rsd_endpoint(120):
            _fail_install(cp, install_id, "rsd_unavailable",
                          "RSD tunnel is not up (check sidey-wireless-tunnel.service)")
            _fail_refresh(cp, job_id, "install", install_id, "rsd_unavailable",
                          "RSD tunnel is not up (check sidey-wireless-tunnel.service)")
            return
        ipa = _download_ipa(cp, cache_dir, signed_id)
        cmd, env = _wrapper_for(platform_name,
                                TVOS_INSTALL_WRAPPER if platform_name == "tvos" else IOS_INSTALL_WRAPPER,
                                ipa, udid, ip, port, "install", params)
        # The parent and install child both need live leases until completion.
        rc, captured, duration, timed_out = _run_wrapper(cp, install_id, cmd, env)
        if rc == 0 and not _verified_install(captured):
            rc = 1
            captured.append("Device did not report the installed bundle and version.")
        _report(cp, install_id, rc, captured, duration, timed_out)
        if rc != 0:
            st = cp.job_status(install_id)
            _fail_refresh(cp, job_id, "install", install_id,
                          st.get("error_category") or "install_failed",
                          st.get("error_details") or f"installer exited {rc}")
            return
        verified_result = _verified_install(captured) or {}
        _complete_refresh(cp, job_id, signed_id, install_id, {
            "status": "verified",
            "verified": True, "duration_seconds": duration,
            "profile_expiry_at": verified_result.get("profile_expiry_at"),
            "bundle_identifier": verified_result.get("bundle_identifier")
                or verified_result.get("signed_bundle_identifier", ""),
            "signed_bundle_identifier": verified_result.get("signed_bundle_identifier")
                or verified_result.get("bundle_identifier", ""),
            "version": verified_result.get("version", ""),
            "build": verified_result.get("build", verified_result.get("build_number", "")),
        })
    except Exception as exc:
        log(f"job {job_id}: refresh orchestration failed: {exc}")
        _fail_refresh(cp, job_id, "orchestrate", "", "other", str(exc))
    finally:
        stop.set()
        thread.join(timeout=2)


def _fail_install(cp, install_id, category, details):
    try:
        cp.update(install_id, "failed", error_category=category,
                  error_details=details[-2000:])
    except Exception as exc:
        log(f"install {install_id}: status update failed: {exc}")


def _download_ipa(cp, cache_dir, artifact_id):
    cache_dir.mkdir(parents=True, exist_ok=True)
    blob = cp.download(artifact_id)
    path = cache_dir / f"{artifact_id}.ipa"
    tmp = path.with_suffix(".tmp")
    tmp.write_bytes(blob)
    os.replace(tmp, path)
    return str(path)


def _complete_refresh(cp, job_id, signed_id, install_id, result):
    """Complete a refresh parent, recording the exact derivative installed
    so the installation record becomes authoritative for the next cycle.

    Refuses to complete without a verified result carrying a real
    profile expiry: the control plane records such completions as
    installed_unverified rather than trusting an assumed expiry, and
    the orchestrator should not claim verification it did not observe."""
    if not isinstance(result, dict):
        result = {}
    result = dict(result)
    if not (result.get("verified") and _parseable_expiry(result.get("profile_expiry_at"))):
        _fail_refresh(cp, job_id, "install", install_id, "verification_failed",
                      "install child did not report a verified bundle and profile expiry")
        return
    result["signed_artifact_id"] = signed_id
    result["install_job_id"] = install_id
    try:
        cp.update(job_id, "completed", progress=100, result=result)
    except Exception as exc:
        log(f"job {job_id}: status update failed: {exc}")


def run_intent(cp, job, cache_dir):
    job_id = job["id"]
    job_type = job.get("job_type", "")
    platform_name, udid, ip, port, params = _job_target(job)

    if job_type == "inventory":
        cp.update(job_id, "in_progress", progress=0)
        build_inventory(cp)
        cp.update(job_id, "completed", progress=100, result={"inventory": True})
        return

    if job_type == "installed_apps":
        _run_installed_apps(cp, job, cache_dir)
        return

    if job_type not in ("install", "verify", "refresh", "uninstall", "livecontainer_push"):
        cp.update(job_id, "failed", error_category="unsupported_job_type",
                  error_details=f"device service cannot execute {job_type} jobs")
        return

    if job_type == "livecontainer_push":
        _run_livecontainer_push(cp, job, cache_dir)
        return

    # uninstall is tvOS-only today (tvos-uninstall.sh); iOS has no
    # uninstaller wrapper yet.
    if job_type == "uninstall":
        if platform_name != "tvos":
            cp.update(job_id, "failed", error_category="unsupported_job_type",
                      error_details="uninstall is not implemented for ios yet")
            return
        cp.update(job_id, "in_progress", progress=0)
        cmd, env = _wrapper_for(platform_name, TVOS_UNINSTALL_WRAPPER, "", udid, ip, port, "uninstall", params)
        rc, captured, duration, timed_out = _run_wrapper(cp, job_id, cmd, env)
        _report(cp, job_id, rc, captured, duration, timed_out, require_verified=False)
        return

    if job_type == "refresh":
        if cp.remote:
            cp.update(job_id, "failed", error_category="unsupported_job_type",
                      error_details="Scheduled refresh requires the same-host device service.")
        else:
            _run_refresh(cp, job, cache_dir)
        return
    if platform_name == "tvos" and job_type == "verify":
        cp.update(job_id, "failed", error_category="unsupported_job_type",
                  error_details="Checking an installed app is not available for Apple TV yet.")
        return

    log(f"job {job_id}: starting {job_type} ({platform_name} udid={udid or '?'})")
    cp.update(job_id, "in_progress", progress=0)

    # iOS needs the wireless RSD tunnel, whose systemd unit can report active
    # while the RemotePairing session is dead (stale endpoint file). Probe the
    # socket and restart once before running the wrapper, like the
    # livecontainer_push/installed_apps paths do — otherwise every refresh
    # burns a retry on "Tunnel did not come up" (seen Sep 2026: 5x fail on one
    # job, another dead after 15). tvOS brings its own tunnel in tvos-lib.sh.
    if platform_name != "tvos" and job_type in ("install", "verify", "refresh"):
        if not _wait_for_rsd_endpoint(120) or not ios_tunnel_reachable(udid):
            log(f"job {job_id}: RSD tunnel is not up (check sidey-wireless-tunnel.service)")
            cp.update(job_id, "failed", error_category="install_failed",
                      error_details="RSD tunnel is not up (check sidey-wireless-tunnel.service)")
            return

    try:
        ipa = _resolve_ipa(cp, job, cache_dir)
        if job_type in ("install", "verify") and ipa is None:
            raise ValueError("Install and verify jobs require a signed artifact.")
        cmd, env = _wrapper_for(platform_name,
                                IOS_INSTALL_WRAPPER if platform_name == "ios" else TVOS_INSTALL_WRAPPER,
                                ipa or "", udid, ip, port, job_type, params)
        rc, captured, duration, timed_out = _run_wrapper(cp, job_id, cmd, env)
    except Exception as exc:
        log(f"job {job_id}: execution failed: {exc}")
        cp.update(job_id, "failed", error_category="install_failed",
                  error_details=str(exc))
        return
    # No platform exemption: tvOS installs must satisfy the same
    # structured verification contract as iOS before completion
    # (_report enforces it for every platform).
    _report(cp, job_id, rc, captured, duration, timed_out,
            expected_bundle=_expected_bundle(params))


def _run_livecontainer_push(cp, job, cache_dir):
    """livecontainer_push: HouseArrest-push a raw guest IPA or certificate p12
    into LiveContainer's container over the wireless RSD tunnel."""
    job_id = job["id"]
    params = job.get("parameters") or {}
    if isinstance(params, str):
        params = json.loads(params)
    kind = params.get("kind") or "ipa"
    bundle = params.get("bundle_id", "") or "com.kdt.livecontainer"

    log(f"job {job_id}: livecontainer_push kind={kind} bundle={bundle}")
    cp.update(job_id, "in_progress", progress=0)

    try:
        # The RSD tunnel must be up before the push script connects; wait for
        # a live listener like the install wrapper does.
        if not _wait_for_rsd_endpoint(120):
            raise RuntimeError("RSD tunnel is not up (check sidey-wireless-tunnel.service)")

        if kind == "p12":
            p12_b64 = params.get("p12_base64", "")
            if not p12_b64:
                raise RuntimeError("p12 push job missing p12_base64 parameter")
            filename = params.get("filename", "certificate.p12")
            local = cache_dir / filename
            local.write_bytes(base64.b64decode(p12_b64))
        else:
            local = Path(_resolve_ipa(cp, job, cache_dir) or "")
            if not local.is_file():
                raise RuntimeError("livecontainer_push job missing artifact_id or ipa_path")

        cmd = [VENV_PY, LIVECONTAINER_PUSH, "--endpoint-file", RSD_ENDPOINT_FILE,
               "--file", str(local), "--bundle", bundle]
        env = dict(os.environ)
        env["PYTHONUNBUFFERED"] = "1"
        rc, captured, duration, timed_out = _run_wrapper(cp, job_id, cmd, env)
        if rc == 0:
            log(f"job {job_id}: p12/ipa transferred to LiveContainer in {duration}s")
            cp.update(job_id, "completed", progress=100,
                      result={"pushed": True, "kind": kind, "duration_seconds": duration})
        else:
            tail = "\n".join(captured[-25:])[-2000:]
            log(f"job {job_id}: livecontainer_push FAILED (rc={rc})")
            cp.update(job_id, "failed",
                      error_category="install_timeout" if timed_out else "install_failed",
                      error_details=tail or f"push script exited {rc}")
    except Exception as exc:
        log(f"job {job_id}: livecontainer_push execution failed: {exc}")
        cp.update(job_id, "failed", error_category="install_failed", error_details=str(exc))


def _run_installed_apps(cp, job, cache_dir):
    """installed_apps: inventory system apps + LiveContainer guest apps over
    the wireless RSD tunnel and report them in the job result."""
    job_id = job["id"]
    params = job.get("parameters") or {}
    if isinstance(params, str):
        params = json.loads(params)
    bundle = params.get("bundle_id", "") or "com.kdt.livecontainer"

    log(f"job {job_id}: installed_apps bundle={bundle}")
    cp.update(job_id, "in_progress", progress=0)

    try:
        if not _wait_for_rsd_endpoint(120):
            raise RuntimeError("RSD tunnel is not up (check sidey-wireless-tunnel.service)")

        cmd = [VENV_PY, INSTALLED_APPS_SCRIPT, "--endpoint-file", RSD_ENDPOINT_FILE,
               "--bundle", bundle]
        env = dict(os.environ)
        env["PYTHONUNBUFFERED"] = "1"
        rc, captured, duration, timed_out = _run_wrapper(cp, job_id, cmd, env)
        if rc != 0:
            tail = "\n".join(captured[-25:])[-2000:]
            log(f"job {job_id}: installed_apps FAILED (rc={rc})")
            cp.update(job_id, "failed",
                      error_category="install_timeout" if timed_out else "install_failed",
                      error_details=tail or f"installed-apps script exited {rc}")
            return

        stdout = "\n".join(captured)
        try:
            inventory = json.loads(stdout)
        except Exception:
            log(f"job {job_id}: installed_apps produced non-JSON output")
            cp.update(job_id, "failed", error_category="install_failed",
                      error_details="installed-apps script output was not JSON")
            return
        inventory["duration_seconds"] = duration
        log(f"job {job_id}: {len(inventory.get('system', []))} system apps, "
            f"{len(inventory.get('guests', []))} LiveContainer guests")
        cp.update(job_id, "completed", progress=100, result=inventory)
    except Exception as exc:
        log(f"job {job_id}: installed_apps execution failed: {exc}")
        cp.update(job_id, "failed", error_category="install_failed", error_details=str(exc))


def _wait_for_rsd_endpoint(timeout):
    """Wait for a live RSD listener at RSD_ENDPOINT_FILE, restarting the
    wireless tunnel if the endpoint is stale (the systemd unit can report
    active even after the RemotePairing session drops, so probe the socket
    before trusting it). Returns True once the endpoint answers."""
    import socket as _socket
    deadline = time.time() + timeout
    restarted = False
    while time.time() < deadline:
        try:
            if os.path.isfile(RSD_ENDPOINT_FILE):
                with open(RSD_ENDPOINT_FILE) as f:
                    host, port = f.read().strip().split()[:2]
                with _socket.create_connection((host, int(port)), 3):
                    return True
        except Exception:
            pass
        if not restarted:
            _restart_wireless_tunnel()
            restarted = True
        time.sleep(5)
    return False


def _restart_wireless_tunnel():
    """Restart the wireless tunnel unit (or the fallback script) so a stale
    RemotePairing session is re-established before a transfer job runs."""
    if PAIRING_MARKER.exists():
        log("USB pairing is active; leaving the wireless tunnel stopped")
        return
    log("RSD endpoint unreachable; restarting wireless tunnel...")
    unit = "sidey-wireless-tunnel.service"
    try:
        rc = subprocess.run(["systemctl", "is-active", "--quiet", unit]).returncode
        subprocess.run(["systemctl", "restart", unit], check=True,
                       capture_output=True, timeout=30)
        if rc == 0 or subprocess.run(["systemctl", "is-active", "--quiet", unit]).returncode == 0:
            log("wireless tunnel unit restarted")
            return
    except Exception as exc:
        log(f"systemctl restart failed ({exc}); falling back to script launch")
    try:
        setsid = subprocess.Popen(
            ["setsid", "nohup", "sudo", VENV_PY, TUNNEL_SCRIPT,
             "--udid", DEVICE_UDID or "", "--address", DEVICE_IP or "",
             "--endpoint-file", RSD_ENDPOINT_FILE],
            stdout=subprocess.DEVNULL, stderr=subprocess.DEVNULL,
            start_new_session=True)
        log(f"wireless tunnel script launched (pid {setsid.pid})")
    except Exception as exc:
        log(f"failed to launch wireless tunnel script: {exc}")


def _run_wrapper(cp, job_id, cmd, env):
    """Run an install wrapper with a lease-keeping heartbeat and a hard
    per-job deadline, streaming progress back."""
    progress = {"value": 0}
    timed_out = {"value": False}
    started = time.time()
    stop = threading.Event()

    def heartbeat():
        while not stop.wait(HEARTBEAT_SECONDS):
            try:
                cp.update(job_id, "in_progress", progress=progress["value"])
            except Exception as exc:
                log(f"heartbeat failed: {exc}")
            if time.time() - started > JOB_TIMEOUT_SECONDS:
                timed_out["value"] = True
                log(f"job {job_id}: timeout after {JOB_TIMEOUT_SECONDS}s, killing wrapper")
                try:
                    os.killpg(proc.pid, signal.SIGKILL)
                except (ProcessLookupError, PermissionError):
                    pass

    proc = subprocess.Popen(cmd, stdout=subprocess.PIPE, stderr=subprocess.STDOUT,
                            text=True, start_new_session=True, env=env)
    thread = threading.Thread(target=heartbeat, daemon=True)
    thread.start()

    captured = []
    try:
        for line in proc.stdout:
            line = line.rstrip()
            if line:
                log(f"  {line}")
                captured.append(line)
                pct = _extract_progress(line)
                if pct is not None:
                    progress["value"] = pct
        rc = proc.wait()
    except Exception as exc:
        rc = 1
        captured.append(f"wrapper error: {exc}")
    finally:
        stop.set()
        thread.join(timeout=2)

    return rc, captured, int(time.time() - started), timed_out["value"]


def _report(cp, job_id, rc, captured, duration, timed_out, expected_bundle=None,
            require_verified=True):
    tail = "\n".join(captured[-25:])[-2000:]
    if timed_out:
        tail = (tail + f"\n[timed out after {JOB_TIMEOUT_SECONDS}s]").strip()[-2000:]
    verified_result = _verified_install(captured, expected_bundle) if rc == 0 else None
    if rc == 0 and require_verified and verified_result is None:
        # Exit-code-only success is not a verified install on any
        # platform: the installer must confirm the bundle is present
        # with a real profile expiry before we report completion.
        details = (tail + "\nDevice did not report a verified installation "
                          "(bundle/version/profile expiry).").strip()[-2000:]
        log(f"job {job_id}: FAILED verification (rc=0 but no verified result)")
        cp.update(job_id, "failed", error_category="verification_failed",
                  error_details=details)
        return
    if rc == 0:
        if verified_result is None:
            # Uninstall (require_verified=False): the wrapper confirms
            # removal itself and now exits non-zero when the bundle is
            # still present, so rc==0 is sufficient here.
            log(f"job {job_id}: completed in {duration}s")
            cp.update(job_id, "completed", progress=100,
                      result={"removed": True, "duration_seconds": duration})
            return
        expiry = verified_result["profile_expiry_at"]
        log(f"job {job_id}: completed in {duration}s; profile expiry {expiry}")
        result = {
            "status": "verified",
            "verified": True,
            "duration_seconds": duration,
            "profile_expiry_at": expiry,
            "bundle_identifier": verified_result.get("bundle_identifier")
                or verified_result.get("signed_bundle_identifier"),
            "signed_bundle_identifier": verified_result.get("signed_bundle_identifier")
                or verified_result.get("bundle_identifier"),
            "version": verified_result.get("version", ""),
            "build": verified_result.get("build", verified_result.get("build_number", "")),
        }
        cp.update(job_id, "completed", progress=100, result=result)
    else:
        log(f"job {job_id}: FAILED (rc={rc})")
        cp.update(job_id, "failed",
                  error_category="install_timeout" if timed_out else "install_failed",
                  error_details=tail or f"wrapper exited {rc}")


# --------------------------------------------------------------------------
# Daemon
# --------------------------------------------------------------------------

def _wait_for_control_plane(cp):
    while True:
        try:
            if cp.remote:
                cp.heartbeat()
            else:
                cp.me()
            return
        except Exception as exc:
            log(f"control plane not ready ({exc}); retrying in 10s...")
            time.sleep(10)


def daemon_loop(cp):
    _wait_for_control_plane(cp)
    log(f"polling intents every {POLL_SECONDS}s")
    while True:
        try:
            cp.heartbeat()
            build_inventory(cp)
            for job in cp.claim(limit=1):
                run_intent(cp, job, IPA_DIR)
        except Exception as exc:
            log(f"poll error: {exc}")
        time.sleep(POLL_SECONDS)


# --------------------------------------------------------------------------
# CLI verbs: `sidey-device.py <verb> [args]` one-shot, or daemon by default
# --------------------------------------------------------------------------

def verb_health(cp, _):
    print(cp.request("health", timeout=15))


def verb_inventory(cp, _):
    resolved = build_inventory(cp)
    print(json.dumps({"devices": resolved}, indent=2))


def verb_install(cp, args):
    """install <signed_artifact_id> [platform=ios|tvos] -- one-shot install."""
    if not args:
        raise SystemExit("usage: install <artifact_id> [--platform ios|tvos]")
    artifact_id = args[0]
    params = {"artifact_id": artifact_id}
    rest = args[1:]
    for i, arg in enumerate(rest):
        if arg == "--platform" and i + 1 < len(rest):
            params["platform"] = _normalize_platform(rest[i + 1])
        elif arg.startswith("--platform="):
            params["platform"] = _normalize_platform(arg.split("=", 1)[1])
        elif arg.startswith("platform="):
            params["platform"] = _normalize_platform(arg.split("=", 1)[1])
    job = {"id": "manual", "job_type": "install", "parameters": params}
    run_intent(cp, job, IPA_DIR)


def verb_tunnel(cp, _):
    udid = DEVICE_UDID or TVOS_UDID
    ip = DEVICE_IP or TVOS_IP
    if not (_ip := ip):
        raise SystemExit("no device IP configured (SIDEY_DEVICE_IP / SIDEY_TVOS_IP)")
    cmd = [VENV_PY, TUNNEL_SCRIPT, "--udid", udid or "", "--address",
           _ip, "--endpoint-file", "/run/sidey/rsd-endpoint"]
    proc = subprocess.run(cmd, capture_output=True, text=True, timeout=900)
    print(proc.stdout, file=sys.stderr)
    if proc.returncode != 0:
        raise SystemExit(f"tunnel failed ({proc.returncode}): {proc.stderr}")


def main():
    cp = ControlPlane()
    args = sys.argv[1:]
    verbs = {
        "health": verb_health,
        "inventory": verb_inventory,
        "install": verb_install,
        "tunnel": verb_tunnel,
    }
    if args and args[0] in verbs:
        verbs[args[0]](cp, args[1:])
        return
    if args:
        raise SystemExit(f"unknown verb: {args[0]}")
    daemon_loop(cp)


if __name__ == "__main__":
    try:
        main()
    except KeyboardInterrupt:
        sys.exit(130)
