import { describe, expect, it, vi } from "vitest";
import {
  connectAccount,
  deleteAccount,
  fetchSigningPrompts,
  promptMessage,
  submitPromptAnswer,
  validateConnectForm,
  validatePromptAnswer,
  type Fetcher,
  type FetchResponse,
  type SigningPrompt,
} from "./accounts";

const prompt: SigningPrompt = {
  job_id: "job-1",
  id: "prompt-1",
  method: "sms",
  numbers: [{ id: 7, last_two_digits: "42" }],
};

function fakeResponse(overrides: Partial<FetchResponse> = {}): FetchResponse {
  return {
    ok: true,
    status: 200,
    json: async () => ({}),
    text: async () => "",
    ...overrides,
  };
}

describe("validateConnectForm", () => {
  it("requires both fields", () => {
    expect(validateConnectForm("", "x").ok).toBe(false);
    expect(validateConnectForm("a@b.c", "").ok).toBe(false);
    expect(validateConnectForm("a@b.c", "pw").ok).toBe(true);
  });
});

describe("validatePromptAnswer (mirrors server validPromptAnswer)", () => {
  it("accepts six-digit codes outside choose_method", () => {
    expect(validatePromptAnswer(prompt, "123456")).toBe(true);
    expect(validatePromptAnswer({ ...prompt, method: "choose_method" }, "123456")).toBe(false);
  });

  it("accepts method shortcuts and listed phones", () => {
    expect(validatePromptAnswer(prompt, "d")).toBe(true);
    expect(validatePromptAnswer(prompt, "r")).toBe(true);
    expect(validatePromptAnswer({ ...prompt, method: "choose_method" }, "r")).toBe(false);
    expect(validatePromptAnswer(prompt, "p7")).toBe(true);
    expect(validatePromptAnswer(prompt, "p99")).toBe(false);
    expect(validatePromptAnswer(prompt, "cancel")).toBe(true);
  });

  it("rejects junk", () => {
    expect(validatePromptAnswer(prompt, "12ab56")).toBe(false);
    expect(validatePromptAnswer(prompt, "")).toBe(false);
  });

  it("messages per method", () => {
    expect(promptMessage(prompt)).toContain("text message");
    expect(promptMessage({ ...prompt, method: "choose_method" })).toContain("Choose");
    expect(promptMessage({ ...prompt, method: "mystery" })).toBe("Apple verification");
  });
});

describe("account API calls", () => {
  it("connectAccount posts trimmed apple_id", async () => {
    const fetcher = vi.fn(async () => fakeResponse()) as unknown as Fetcher;
    await connectAccount("  a@b.c ", "secret", fetcher);
    expect(fetcher).toHaveBeenCalledWith(
      "/api/v1/admin/apple-accounts/credentials",
      expect.objectContaining({ method: "POST" }),
    );
    const body = JSON.parse((fetcher as any).mock.calls[0][1].body);
    expect(body).toEqual({ apple_id: "a@b.c", apple_password: "secret" });
  });

  it("connectAccount surfaces server error", async () => {
    const fetcher = (async () =>
      fakeResponse({ ok: false, status: 400, json: async () => ({ error: "bad creds" }) })) as Fetcher;
    await expect(connectAccount("a@b.c", "x", fetcher)).rejects.toThrow("bad creds");
  });

  it("submitPromptAnswer sends job/prompt ids", async () => {
    const fetcher = vi.fn(async () => fakeResponse()) as unknown as Fetcher;
    await submitPromptAnswer(prompt, "123456", fetcher);
    const body = JSON.parse((fetcher as any).mock.calls[0][1].body);
    expect(body).toEqual({ job_id: "job-1", prompt_id: "prompt-1", two_factor_code: "123456" });
  });

  it("fetchSigningPrompts returns [] on failure", async () => {
    const fetcher = (async () => fakeResponse({ ok: false, status: 500 })) as Fetcher;
    await expect(fetchSigningPrompts(fetcher)).resolves.toEqual([]);
  });

  it("deleteAccount encodes id", async () => {
    const fetcher = vi.fn(async () => fakeResponse()) as unknown as Fetcher;
    await deleteAccount("id/with space", fetcher);
    expect(fetcher).toHaveBeenCalledWith(
      "/api/v1/admin/apple-accounts/id%2Fwith%20space",
      expect.objectContaining({ method: "DELETE" }),
    );
  });
});
