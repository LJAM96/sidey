import { describe, expect, it, vi } from "vitest";
import {
  buildPairingPayload,
  createPairingCode,
  decodeUsbFrame,
  discoveredLabel,
  encodeUsbFrame,
  finishTvosPairing,
  startTvosPairing,
  USB_MAX_PAYLOAD,
  validateManualDevice,
  validateTvosPin,
} from "./pairing";
import type { Fetcher, FetchResponse } from "./accounts";

function fakeResponse(overrides: Partial<FetchResponse> = {}): FetchResponse {
  return {
    ok: true,
    status: 200,
    json: async () => ({}),
    text: async () => "",
    ...overrides,
  };
}

describe("tvOS pairing validation", () => {
  it("PIN must be exactly six digits", () => {
    expect(validateTvosPin("123456")).toBe(true);
    expect(validateTvosPin("12345")).toBe(false);
    expect(validateTvosPin("12345a")).toBe(false);
    expect(validateTvosPin(" 123456 ")).toBe(true);
  });

  it("starts without a PIN, then finishes that session with it", async () => {
    const replies = [{ status: "pin_required", session: "s1" }, { status: "paired", device_name: "Bedroom" }];
    const fetcher = vi.fn(async () => {
      const reply = replies.shift();
      return fakeResponse({ json: async () => reply });
    }) as unknown as Fetcher;
    const started = await startTvosPairing(" 100.64.1.9 ", fetcher);
    const done = await finishTvosPairing(started.session!, " 123456 ", fetcher);
    expect(done.device_name).toBe("Bedroom");
    const calls = (fetcher as any).mock.calls.map(([path, init]: any) => [path, JSON.parse(init.body)]);
    expect(calls).toEqual([
      ["/api/v1/admin/tvos/pairing/start", { address: "100.64.1.9" }],
      ["/api/v1/admin/tvos/pairing", { session: "s1", pin: "123456" }],
    ]);
  });

  it("rejects a missing address or a malformed PIN before contacting the server", async () => {
    const fetcher = vi.fn() as unknown as Fetcher;
    await expect(startTvosPairing(" ", fetcher)).rejects.toThrow("address");
    await expect(finishTvosPairing("s1", "12", fetcher)).rejects.toThrow("6-digit");
    expect(fetcher).not.toHaveBeenCalled();
  });

  it("discovered label shows name and address", () => {
    expect(discoveredLabel({ name: "TV", addresses: ["10.0.0.2"] })).toBe("TV (10.0.0.2)");
    expect(discoveredLabel({})).toBe("Apple TV (no address)");
  });
});

describe("manual device + pairing code", () => {
  it("manual device requires UDID", () => {
    expect(validateManualDevice({ name: "", platform: "ios", model: "", udid: "", osVersion: "" }).ok).toBe(false);
    expect(validateManualDevice({ name: "", platform: "ios", model: "", udid: "U1", osVersion: "" }).ok).toBe(true);
  });

  it("pairing payload matches companion v2 format", () => {
    expect(buildPairingPayload("https://sidey.example.com", "CODE")).toBe(
      JSON.stringify({ v: 2, url: "https://sidey.example.com", code: "CODE" }),
    );
  });

  it("createPairingCode sends exactly one scope (server contract)", async () => {
    const fetcher = vi.fn(async () =>
      fakeResponse({ json: async () => ({ code: "abc", expires_in: 300 }) }),
    ) as unknown as Fetcher;
    const out = await createPairingCode("Phone", "control", fetcher);
    expect(out.code).toBe("abc");
    const body = JSON.parse((fetcher as any).mock.calls[0][1].body);
    expect(body).toEqual({ name: "Phone", scopes: ["control"] });
  });
});

describe("USB pairing frames", () => {
  it("encode/decode round-trips", () => {
    const frame = encodeUsbFrame("D", 3, new Uint8Array([1, 2, 3]));
    expect(frame).toHaveLength(5);
    const decoded = decodeUsbFrame(frame.buffer as ArrayBuffer);
    expect(decoded?.kind).toBe("D");
    expect(decoded?.channel).toBe(3);
    expect([...(decoded?.payload ?? [])]).toEqual([1, 2, 3]);
  });

  it("rejects undersized and oversized frames", () => {
    expect(decodeUsbFrame(new ArrayBuffer(1))).toBeNull();
    expect(decodeUsbFrame(new ArrayBuffer(USB_MAX_PAYLOAD + 3))).toBeNull();
    expect(decodeUsbFrame(new ArrayBuffer(USB_MAX_PAYLOAD + 2))).not.toBeNull();
  });
});
