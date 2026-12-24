/**
 * App Store + sideload logic, ported from the legacy dashboard
 * (web/index.html) against the same endpoints:
 *   GET  /api/v1/admin/store/apps        POST /api/v1/admin/store/install
 *   GET  /api/v1/admin/store/sources     GET  /api/v1/dashboard/updates
 *   POST /api/v1/admin/store/subscriptions (+DELETE /{bundle_id})
 *   POST /api/v1/artifacts?filename=…    PATCH /api/v1/artifacts/{id}
 *   POST /api/v1/admin/deploy            (native sideload)
 *   POST /api/v1/admin/livecontainer/push (LiveContainer sideload)
 * Pure helpers mirror legacy behaviour (filtering, version fallback,
 * slot counting, friendly job errors, sideload poll phases).
 */

export interface StoreVersion {
  version?: string;
  channel?: string;
  bundle_id?: string;
  download_url?: string;
  downloadURL?: string;
  size?: number;
}

export interface StoreApp {
  id: string;
  name: string;
  developer?: string;
  description?: string;
  icon_url?: string;
  source?: string;
  source_type?: string;
  /** "tvos" for Apple TV apps. */
  platform?: string;
  versions?: StoreVersion[];
  bundle_id?: string;
  version?: string;
  channel?: string;
  download_url?: string;
  downloadURL?: string;
  size?: number;
}

export interface StoreSource {
  id?: string;
  name?: string;
  type?: string;
  url?: string;
}

export interface UpdateEntry {
  kind?: string;
  bundle_id?: string;
  app_name?: string;
  current_version?: string;
  latest_version?: string;
  latest_download_url?: string;
  device_id?: string;
  deployment_id?: string;
  device_name?: string;
  source_name?: string;
}

export interface ArtifactRow {
  id?: string;
  filename?: string;
  version?: string;
  build_number?: string;
  bundle_identifier?: string;
  platform?: string;
  quarantine_state?: string;
  sha256?: string;
}

export interface AccountSlotInfo {
  label?: string;
  registered_app_id_count?: number;
  app_id_max_quantity?: number | null;
  app_id_available_quantity?: number | null;
}

export function filterApps(
  apps: StoreApp[],
  query: string,
  sourceFilter: string,
): StoreApp[] {
  const q = query.toLowerCase().trim();
  return apps.filter((app) => {
    const matchQuery =
      !q ||
      app.name.toLowerCase().includes(q) ||
      (app.description?.toLowerCase().includes(q) ?? false) ||
      (app.developer?.toLowerCase().includes(q) ?? false);
    const matchSource = sourceFilter === "all" || app.source === sourceFilter;
    return matchQuery && matchSource;
  });
}

/** Legacy fallback: synthesise one version from the app-level fields. */
export function appVersions(app: StoreApp): StoreVersion[] {
  if (app.versions && app.versions.length > 0) return app.versions;
  return [
    {
      version: app.version || "1.0",
      channel: app.channel || "stable",
      download_url: app.download_url || app.downloadURL,
      bundle_id: app.bundle_id,
      size: app.size,
    },
  ];
}

export function activeVersion(app: StoreApp, selected: Record<string, number>): StoreVersion {
  const versions = appVersions(app);
  const idx = selected[app.id] !== undefined ? selected[app.id] : 0;
  return versions[idx] ?? versions[0];
}

export function isLiveContainerApp(app: StoreApp): boolean {
  return (
    app.name.toLowerCase().includes("livecontainer") ||
    app.id.toLowerCase().includes("livecontainer")
  );
}

/** Legacy httpsURL(): only credential-free https URLs are rendered. */
export function isHttpsUrl(value?: string): boolean {
  if (!value) return false;
  try {
    const url = new URL(value);
    return url.protocol === "https:" && !url.username && !url.password;
  } catch {
    return false;
  }
}

/** Legacy slotInfo(): portal numbers with the historical default of 3. */
export function slotInfo(a: AccountSlotInfo): { used: number; max: number; free: number } {
  const used = a.registered_app_id_count ?? 0;
  const max = a.app_id_max_quantity ?? 3;
  const free =
    a.app_id_available_quantity != null
      ? Math.max(0, a.app_id_available_quantity)
      : Math.max(0, max - used);
  return { used, max, free };
}

export interface StoreInstallInput {
  app: StoreApp;
  version: StoreVersion;
  deviceId: string;
  mode: "native" | "livecontainer";
  appleId: string;
}

export function buildStoreInstallPayload(input: StoreInstallInput): Record<string, string> {
  return {
    name: `${input.app.name}-${input.version.version ?? ""}`,
    download_url: input.version.download_url || input.version.downloadURL || "",
    device_id: input.deviceId,
    mode: input.mode,
    apple_id: input.appleId,
  };
}

/** Legacy friendlyJobError(): actionable guidance from raw job errors. */
export function friendlyJobError(job: {
  error_details?: string | null;
  error_category?: string | null;
}): string {
  const details = job.error_details ?? "";
  const cat = job.error_category ?? "";
  const hay = `${details} ${cat}`;
  // Installer logs mention the tunnel even when it worked, so match only failures.
  if (/unreachable|could not connect|(tunnel|rsd)[^\n]*(down|not up|not reachable|timed out)/i.test(hay))
    return "Device unreachable — the wireless tunnel can't connect. Wake or unlock the device, check that Tailscale is connected on it, then try again.";
  if (cat === "install_failed")
    return `Install failed: ${details.trim().split("\n").pop() || "unknown error"}`;
  if (/auth|2fa|two[- ]factor|otp|login|password|credential|anisette|expired/i.test(hay))
    return `Apple account problem: ${details || cat} — refresh the account or re-enter credentials in Settings.`;
  if (/certificate|cert|provisioning|profile|signing/i.test(hay))
    return `Certificate / provisioning-profile problem: ${details || cat} — check the certificates in Settings.`;
  if (/download|fetch|upload|artifact|not found|404/i.test(hay))
    return `Artifact transfer problem: ${details || cat} — re-upload the IPA and try again.`;
  return `${cat ? cat + ": " : ""}${details || "unknown error"} — full details are in Activity.`;
}

export function validateIpaFile(file: { name: string; size: number }): { ok: true } | { ok: false; error: string } {
  if (!file.name.toLowerCase().endsWith(".ipa")) {
    return { ok: false, error: "Please select a valid .ipa archive file" };
  }
  return { ok: true };
}

export type SideloadMode = "native" | "livecontainer";

export function sideloadReady(file: { name: string } | null, deviceId: string): boolean {
  return !!file && !!deviceId;
}

/**
 * Poll-phase reduction (legacy sideload tracker steps 3–4):
 * sign job state + install child state -> what the tracker shows.
 */
export type SideloadPhase =
  | "waiting-sign"
  | "sign-failed"
  | "waiting-install"
  | "install-running"
  | "done-verified"
  | "done-unverified"
  | "failed";

export function sideloadPhase(input: {
  mode: SideloadMode;
  signState?: string;
  installState?: string;
  installVerified?: boolean;
}): SideloadPhase {
  const { mode, signState, installState, installVerified } = input;
  if (signState === "failed" || signState === "dead") return "sign-failed";
  if (mode === "livecontainer") {
    if (signState === "completed") return "done-verified";
    return "waiting-sign";
  }
  if (signState !== "completed") return "waiting-sign";
  if (!installState) return "waiting-install";
  if (installState === "failed" || installState === "dead") return "failed";
  if (installState === "completed") return installVerified ? "done-verified" : "done-unverified";
  return "install-running";
}

/** Job rows from the dashboard table may carry result as object or JSON string. */
export function parseJobResult(job: { result?: unknown }): { verified?: boolean } {
  const r = job.result;
  if (r && typeof r === "object") return r as { verified?: boolean };
  if (typeof r === "string" && r) {
    try {
      return JSON.parse(r) as { verified?: boolean };
    } catch {
      return {};
    }
  }
  return {};
}

/** Legacy getStoreBaseURL(): saved public base URL, else page origin. */
export function storeBaseUrl(saved: string | null, origin: string): string {
  if (saved && saved.trim()) return saved.trim().replace(/\/+$/, "");
  return origin;
}

/** Legacy installInLiveContainer() deeplink (double-encoded URL param). */
export function liveContainerInstallUrl(baseUrl: string, artifactId: string): string {
  const url = encodeURIComponent(
    `${baseUrl}/api/v1/store/artifacts/${encodeURIComponent(artifactId)}/install.ipa`,
  );
  return `livecontainer://install?url=${url}`;
}
