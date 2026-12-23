/**
 * Device pairing write flows, ported from the legacy dashboard:
 *   POST /api/v1/admin/devices                       (manual register)
 *   GET  /api/v1/admin/tvos/pairing/devices          (Apple TV discovery)
 *   POST /api/v1/admin/tvos/pairing                  (Apple TV PIN pairing)
 *   POST /api/v1/admin/pairing-codes                 (iOS companion code)
 *   GET  /api/v1/admin/device-tokens                 (companion tokens)
 *   DELETE /api/v1/admin/device-tokens/{id}          (revoke token)
 * Plus the pure WebUSB pairing-frame helpers used by UsbPairingPanel
 * (wire format of web/usb-pairing.js: 1 type byte + 1 channel byte).
 */

import type { Fetcher, FetchResponse } from "./accounts";

const defaultFetch: Fetcher = (path, init) =>
  fetch(path, { credentials: "same-origin", ...init }) as Promise<FetchResponse>;

async function errorMessage(res: FetchResponse): Promise<string> {
  try {
    const body = (await res.json()) as { error?: string };
    if (body?.error) return body.error;
  } catch {}
  return `HTTP ${res.status}`;
}

function jsonInit(body: unknown): RequestInit {
  return {
    method: "POST",
    headers: { "Content-Type": "application/json" },
    body: JSON.stringify(body),
  };
}

// --- Apple TV --------------------------------------------------------------

export interface TvosDiscovered {
  name?: string;
  addresses?: string[];
  port?: number;
  identifier?: string;
}

export function validateTvosPin(pin: string): boolean {
  return /^\d{6}$/.test(pin.trim());
}

export type TvosPairInput = {
  address: string;
  port: number;
  pin: string;
  identifier: string;
  name: string;
  model: string;
};

export type TvosPairPayload = {
  address: string;
  port: number;
  pin: string;
  identifier: string;
  name: string;
  model: string;
};

/** Validate + normalize form state into the pairing request body. */
export function buildTvosPairPayload(
  input: TvosPairInput,
): { ok: true; payload: TvosPairPayload } | { ok: false; error: string } {
  const address = input.address.trim();
  if (!address) return { ok: false, error: "Enter the Apple TV address." };
  const port = Number(input.port) || 49152;
  if (!Number.isInteger(port) || port < 1 || port > 65535) {
    return { ok: false, error: "Port must be between 1 and 65535." };
  }
  if (!validateTvosPin(input.pin)) {
    return { ok: false, error: "Enter the 6-digit PIN shown on the TV." };
  }
  return {
    ok: true,
    payload: {
      address,
      port,
      pin: input.pin.trim(),
      identifier: input.identifier.trim(),
      name: input.name.trim(),
      model: input.model.trim(),
    },
  };
}

export function discoveredLabel(dev: TvosDiscovered): string {
  return `${dev.name || "Apple TV"} (${dev.addresses?.[0] || "no address"}:${dev.port ?? 49152})`;
}

export async function discoverTvos(
  fetcher: Fetcher = defaultFetch,
): Promise<TvosDiscovered[]> {
  const res = await fetcher("/api/v1/admin/tvos/pairing/devices");
  if (!res.ok) throw new Error(await errorMessage(res));
  const body = (await res.json()) as { devices?: TvosDiscovered[] };
  return body.devices ?? [];
}

export async function pairTvos(
  payload: TvosPairPayload,
  fetcher: Fetcher = defaultFetch,
): Promise<{ identifier?: string; device_name?: string }> {
  const res = await fetcher("/api/v1/admin/tvos/pairing", jsonInit(payload));
  if (!res.ok) throw new Error(await errorMessage(res));
  return (await res.json()) as { identifier?: string; device_name?: string };
}

// --- Manual device registration -------------------------------------------

export type ManualDeviceInput = {
  name: string;
  platform: string;
  model: string;
  udid: string;
  osVersion: string;
};

export function validateManualDevice(
  input: ManualDeviceInput,
): { ok: true } | { ok: false; error: string } {
  if (!input.udid.trim()) return { ok: false, error: "UDID is required" };
  return { ok: true };
}

export async function createDevice(
  input: ManualDeviceInput,
  fetcher: Fetcher = defaultFetch,
): Promise<void> {
  const res = await fetcher(
    "/api/v1/admin/devices",
    jsonInit({
      device_name: input.name.trim(),
      platform: input.platform,
      model: input.model.trim(),
      udid: input.udid.trim(),
      os_version: input.osVersion.trim(),
      pairing_status: "paired",
    }),
  );
  if (!res.ok) throw new Error(await errorMessage(res));
}

// --- iOS companion pairing codes + tokens ---------------------------------
// NOTE: the server accepts exactly ONE scope per pairing code
// (internal/api/pairing_codes.go). The legacy UI's "read,control"
// combined option therefore always failed against the current server;
// the port offers a single-scope select instead.

export type TokenScope = "read" | "control";

export function buildPairingPayload(origin: string, code: string): string {
  return JSON.stringify({ v: 2, url: origin, code });
}

export async function createPairingCode(
  name: string,
  scope: TokenScope,
  fetcher: Fetcher = defaultFetch,
): Promise<{ code: string; expires_in?: number }> {
  const res = await fetcher(
    "/api/v1/admin/pairing-codes",
    jsonInit({ name: name.trim() || "iOS app", scopes: [scope] }),
  );
  if (!res.ok) throw new Error(await errorMessage(res));
  return (await res.json()) as { code: string; expires_in?: number };
}

export interface DeviceToken {
  id: string;
  name: string;
  scopes?: string[];
  revoked_at?: string | null;
}

export async function listDeviceTokens(
  fetcher: Fetcher = defaultFetch,
): Promise<DeviceToken[]> {
  const res = await fetcher("/api/v1/admin/device-tokens");
  if (!res.ok) throw new Error(await errorMessage(res));
  const body = (await res.json()) as { tokens?: DeviceToken[] };
  return body.tokens ?? [];
}

export async function revokeDeviceToken(
  id: string,
  fetcher: Fetcher = defaultFetch,
): Promise<void> {
  const res = await fetcher(`/api/v1/admin/device-tokens/${encodeURIComponent(id)}`, {
    method: "DELETE",
  });
  if (!res.ok) throw new Error(await errorMessage(res));
}

// --- WebUSB pairing frames --------------------------------------------------
// Wire format (web/usb-pairing.js): [type byte][channel byte][payload…],
// payloads capped at 64 KiB per frame.

export const USB_MAX_PAYLOAD = 64 * 1024;

export function encodeUsbFrame(
  type: string,
  channel: number,
  payload: Uint8Array = new Uint8Array(),
): Uint8Array {
  const frame = new Uint8Array(2 + payload.length);
  frame[0] = type.charCodeAt(0);
  frame[1] = channel;
  frame.set(payload, 2);
  return frame;
}

export interface UsbFrame {
  kind: string;
  channel: number;
  payload: Uint8Array;
}

/** Parse one frame; null when malformed (mirrors legacy bounds checks). */
export function decodeUsbFrame(data: ArrayBuffer): UsbFrame | null {
  if (data.byteLength < 2 || data.byteLength > USB_MAX_PAYLOAD + 2) return null;
  const frame = new Uint8Array(data);
  return {
    kind: String.fromCharCode(frame[0]),
    channel: frame[1],
    payload: frame.subarray(2),
  };
}
