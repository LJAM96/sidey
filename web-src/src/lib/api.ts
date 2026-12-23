import type { TableResponse } from "./types";

export class ApiError extends Error {
  status: number;
  constructor(status: number, message: string) {
    super(message);
    this.status = status;
  }
}

/** Same-origin fetch; the dashboard session cookie authenticates it. */
export async function apiFetch(path: string, init?: RequestInit): Promise<Response> {
  return fetch(path, {
    credentials: "same-origin",
    headers: { "Content-Type": "application/json", ...(init?.headers ?? {}) },
    ...init,
  });
}

export async function fetchTable<T>(path: string): Promise<T[]> {
  const res = await apiFetch(path);
  if (res.status === 401) throw new ApiError(401, "unauthorized");
  if (!res.ok) throw new ApiError(res.status, `${path} -> ${res.status}`);
  const body = (await res.json()) as TableResponse<T>;
  return body.rows ?? [];
}

export async function fetchStatus<T>(path: string): Promise<T> {
  const res = await apiFetch(path);
  if (res.status === 401) throw new ApiError(401, "unauthorized");
  if (!res.ok) throw new ApiError(res.status, `${path} -> ${res.status}`);
  return (await res.json()) as T;
}

/** Exchange an admin API key for the dashboard session cookie. */
export async function signIn(apiKey: string): Promise<void> {
  const res = await fetch("/api/v1/dashboard/session", {
    method: "POST",
    credentials: "same-origin",
    headers: {
      "Content-Type": "application/json",
      Authorization: `Bearer ${apiKey}`,
    },
  });
  if (!res.ok) throw new ApiError(res.status, `sign-in failed (${res.status})`);
}

export async function triggerRefresh(deploymentId: string): Promise<void> {
  const res = await apiFetch("/api/v1/admin/refresh", {
    method: "POST",
    body: JSON.stringify({ deployment_id: deploymentId, reason: "manual" }),
  });
  if (!res.ok) throw new ApiError(res.status, `refresh failed (${res.status})`);
}

const SIGNED_OUT = "sidey-dashboard-signed-out";

/** Remember an explicit sign-out so the next load does not undo it. */
export function rememberSignedOut(signedOut: boolean): void {
  try {
    if (signedOut) sessionStorage.setItem(SIGNED_OUT, "1");
    else sessionStorage.removeItem(SIGNED_OUT);
  } catch {}
}

function wasSignedOut(): boolean {
  try {
    return sessionStorage.getItem(SIGNED_OUT) !== null;
  } catch {
    return false;
  }
}

/** Whether this connection arrived through Tailscale as the allowed user. */
export async function tailscaleAvailable(): Promise<boolean> {
  try {
    const res = await fetch("/api/v1/config", { credentials: "same-origin" });
    return res.ok && (await res.json()).tailscale_sign_in === true;
  } catch {
    return false;
  }
}

/** Start a session from the Tailscale identity; no key involved. */
export async function signInWithTailscale(): Promise<void> {
  const res = await fetch("/api/v1/dashboard/session", {
    method: "POST",
    credentials: "same-origin",
  });
  if (!res.ok) throw new ApiError(res.status, "Tailscale sign-in failed. Check that Tailscale is connected.");
  rememberSignedOut(false);
}

/** Sign in without asking, unless the user signed out in this tab. */
export async function autoSignIn(): Promise<boolean> {
  if (wasSignedOut() || !(await tailscaleAvailable())) return false;
  try {
    await signInWithTailscale();
    return true;
  } catch {
    return false;
  }
}
