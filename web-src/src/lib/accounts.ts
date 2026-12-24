/**
 * Apple account connect + 2FA prompt flows, ported from the legacy
 * dashboard (web/index.html) against the same endpoints:
 *   POST   /api/v1/admin/apple-accounts/credentials
 *   DELETE /api/v1/admin/apple-accounts/{id}
 *   GET    /api/v1/admin/apple-accounts/2fa-prompts
 *   POST   /api/v1/admin/apple-accounts/2fa-code
 * Validation mirrors the server (internal/api/signing_prompts.go
 * validPromptAnswer) so invalid answers fail client-side first.
 */

export interface AppleAccount {
  id?: string;
  label?: string;
  auth_state?: string;
  last_error?: string | null;
  team_identifier?: string | null;
  registered_app_id_count?: number;
  locked?: boolean;
  failure_count?: number;
  last_auth_at?: string | null;
}

export interface PromptPhone {
  id: number;
  last_two_digits: string;
}

export interface SigningPrompt {
  job_id: string;
  id: string;
  method: string; // "sms" | "trusted_device" | "choose_method" | …
  numbers?: PromptPhone[];
  expires_at?: string;
}

export const PROMPT_MESSAGES: Record<string, string> = {
  sms: "Enter the verification code from your text message",
  trusted_device: "Enter the verification code from your trusted Apple device",
  choose_method: "Choose how Apple should send a verification code",
};

export function promptMessage(prompt: SigningPrompt): string {
  return PROMPT_MESSAGES[prompt.method] ?? "Apple verification";
}

export function validateConnectForm(
  appleId: string,
  password: string,
): { ok: true } | { ok: false; error: string } {
  if (!appleId.trim()) return { ok: false, error: "Apple ID is required" };
  if (!password.trim()) return { ok: false, error: "Apple password is required" };
  return { ok: true };
}

/** Mirrors server-side validPromptAnswer exactly. */
export function validatePromptAnswer(prompt: SigningPrompt, answer: string): boolean {
  if (answer === "cancel" || answer === "d") return true;
  if (answer === "r" && prompt.method !== "choose_method") return true;
  if (prompt.method !== "choose_method" && /^\d{6}$/.test(answer)) return true;
  return (prompt.numbers ?? []).some((n) => answer === `p${n.id}`);
}

// --- API calls (fetch injectable for tests) -------------------------------

export interface FetchResponse {
  ok: boolean;
  status: number;
  json(): Promise<unknown>;
  text(): Promise<string>;
}
export type Fetcher = (path: string, init?: RequestInit) => Promise<FetchResponse>;

const defaultFetch: Fetcher = (path, init) =>
  fetch(path, { credentials: "same-origin", ...init }) as Promise<FetchResponse>;

async function errorMessage(res: FetchResponse): Promise<string> {
  try {
    const body = (await res.json()) as { error?: string };
    if (body?.error) return body.error;
  } catch {}
  return `HTTP ${res.status}`;
}

/** What the stored sign-in state means to the person looking at it. */
export function accountStatus(acc: AppleAccount): string {
  switch (acc.auth_state) {
    case "authenticated":
      return "Signed in";
    case "authenticating":
      return "Signing in… Apple may send you a code";
    case "sign_in_failed":
      return `Sign-in failed. ${acc.last_error ?? ""} Connect the account again to retry.`.replace(/ {2,}/g, " ");
    default:
      return "Not signed in";
  }
}

export async function connectAccount(
  appleId: string,
  password: string,
  fetcher: Fetcher = defaultFetch,
): Promise<void> {
  const res = await fetcher("/api/v1/admin/apple-accounts/credentials", {
    method: "POST",
    headers: { "Content-Type": "application/json" },
    body: JSON.stringify({ apple_id: appleId.trim(), apple_password: password }),
  });
  if (!res.ok) throw new Error(await errorMessage(res));
}

export async function deleteAccount(
  id: string,
  fetcher: Fetcher = defaultFetch,
): Promise<void> {
  const res = await fetcher(`/api/v1/admin/apple-accounts/${encodeURIComponent(id)}`, {
    method: "DELETE",
  });
  if (!res.ok) throw new Error(await errorMessage(res));
}

export async function fetchSigningPrompts(
  fetcher: Fetcher = defaultFetch,
): Promise<SigningPrompt[]> {
  const res = await fetcher("/api/v1/admin/apple-accounts/2fa-prompts");
  if (!res.ok) return [];
  const body = (await res.json()) as { prompts?: SigningPrompt[] };
  return body.prompts ?? [];
}

export async function submitPromptAnswer(
  prompt: SigningPrompt,
  answer: string,
  fetcher: Fetcher = defaultFetch,
): Promise<void> {
  const res = await fetcher("/api/v1/admin/apple-accounts/2fa-code", {
    method: "POST",
    headers: { "Content-Type": "application/json" },
    body: JSON.stringify({
      job_id: prompt.job_id,
      prompt_id: prompt.id,
      two_factor_code: answer,
    }),
  });
  if (!res.ok) throw new Error(await errorMessage(res));
}
