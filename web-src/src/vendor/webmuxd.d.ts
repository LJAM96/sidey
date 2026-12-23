// Minimal typings for the vendored WebUSB mux client (copied from
// web/vendor/webmuxd.js with its LICENSE). Only the surface used by
// UsbPairingPanel is declared.
export interface MuxChannel {
  onData: ((payload: Uint8Array) => void) | null;
  onStateChange: ((state: string) => void) | null;
  write(data: Uint8Array): void;
  close(): void;
}

export interface MuxSession {
  connect(port: number): Promise<MuxChannel>;
  close(): void;
}

export interface MobileDeviceInstance {
  onReadError: ((error: unknown) => void) | null;
  startMux(): Promise<MuxSession>;
  close(): Promise<void>;
  readonly mux: MuxSession | null;
  readonly usbDevice: { close(): Promise<void> };
}

declare const MobileDevice: {
  supported(): boolean;
  selectDevice(): Promise<MobileDeviceInstance>;
};

export default MobileDevice;
