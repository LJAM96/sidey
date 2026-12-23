<script lang="ts">
  import { onMount } from "svelte";
  import AccountPanel from "./components/AccountPanel.svelte";
  import ArtifactsPanel from "./components/ArtifactsPanel.svelte";
  import HealthBadge from "./components/HealthBadge.svelte";
  import LiveContainerPanel from "./components/LiveContainerPanel.svelte";
  import Onboarding from "./components/Onboarding.svelte";
  import PairingPanel from "./components/PairingPanel.svelte";
  import SideloadPanel from "./components/SideloadPanel.svelte";
  import StorePanel from "./components/StorePanel.svelte";
  import UpdateControls from "./components/UpdateControls.svelte";
  import ServiceStatus from "./components/ServiceStatus.svelte";
  import type { AppleAccount } from "./lib/accounts";
  import {
    apiFetch,
    autoSignIn,
    fetchStatus,
    fetchTable,
    rememberSignedOut,
    signIn,
    signInWithTailscale,
    tailscaleAvailable,
    triggerRefresh,
  } from "./lib/api";
  import { summarizeHealth, worstOf, type OnboardingStep } from "./lib/health";
  import type {
    DeviceRow,
    JobRow,
    RefreshEntry,
    ServiceStatus as ServiceStatusData,
  } from "./lib/types";

  type Dest = "overview" | "library" | "devices" | "activity" | "settings";
  const DESTS: Dest[] = ["overview", "library", "devices", "activity", "settings"];
  const DEST_KEY = "sidey2.dest";

  let dest = $state<Dest>("overview");
  try {
    const saved = localStorage.getItem(DEST_KEY) as Dest | null;
    if (saved && DESTS.includes(saved)) dest = saved;
  } catch {}

  function go(next: Dest) {
    dest = next;
    try {
      localStorage.setItem(DEST_KEY, next);
    } catch {}
  }

  let unauthorized = $state(false);
  let loading = $state(true);
  let error = $state<string | null>(null);
  let apiKey = $state("");
  let tailscale = $state(false);

  let devices = $state<DeviceRow[]>([]);
  let refreshRows = $state<RefreshEntry[]>([]);
  let jobs = $state<JobRow[]>([]);
  let accounts = $state<AppleAccount[]>([]);
  let status = $state<ServiceStatusData | null>(null);
  let serverLive = $state(false);
  let resigning = $state<string | null>(null);

  const summary = $derived(summarizeHealth(refreshRows));
  const byDevice = $derived.by(() => {
    const map = new Map<string, RefreshEntry[]>();
    for (const r of refreshRows) {
      const key = r.udid ?? "";
      map.set(key, [...(map.get(key) ?? []), r]);
    }
    return map;
  });
  const nextDue = $derived(
    refreshRows
      .map((r) => r.next_refresh_due_at)
      .filter((d): d is string => !!d)
      .sort()[0] ?? null,
  );

  async function load(retry = true): Promise<void> {
    try {
      const [devs, refs, jobRows, accts, st] = await Promise.all([
        fetchTable<DeviceRow>("/api/v1/dashboard/devices"),
        fetchTable<RefreshEntry>("/api/v1/dashboard/refresh"),
        fetchTable<JobRow>("/api/v1/dashboard/jobs"),
        fetchTable<AppleAccount>("/api/v1/dashboard/accounts"),
        fetchStatus<ServiceStatusData>("/api/v1/dashboard/service-status"),
      ]);
      devices = devs;
      refreshRows = refs;
      jobs = jobRows;
      accounts = accts;
      status = st;
      serverLive = true;
      unauthorized = false;
      error = null;
    } catch (e) {
      if (e instanceof Error && e.message === "unauthorized") {
        // Sessions last 8 hours; over Tailscale renew without asking.
        if (retry && !unauthorized && (await autoSignIn())) return await load(false);
        tailscale = await tailscaleAvailable();
        unauthorized = true;
      } else {
        error = e instanceof Error ? e.message : String(e);
      }
    } finally {
      loading = false;
    }
  }

  async function doSignIn(method: () => Promise<void>) {
    try {
      await method();
      rememberSignedOut(false);
      apiKey = "";
      await load();
    } catch (e) {
      error = e instanceof Error ? e.message : String(e);
    }
  }

  async function resign(deploymentId: string) {
    if (!confirm("Start refresh? The server will re-sign and reinstall.")) return;
    resigning = deploymentId;
    try {
      await triggerRefresh(deploymentId);
      await load();
    } catch (e) {
      alert(e instanceof Error ? e.message : String(e));
    } finally {
      resigning = null;
    }
  }

  let sideloadSignal = $state(0);

  function onboardingAction(step: OnboardingStep) {
    go(step.dest as Dest);
    if (step.key === "install") {
      // Open the in-app sideload file picker (panel reacts to the signal).
      sideloadSignal += 1;
    }
  }

  function fmtDate(iso?: string | null): string {
    return iso ? new Date(iso).toLocaleString() : "—";
  }

  function daysLeft(iso?: string | null): string {
    if (!iso) return "—";
    const days = Math.ceil((new Date(iso).getTime() - Date.now()) / 86_400_000);
    return days < 0 ? `expired ${-days}d ago` : `${days}d left`;
  }

  onMount(() => {
    void load();
    const timer = setInterval(() => void load(), 15_000);
    return () => clearInterval(timer);
  });

  // Keep the legacy sign-out/session endpoints reachable from settings.
  async function signOut() {
    await apiFetch("/api/v1/dashboard/session", { method: "DELETE" });
    rememberSignedOut(true);
    tailscale = await tailscaleAvailable();
    unauthorized = true;
  }
</script>

<header>
  <div class="brand"><span class="logo">S</span> Sidey</div>
  <nav aria-label="Primary">
    {#each DESTS as d (d)}
      <button class:active={dest === d} onclick={() => go(d)}>{d[0].toUpperCase() + d.slice(1)}</button>
    {/each}
  </nav>
</header>

<main>
  {#if unauthorized}
    <section class="card">
      <h2>Sign in</h2>
      {#if tailscale}
        <button class="btn-primary" onclick={() => void doSignIn(signInWithTailscale)}>Continue with Tailscale</button>
        <p class="muted">Or use the administrator key.</p>
      {:else}
        <p class="muted">Open Sidey through its Tailscale address to sign in automatically, or enter the administrator key.</p>
      {/if}
      <form
        onsubmit={(e) => {
          e.preventDefault();
          void doSignIn(() => signIn(apiKey));
        }}
      >
        <input type="password" bind:value={apiKey} placeholder="Admin API key" aria-label="Admin API key" />
        <button class="btn-primary" type="submit">Sign in</button>
      </form>
      {#if error}<p class="error">{error}</p>{/if}
    </section>
  {:else if loading}
    <p>Loading…</p>
  {:else}
    {#if error}<p class="error">Could not refresh data: {error}</p>{/if}

    {#if dest === "overview"}
      <Onboarding
        {serverLive}
        accountCount={accounts.length}
        {devices}
        refRows={refreshRows}
        onAction={onboardingAction}
      />
      {#if status}<ServiceStatus {status} />{/if}
      <section class="card">
        <h2>
          {summary.headline}
          <span class="muted">
            {summary.total} app{summary.total === 1 ? "" : "s"} · worst: {worstOf(summary)}
            {#if nextDue}· next automatic refresh {fmtDate(nextDue)}{/if}
          </span>
        </h2>
        <p class="muted">
          Healthy {summary.healthy} · Expiring soon {summary.expiringSoon} · Unverified
          {summary.unverified} · Expired {summary.expired} · Attention {summary.attention} ·
          Unknown {summary.unknown}
        </p>
      </section>
    {/if}

    {#if dest === "library"}
      <SideloadPanel {devices} {accounts} onChanged={() => void load()} openSignal={sideloadSignal} />
      <StorePanel {devices} {accounts} onChanged={() => void load()} />
      <ArtifactsPanel onChanged={() => void load()} />
      <section class="card">
        <h2>Installed apps</h2>
        {#if refreshRows.length === 0}
          <p class="muted">No apps sideloaded yet — use the sideload panel or App Store above.</p>
        {:else}
          {#each [...byDevice.entries()] as [udid, rows] (udid)}
            <h3>{rows[0]?.device_name ?? udid}</h3>
            <table>
              <thead><tr><th>App</th><th>Signing</th><th>Profile expiry</th><th>Next refresh</th><th>Updates</th><th></th></tr></thead>
              <tbody>
                {#each rows as r (r.deployment_id)}
                  <tr>
                    <td>
                      <strong>{(r.app_name ?? r.bundle_identifier ?? "App").replace(/\.ipa$/i, "")}</strong>
                      <div class="muted">{r.bundle_identifier ?? ""}</div>
                    </td>
                    <td><HealthBadge entry={r} /></td>
                    <td>{daysLeft(r.profile_expiry_at)}<div class="muted">{fmtDate(r.profile_expiry_at)}</div></td>
                    <td>{fmtDate(r.next_refresh_due_at)}</td>
                    <td><UpdateControls entry={r} onChanged={() => void load()} /></td>
                    <td>
                      {#if r.deployment_id}
                        <button
                          class="btn"
                          disabled={resigning === r.deployment_id}
                          onclick={() => r.deployment_id && void resign(r.deployment_id)}
                        >
                          {resigning === r.deployment_id ? "…" : "Re-sign"}
                        </button>
                      {/if}
                    </td>
                  </tr>
                {/each}
              </tbody>
            </table>
          {/each}
        {/if}
      </section>
    {/if}

    {#if dest === "devices"}
      <PairingPanel onChanged={() => void load()} />
      <section class="card">
        <h2>Devices</h2>
        {#if devices.length === 0}
          <p class="muted">No devices registered yet — use the pairing panel above.</p>
        {:else}
          <table>
            <thead><tr><th>Name</th><th>Platform</th><th>Model</th><th>OS</th><th>Pairing</th><th>Last seen</th></tr></thead>
            <tbody>
              {#each devices as d (d.id ?? d.udid)}
                <tr>
                  <td>{d.device_name ?? d.udid}</td>
                  <td>{d.platform ?? "ios"}</td>
                  <td>{d.model ?? ""}</td>
                  <td>{d.os_version ?? ""}</td>
                  <td>{d.pairing_status ?? "unknown"}</td>
                  <td>{fmtDate(d.last_connected_at)}</td>
                </tr>
              {/each}
            </tbody>
          </table>
        {/if}
      </section>
    {/if}

    {#if dest === "activity"}
      <section class="card">
        <h2>Recent jobs</h2>
        {#if jobs.length === 0}
          <p class="muted">No jobs yet.</p>
        {:else}
          <table>
            <thead><tr><th>Type</th><th>State</th><th>Attempt</th><th>Created</th><th>Details</th></tr></thead>
            <tbody>
              {#each jobs.slice(0, 25) as j (j.id)}
                <tr>
                  <td>{j.job_type}</td>
                  <td>{j.state}</td>
                  <td>{j.attempt ?? ""}</td>
                  <td>{fmtDate(j.created_at)}</td>
                  <td class="muted">{j.error_category ?? ""} {j.error_details ?? ""}</td>
                </tr>
              {/each}
            </tbody>
          </table>
        {/if}
      </section>
      <section class="card">
        <h2>Refresh calendar</h2>
        <table>
          <thead><tr><th>Device</th><th>App</th><th>Health</th><th>Expiry</th><th>Next refresh</th><th>Last result</th></tr></thead>
          <tbody>
            {#each refreshRows as r (r.deployment_id)}
              <tr>
                <td>{r.device_name ?? ""}</td>
                <td>{r.app_name ?? r.bundle_identifier ?? ""}</td>
                <td><HealthBadge entry={r} /></td>
                <td>{daysLeft(r.profile_expiry_at)}</td>
                <td>{fmtDate(r.next_refresh_due_at)}</td>
                <td>{r.last_refresh_result ?? "—"}</td>
              </tr>
            {/each}
          </tbody>
        </table>
      </section>
    {/if}

    {#if dest === "settings"}
      {#if status}<ServiceStatus {status} />{/if}
      <AccountPanel {accounts} onChanged={() => void load()} />
      <LiveContainerPanel {devices} {accounts} onChanged={() => void load()} />
      <section class="card">
        <p class="muted">
          Backup freshness is shown in Service status above (set SIDEY_BACKUP_DIR on the
          control plane). <button class="btn" onclick={() => void signOut()}>Sign out</button>
        </p>
      </section>
    {/if}
  {/if}
</main>

<style>
  header {
    display: flex;
    align-items: center;
    gap: 20px;
    flex-wrap: wrap;
    padding: 14px 20px;
    border-bottom: 1px solid #e5e7eb;
    background: #fff;
    position: sticky;
    top: 0;
  }
  .brand { font-weight: 700; font-size: 18px; display: flex; align-items: center; gap: 8px; }
  .logo {
    background: #2563eb;
    color: #fff;
    border-radius: 8px;
    width: 28px;
    height: 28px;
    display: inline-flex;
    align-items: center;
    justify-content: center;
  }
  nav { display: flex; gap: 6px; flex-wrap: wrap; }
  nav button {
    border: 1px solid #e5e7eb;
    background: #fff;
    border-radius: 999px;
    padding: 6px 14px;
    font-size: 13px;
    font-weight: 600;
    cursor: pointer;
    color: #374151;
    text-transform: capitalize;
  }
  nav button.active { background: #2563eb; border-color: #2563eb; color: #fff; }
  main { max-width: 1100px; margin: 20px auto; padding: 0 16px; }
  .card {
    border: 1px solid #e5e7eb;
    border-radius: 12px;
    padding: 16px 20px;
    margin-bottom: 16px;
    background: #fff;
  }
  h2 { font-size: 15px; margin: 0 0 10px; }
  h3 { font-size: 13px; margin: 14px 0 6px; }
  table { width: 100%; border-collapse: collapse; font-size: 13px; }
  th, td { text-align: left; padding: 6px 8px; border-bottom: 1px solid #f3f4f6; vertical-align: top; }
  .muted { color: #6b7280; font-size: 12px; font-weight: 400; }
  .error { color: #b91c1c; font-size: 13px; }
  .btn {
    border: 1px solid #d1d5db;
    background: #fff;
    border-radius: 8px;
    padding: 4px 10px;
    font-size: 12px;
    cursor: pointer;
  }
  .btn:disabled { opacity: 0.5; }
  .btn-primary {
    background: #2563eb;
    border: 1px solid #2563eb;
    color: #fff;
    border-radius: 8px;
    padding: 6px 14px;
    cursor: pointer;
  }
  input {
    border: 1px solid #d1d5db;
    border-radius: 8px;
    padding: 6px 10px;
    margin-right: 8px;
  }
</style>
