import MobileDevice from "./vendor/webmuxd.js";

const dialog = document.getElementById("usbPairingDialog");
const launch = document.getElementById("openUSBPairing");
const start = document.getElementById("startUSBPairing");
const status = document.getElementById("usbPairingStatus");
const maxPayload = 64 * 1024;
const decoder = new TextDecoder();
let session;

function show(message) {
  status.textContent = message;
}

function stop(current, message) {
  if (session !== current) return;
  current.finished = true;
  current.abort.abort();
  current.socket?.close();
  show(message);
}

function send(current, type, channel, payload = new Uint8Array()) {
  if (current.finished || current.socket.readyState !== WebSocket.OPEN) return;
  if (current.socket.bufferedAmount > 1024 * 1024) {
    stop(current, "The USB connection stalled. Close this window and try again.");
    return;
  }
  const frame = new Uint8Array(2 + payload.length);
  frame[0] = type.charCodeAt(0);
  frame[1] = channel;
  frame.set(payload, 2);
  current.socket.send(frame);
}

async function openChannel(current, id, port) {
  try {
    const channel = await current.mux.connect(port);
    if (current.finished) {
      channel.close();
      return;
    }
    current.channels.set(id, channel);
    channel.onData = payload => {
      for (let offset = 0; offset < payload.length; offset += maxPayload) {
        send(current, "D", id, payload.subarray(offset, offset + maxPayload));
      }
    };
    channel.onStateChange = state => {
      if (state === "closed" || state === "refused") {
        if (current.channels.delete(id)) send(current, "C", id);
      }
    };
    send(current, "A", id);
  } catch {
    send(current, "C", id);
  }
}

function receive(current, data) {
  if (session !== current || current.finished) return;
  if (!(data instanceof ArrayBuffer) || data.byteLength < 2 || data.byteLength > maxPayload + 2) {
    stop(current, "Sidey received an invalid pairing response.");
    return;
  }
  const frame = new Uint8Array(data);
  const kind = String.fromCharCode(frame[0]);
  const id = frame[1];
  const channel = current.channels.get(id);
  if (kind === "O" && id !== 0 && frame.length === 4 && !channel) {
    void openChannel(current, id, (frame[2] << 8) | frame[3]);
  } else if (kind === "D" && channel) {
    channel.write(frame.subarray(2));
  } else if (kind === "C" && channel) {
    current.channels.delete(id);
    channel.close();
  } else if (id === 0 && kind === "S") {
    show(decoder.decode(frame.subarray(2)));
  } else if (id === 0 && (kind === "E" || kind === "F")) {
    stop(current, decoder.decode(frame.subarray(2)));
  }
}

function waitForSession(current) {
  const url = new URL("/api/v1/admin/usb-pairing", location.origin);
  url.protocol = "wss:";
  const ws = current.socket = new WebSocket(url);
  ws.binaryType = "arraybuffer";
  ws.addEventListener("message", event => receive(current, event.data));
  return new Promise(resolve => {
    ws.addEventListener("close", () => {
      if (!current.finished) {
        show("The pairing session ended. Make sure the host pairing socket is enabled, then try again.");
      }
      resolve();
    }, { once: true });
  });
}

async function pair() {
  const current = { channels: new Map(), abort: new AbortController(), finished: false };
  session = current;
  start.disabled = true;
  const timeout = setTimeout(() => stop(current, "Pairing timed out. Try again with the iPhone unlocked."), 200_000);
  show("Select your iPhone in the USB chooser.");
  try {
    current.device = await MobileDevice.selectDevice();
    if (current.finished) return;
    current.device.onReadError = () => stop(current, "The USB connection ended. Reconnect the iPhone and try again.");
    show("Opening the iPhone’s USB connection…");
    const disconnected = new Promise((_, reject) => {
      current.abort.signal.addEventListener("abort", () => reject(new Error("USB session closed")), { once: true });
    });
    const handshakeTimeout = setTimeout(() => current.abort.abort(), 10_000);
    try {
      current.mux = await Promise.race([current.device.startMux(), disconnected]);
    } finally {
      clearTimeout(handshakeTimeout);
    }
    if (current.finished) return;
    await waitForSession(current);
  } catch (error) {
    if (!current.finished) {
      show(error.name === "NotFoundError"
        ? "No iPhone was selected."
        : "Chrome could not open the iPhone’s USB interface. Unlock it, reconnect the cable, and close other apps using the device.");
    }
  } finally {
    clearTimeout(timeout);
    current.device?.mux?.close();
    if (current.device) {
      current.device.onReadError = null;
      try { await current.device.usbDevice.close(); } catch { /* Already disconnected. */ }
    }
    if (session === current) {
      session = undefined;
      start.disabled = false;
    }
  }
}

launch.addEventListener("click", () => {
  const supported = location.protocol === "https:" && MobileDevice.supported();
  if (!session) {
    start.disabled = !supported;
    show(supported
      ? "Connect the iPhone to this computer by USB and unlock it. Keep it on the network that the Sidey host can reach."
      : "Open the HTTPS dashboard in desktop Chrome or Edge to use WebUSB pairing.");
  }
  dialog.showModal();
});

start.addEventListener("click", () => { if (!session) void pair(); });
dialog.addEventListener("close", () => {
  if (session) stop(session, "Pairing cancelled.");
});
