<script lang="ts">
  import MobileDevice, { type MuxChannel, type MuxSession } from "../vendor/webmuxd.js";
  import { decodeUsbFrame, encodeUsbFrame, USB_MAX_PAYLOAD } from "../lib/pairing";

  // Ported from web/usb-pairing.js: WebUSB device -> mux -> WebSocket
  // relay to the host pairing socket (/api/v1/admin/usb-pairing).
  let { onChanged }: { onChanged: () => void } = $props();

  let dialogEl = $state<HTMLDialogElement | null>(null);
  let status = $state("");
  let supported = $state(false);
  let running = $state(false);

  interface Session {
    channels: Map<number, MuxChannel>;
    mux: MuxSession | null;
    socket: WebSocket | null;
    abort: AbortController;
    finished: boolean;
    device: {
      onReadError: ((e: unknown) => void) | null;
      startMux(): Promise<unknown>;
      close(): Promise<void>;
      usbDevice: { close(): Promise<void> };
    } | null;
  }
  let session: Session | null = null;

  const decoder = new TextDecoder();

  function show(message: string) {
    status = message;
  }

  function stop(current: Session, message: string) {
    if (session !== current) return;
    current.finished = true;
    current.abort.abort();
    current.socket?.close();
    show(message);
  }

  function send(current: Session, type: string, channel: number, payload: Uint8Array = new Uint8Array()) {
    if (current.finished || current.socket?.readyState !== WebSocket.OPEN) return;
    if (current.socket.bufferedAmount > 1024 * 1024) {
      stop(current, "The USB connection stalled. Close this window and try again.");
      return;
    }
    current.socket.send(encodeUsbFrame(type, channel, payload));
  }

  async function openChannel(current: Session, id: number, port: number) {
    try {
      const channel = await current.mux!.connect(port);
      if (current.finished) {
        channel.close();
        return;
      }
      current.channels.set(id, channel);
      channel.onData = (payload) => {
        for (let offset = 0; offset < payload.length; offset += USB_MAX_PAYLOAD) {
          send(current, "D", id, payload.subarray(offset, offset + USB_MAX_PAYLOAD));
        }
      };
      channel.onStateChange = (state) => {
        if ((state === "closed" || state === "refused") && current.channels.delete(id)) {
          send(current, "C", id);
        }
      };
      send(current, "A", id);
    } catch {
      send(current, "C", id);
    }
  }

  function receive(current: Session, data: unknown) {
    if (session !== current || current.finished) return;
    if (!(data instanceof ArrayBuffer)) return;
    const frame = decodeUsbFrame(data);
    if (!frame) {
      stop(current, "Sidey received an invalid pairing response.");
      return;
    }
    const { kind, channel: id, payload } = frame;
    const channel = current.channels.get(id);
    if (kind === "O" && id !== 0 && payload.length === 2 && !channel) {
      void openChannel(current, id, (payload[0] << 8) | payload[1]);
    } else if (kind === "D" && channel) {
      channel.write(payload);
    } else if (kind === "C" && channel) {
      current.channels.delete(id);
      channel.close();
    } else if (id === 0 && kind === "S") {
      show(decoder.decode(payload));
    } else if (id === 0 && (kind === "E" || kind === "F")) {
      stop(current, decoder.decode(payload));
    }
  }

  function waitForSession(current: Session): Promise<void> {
    const url = new URL("/api/v1/admin/usb-pairing", location.origin);
    url.protocol = "wss:";
    const ws = (current.socket = new WebSocket(url));
    ws.binaryType = "arraybuffer";
    ws.addEventListener("message", (event) => receive(current, event.data));
    return new Promise((resolve) => {
      ws.addEventListener(
        "close",
        () => {
          if (!current.finished) {
            show("The pairing session ended. Make sure the host pairing socket is enabled, then try again.");
          }
          resolve();
        },
        { once: true },
      );
    });
  }

  async function pair() {
    const current: Session = {
      channels: new Map(),
      mux: null,
      socket: null,
      abort: new AbortController(),
      finished: false,
      device: null,
    };
    session = current;
    running = true;
    const timeout = setTimeout(
      () => stop(current, "Pairing timed out. Try again with the iPhone unlocked."),
      200_000,
    );
    show("Select your iPhone in the USB chooser.");
    try {
      const device = (await MobileDevice.selectDevice()) as unknown as Session["device"];
      current.device = device;
      if (current.finished || !device) return;
      device.onReadError = () =>
        stop(current, "The USB connection ended. Reconnect the iPhone and try again.");
      show("Opening the iPhone’s USB connection…");
      const disconnected = new Promise<never>((_, reject) => {
        current.abort.signal.addEventListener("abort", () => reject(new Error("USB session closed")), {
          once: true,
        });
      });
      const handshakeTimeout = setTimeout(() => current.abort.abort(), 10_000);
      try {
        current.mux = (await Promise.race([
          device.startMux(),
          disconnected,
        ])) as unknown as MuxSession;
      } finally {
        clearTimeout(handshakeTimeout);
      }
      if (current.finished) return;
      await waitForSession(current);
      onChanged();
    } catch (error) {
      if (!current.finished) {
        show(
          error instanceof Error && error.name === "NotFoundError"
            ? "No iPhone was selected."
            : "Chrome could not open the iPhone’s USB interface. Unlock it, reconnect the cable, and close other apps using the device.",
        );
      }
    } finally {
      clearTimeout(timeout);
      try {
        await current.device?.close();
      } catch {}
      if (session === current) {
        session = null;
        running = false;
      }
    }
  }

  function open() {
    supported = location.protocol === "https:" && MobileDevice.supported();
    if (!session) {
      show(
        supported
          ? "Connect the iPhone to this computer by USB and unlock it. Keep it on the network that the Sidey host can reach."
          : "Open the HTTPS dashboard in desktop Chrome or Edge to use WebUSB pairing.",
      );
    }
    dialogEl?.showModal();
  }
</script>

<button class="btn" onclick={open}>Pair iPhone over USB</button>

<dialog bind:this={dialogEl} onclose={() => session && stop(session, "Pairing cancelled.")}>
  <h2>Pair iPhone over USB</h2>
  <p role="status">{status}</p>
  <div class="row">
    <button class="btn-primary" disabled={running || !supported} onclick={() => void pair()}>
      Start pairing
    </button>
    <button class="btn" onclick={() => dialogEl?.close()}>Close</button>
  </div>
</dialog>

<style>
  dialog {
    border: 1px solid #e5e7eb;
    border-radius: 12px;
    padding: 20px 24px;
    width: min(calc(100% - 32px), 480px);
  }
  dialog::backdrop { background: rgba(0, 0, 0, 0.55); }
  h2 { font-size: 16px; margin-top: 0; }
  .row { display: flex; gap: 8px; }
  .btn { border: 1px solid #d1d5db; background: #fff; border-radius: 8px; padding: 5px 12px; font-size: 13px; cursor: pointer; }
  .btn-primary { background: #2563eb; border: 1px solid #2563eb; color: #fff; border-radius: 8px; padding: 6px 14px; cursor: pointer; }
  .btn-primary:disabled { opacity: 0.6; }
</style>
