import { afterEach, beforeEach, expect, test, vi } from "vitest";
import { autoSignIn, rememberSignedOut } from "./api";

const requests: string[] = [];
let tailscale = true;

beforeEach(() => {
  const store = new Map<string, string>();
  vi.stubGlobal("sessionStorage", {
    getItem: (k: string) => store.get(k) ?? null,
    setItem: (k: string, v: string) => void store.set(k, v),
    removeItem: (k: string) => void store.delete(k),
  });
  requests.length = 0;
  tailscale = true;
  vi.stubGlobal("fetch", async (path: string, init?: RequestInit) => {
    requests.push(`${init?.method ?? "GET"} ${path}`);
    expect(new Headers(init?.headers).has("Authorization")).toBe(false);
    if (path === "/api/v1/config") return Response.json({ tailscale_sign_in: tailscale });
    return new Response(null, { status: 204 });
  });
});
afterEach(() => vi.unstubAllGlobals());

test("signs in with the Tailscale identity and no key", async () => {
  expect(await autoSignIn()).toBe(true);
  expect(requests).toEqual(["GET /api/v1/config", "POST /api/v1/dashboard/session"]);
});

test("does not attempt a session without a Tailscale identity", async () => {
  tailscale = false;
  expect(await autoSignIn()).toBe(false);
  expect(requests).toEqual(["GET /api/v1/config"]);
});

test("an explicit sign-out is respected", async () => {
  rememberSignedOut(true);
  expect(await autoSignIn()).toBe(false);
  expect(requests).toEqual([]);
});
