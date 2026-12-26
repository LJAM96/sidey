/**
 * LiveContainer runtime install / certificate flows and GitHub
 * update-source management, ported from the legacy dashboard against:
 *   POST   /api/v1/admin/livecontainer/install
 *   POST   /api/v1/admin/livecontainer/push-p12
 *   GET    /api/v1/admin/apple-accounts/{id}/certificate/download
 *   PATCH  /api/v1/admin/deployments/{id}/auto-update
 *   PUT|DELETE /api/v1/admin/deployments/{id}/github-source
 *   POST   /api/v1/admin/store/sources
 * Validation mirrors the Go handlers (github_updates.go regexes,
 * deployment_updates.go catalog-source rule).
 */

import type { Fetcher, FetchResponse } from "./accounts";
import type { DeviceRow } from "./types";

const defaultFetch: Fetcher = (path, init) =>
  fetch(path, { credentials: "same-origin", ...init }) as Promise<FetchResponse>;

async function errorMessage(res: FetchResponse): Promise<string> {
  try {
    const body = (await res.json()) as { error?: string };
    if (body?.error) return body.error;
  } catch {}
  return `HTTP ${res.status}`;
}

function jsonInit(body: unknown, method = "POST"): RequestInit {
  return {
    method,
    headers: { "Content-Type": "application/json" },
    body: JSON.stringify(body),
  };
}

// --- LiveContainer runtime install -----------------------------------------

export function buildLcInstallPayload(deviceId: string, appleId: string): Record<string, string> {
  return { device_id: deviceId, apple_id: appleId };
}

export async function installLiveContainer(
  deviceId: string,
  appleId: string,
  fetcher: Fetcher = defaultFetch,
): Promise<void> {
  const res = await fetcher(
    "/api/v1/admin/livecontainer/install",
    jsonInit(buildLcInstallPayload(deviceId, appleId)),
  );
  if (!res.ok) throw new Error(await errorMessage(res));
}

// --- Certificate (.p12) export + push ---------------------------------------

/** Legacy filename derivation: sanitized label, Content-Disposition wins. */
export function p12Filename(label: string | undefined, disposition: string | null): string {
  const m = disposition?.match(/filename="?([^";]+)"?/i);
  if (m) return m[1];
  return `${(label || "certificate").replace(/[^a-zA-Z0-9-_]/g, "_")}.p12`;
}

/** Legacy device choice for p12 push: non-tvOS devices only. */
export function p12TargetDevices(devices: DeviceRow[]): DeviceRow[] {
  return devices.filter((d) => (d.platform ?? "").toLowerCase() !== "tvos");
}

export function buildP12PushPayload(accountId: string, deviceId: string): Record<string, string> {
  return { apple_account_id: accountId, device_id: deviceId };
}

export interface P12PushResponse {
  password?: string;
  filename?: string;
  job_id?: string;
}

/** Success copy mirroring the legacy alerts. */
export function p12PushMessage(data: P12PushResponse): string {
  if (data.password) {
    return `Certificate .p12 sent to your iPhone!\n\nFile: ${data.filename || "certificate.p12"}\nPassword to enter in LiveContainer (Settings → Certificates → Import):\n\n  ${data.password}\n\nThe transfer runs in the background; refresh in ~30s to confirm.`;
  }
  return `Certificate .p12 push queued (job ${data.job_id || ""}). Transfer runs in the background; refresh in ~30s to confirm.`;
}

export function p12ExportMessage(password: string): string {
  return `Certificate exported!\n\nTo use it in LiveContainer (JIT-less mode) on your iPhone:\n1. Open LiveContainer → Settings → Certificates → Import\n2. Pick this .p12 file and enter the password:\n\n  ${password}`;
}

export async function pushP12(
  accountId: string,
  deviceId: string,
  fetcher: Fetcher = defaultFetch,
): Promise<P12PushResponse> {
  const res = await fetcher(
    "/api/v1/admin/livecontainer/push-p12",
    jsonInit(buildP12PushPayload(accountId, deviceId)),
  );
  if (!res.ok) throw new Error(await errorMessage(res));
  return (await res.json().catch(() => ({}))) as P12PushResponse;
}

export interface CertDownloadResponse {
  ok: boolean;
  status: number;
  headers: { get(name: string): string | null };
  blob(): Promise<Blob>;
  json(): Promise<unknown>;
}
export type CertFetcher = (path: string, init?: RequestInit) => Promise<CertDownloadResponse>;

export interface CertificateDownload {
  blob: Blob;
  filename: string;
  password: string;
}

/**
 * Download a signing certificate (.p12). Mirrors legacy handling:
 * JSON bodies are errors even with 200-ish flows; the password rides
 * in the X-P12-Password header.
 */
export async function downloadCertificate(
  accountId: string,
  label: string | undefined,
  fetcher: CertFetcher = (path, init) =>
    fetch(path, { credentials: "same-origin", ...init }) as Promise<CertDownloadResponse>,
): Promise<CertificateDownload> {
  const res = await fetcher(
    `/api/v1/admin/apple-accounts/${encodeURIComponent(accountId)}/certificate/download`,
  );
  const contentType = res.headers.get("Content-Type") ?? "";
  if (!res.ok || contentType === "application/json") {
    let msg = `Failed to export signing certificate (HTTP ${res.status}).`;
    try {
      const err = (await res.json()) as { error?: string };
      if (err?.error) msg = err.error;
    } catch {}
    throw new Error(msg);
  }
  const filename = p12Filename(label, res.headers.get("Content-Disposition"));
  return {
    blob: await res.blob(),
    filename,
    password: res.headers.get("X-P12-Password") ?? "",
  };
}

// --- GitHub update sources + auto-update ------------------------------------

// Mirrors internal/api/github_updates.go.
const GITHUB_REPO_PATTERN = /^[A-Za-z0-9][A-Za-z0-9-]{0,38}\/[A-Za-z0-9_.-]{1,100}$/;
const GITHUB_ASSET_PATTERN = /^[A-Za-z0-9_. *?-]{1,180}[.]ipa$/;

export function normalizeGithubRepo(input: string): string {
  return input
    .trim()
    .replace(/^https?:\/\/(www\.)?github\.com\//i, "")
    .replace(/[?#].*$/, "")
    .split("/")
    .slice(0, 2)
    .join("/")
    .replace(/\.git$/, "")
    .toLowerCase();
}

export function validateGithubSource(
  repository: string,
  assetPattern: string,
): { ok: true; repository: string; assetPattern: string } | { ok: false; error: string } {
  const repo = normalizeGithubRepo(repository);
  const pattern = assetPattern.trim();
  if (
    !GITHUB_REPO_PATTERN.test(repo) ||
    repo.endsWith("/.") ||
    repo.endsWith("/..") ||
    !GITHUB_ASSET_PATTERN.test(pattern.toLowerCase())
  ) {
    return {
      ok: false,
      error: "Enter a GitHub owner/repository and an IPA filename or pattern",
    };
  }
  return { ok: true, repository: repo, assetPattern: pattern };
}

export interface CatalogSource {
  repository: string;
  asset_pattern: string;
}

/**
 * Legacy setAutoUpdate payload rule: a catalog source is attached only
 * when enabling with a suggested repository present; the server
 * rejects incomplete catalog sources.
 */
export function buildAutoUpdatePayload(input: {
  enabled: boolean;
  repository?: string;
  assetPattern?: string;
}): { enabled: boolean; catalog_source: CatalogSource | null } {
  const catalogSource =
    input.enabled && input.repository
      ? { repository: input.repository, asset_pattern: input.assetPattern ?? "" }
      : null;
  return { enabled: input.enabled, catalog_source: catalogSource };
}

export interface CatalogSuggestionEntry {
  github_repository?: string;
  catalog_github_repository?: string;
  catalog_github_asset_pattern?: string;
}

/**
 * Mirrors the legacy `suggestedRepo` rule: once a deployment has an
 * explicit GitHub source, the auto-update PATCH must not carry a
 * catalog_source (the server only accepts one matching an active
 * catalog suggestion and returns 409 otherwise).
 */
export function autoUpdateCatalogSource(entry: CatalogSuggestionEntry): {
  repository?: string;
  assetPattern?: string;
} {
  if (entry.github_repository) return {};
  return {
    repository: entry.catalog_github_repository || undefined,
    assetPattern: entry.catalog_github_asset_pattern || undefined,
  };
}

export async function setAutoUpdate(
  deploymentId: string,
  payload: { enabled: boolean; catalog_source: CatalogSource | null },
  fetcher: Fetcher = defaultFetch,
): Promise<void> {
  const res = await fetcher(
    `/api/v1/admin/deployments/${encodeURIComponent(deploymentId)}/auto-update`,
    jsonInit(payload, "PATCH"),
  );
  if (!res.ok) throw new Error(await errorMessage(res));
}

export async function saveGithubSource(
  deploymentId: string,
  repository: string,
  assetPattern: string,
  fetcher: Fetcher = defaultFetch,
): Promise<void> {
  const res = await fetcher(
    `/api/v1/admin/deployments/${encodeURIComponent(deploymentId)}/github-source`,
    jsonInit({ repository, asset_pattern: assetPattern }, "PUT"),
  );
  if (!res.ok) throw new Error(await errorMessage(res));
}

export async function removeGithubSource(
  deploymentId: string,
  fetcher: Fetcher = defaultFetch,
): Promise<void> {
  const res = await fetcher(
    `/api/v1/admin/deployments/${encodeURIComponent(deploymentId)}/github-source`,
    { method: "DELETE" },
  );
  if (!res.ok) throw new Error(await errorMessage(res));
}

/** Add a store source (legacy addSourceForm). */
export interface GithubTokenStatus {
  configured: boolean;
  login?: string;
  expires_at?: string;
  /** Connected through a GitHub App rather than a pasted token. */
  app?: boolean;
  /** The GitHub App sign-in ended and must be repeated. */
  reconnect?: boolean;
  needs_install?: boolean;
  client_id?: string;
}

export interface GithubCode {
  user_code: string;
  verification_uri: string;
  interval: number;
}

/**
 * Sign in with a GitHub App: show the code, then ask until it is approved.
 * Resolves to null when `active` turns false.
 */
export async function connectGithub(
  clientId: string,
  onCode: (code: GithubCode) => void,
  active: () => boolean = () => true,
  fetcher: Fetcher = defaultFetch,
  wait: (seconds: number) => Promise<void> = (s) => new Promise((done) => setTimeout(done, s * 1000)),
): Promise<GithubTokenStatus | null> {
  const start = await fetcher("/api/v1/admin/github-app/connect", jsonInit({ client_id: clientId.trim() }));
  if (!start.ok) throw new Error(await errorMessage(start));
  const code = (await start.json()) as GithubCode;
  if (!active()) return null;
  onCode(code);
  let interval = code.interval;
  while (true) {
    await wait(interval);
    if (!active()) return null;
    let res: FetchResponse;
    try {
      res = await fetcher("/api/v1/admin/github-app/poll", jsonInit({}));
    } catch {
      continue; // connection dropped; ask again
    }
    if (!res.ok) throw new Error(await errorMessage(res));
    const body = (await res.json()) as GithubTokenStatus & { pending?: boolean; interval?: number };
    if (!body.pending) return body;
    interval = body.interval ?? interval;
  }
}

/** Whether Sidey can read private repositories. Never includes the token. */
export async function githubToken(
  change?: { token: string } | "remove",
  fetcher: Fetcher = defaultFetch,
): Promise<GithubTokenStatus> {
  const path = "/api/v1/admin/github-token";
  const res = await (change === undefined
    ? fetcher(path)
    : change === "remove"
      ? fetcher(path, { method: "DELETE" })
      : fetcher(path, { ...jsonInit({ token: change.token.trim() }), method: "PUT" }));
  if (!res.ok) throw new Error(await errorMessage(res));
  return (await res.json()) as GithubTokenStatus;
}

export async function addStoreSource(
  url: string,
  name: string,
  fetcher: Fetcher = defaultFetch,
): Promise<void> {
  const res = await fetcher(
    "/api/v1/admin/store/sources",
    jsonInit({ url: url.trim(), name: name.trim() }),
  );
  if (!res.ok) throw new Error(await errorMessage(res));
}
