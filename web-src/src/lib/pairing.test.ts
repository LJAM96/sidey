import { describe, expect, it, vi } from "vitest";
import {
  buildPairingPayload,
  buildTvosPairPayload,
  createPairingCode,
  decodeUsbFrame,
  discoveredLabel,
  encodeUsbFrame,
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

  it("payload requires address and valid port, defaults 49152", () => {
    const base = { address: "100.64.1.9", port: 0, pin: "123456", identifier: "", name: "", model: "" };
    const ok = buildTvosPairPayload(base);
    expect(ok.ok).toBe(true);
    if (ok.ok) expect(ok.payload.port).toBe(49152);
    expect(buildTvosPairPayload({ ...base, address: " " }).ok).toBe(false);
    expect(buildTvosPairPayload({ ...base, pin: "1" }).ok).toBe(false);
    expect(buildTvosPairPayload({ ...base, port: 70000 }).ok).toBe(false);
  });

  it("discovered label formats name/address:port", () => {
    expect(discoveredLabel({ name: "TV", addresses: ["10.0.0.2"], port: 6000 })).toBe("TV (10.0.0.2:6000)");
    expect(discoveredLabel({})).toBe("Apple TV (no address:49152)");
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
