<script lang="ts">
  import { onDestroy, onMount } from "svelte";
  import { apiFetch, fetchStatus, fetchTable } from "../lib/api";
  import type { AppleAccount } from "../lib/accounts";
  import { addStoreSource, connectGithub, githubToken, type GithubCode, type GithubTokenStatus } from "../lib/livecontainer";
  import {
    activeVersion,
    appVersions,
    buildStoreInstallPayload,
    filterApps,
    isHttpsUrl,
    isLiveContainerApp,
    type StoreApp,
    type StoreSource,
    type UpdateEntry,
  } from "../lib/store";
  import type { DeviceRow } from "../lib/types";

  let {
    devices,
    accounts,
    onChanged,
  }: { devices: DeviceRow[]; accounts: AppleAccount[]; onChanged: () => void } = $props();

  let apps = $state<StoreApp[]>([]);
  let sources = $state<StoreSource[]>([]);
  let updates = $state<UpdateEntry[]>([]);
  let query = $state("");
  let sourceFilter = $state("all");
  let selectedVersions = $state<Record<string, number>>({});
  let deviceId = $state("");
  let appleId = $state("auto");
  let busyKey = $state<string | null>(null);
  let message = $state<string | null>(null);
  let loadError = $state<string | null>(null);
  let newSourceUrl = $state("");
  let newSourceName = $state("");
  let sourceBusy = $state(false);

  const filtered = $derived(filterApps(apps, query, sourceFilter));

  // Drawing the whole catalog at once makes the page slow.
  const pageSize = 24;
  let limit = $state(pageSize);

  async function load() {
    loadError = null;
    try {
      const [appRows, srcs, ups] = await Promise.all([
        fetchStatus<{ apps?: StoreApp[] }>("/api/v1/admin/store/apps"),
        fetchTable<StoreSource>("/api/v1/admin/store/sources").catch(() => [] as StoreSource[]),
        fetchStatus<{ updates?: UpdateEntry[] }>("/api/v1/dashboard/updates").catch(() => ({ updates: [] })),
      ]);
      apps = appRows.apps ?? [];
      sources = srcs;
      updates = ups.updates ?? [];
      if (!deviceId && devices.length > 0) deviceId = devices[0].id ?? "";
    } catch (e) {
      loadError = e instanceof Error ? e.message : String(e);
    }
  }

  onMount(() => void load());

  async function install(app: StoreApp, mode: "native" | "livecontainer") {
    if (!deviceId) {
      message = "Select a target device first.";
      return;
    }
    const version = activeVersion(app, selectedVersions);
    const modeName = mode === "livecontainer" ? "LiveContainer (0 slots used)" : "Native Home Screen (1 slot)";
    if (!confirm(`Install "${app.name} (${version.version ?? ""})" via ${modeName}?`)) return;
    busyKey = `${app.id}:${mode}`;
    message = null;
    try {
      const res = await apiFetch("/api/v1/admin/store/install", {
        method: "POST",
        headers: { "Content-Type": "application/json" },
        body: JSON.stringify(
          buildStoreInstallPayload({ app, version, deviceId, mode, appleId }),
        ),
      });
      if (!res.ok) throw new Error(await res.text());
      const body = (await res.json().catch(() => ({}))) as { message?: string };
      message = body.message ?? `Started installing ${app.name}. Track progress in Activity.`;
      onChanged();
    } catch (e) {
      message = e instanceof Error ? e.message : String(e);
    } finally {
      busyKey = null;
    }
  }

  async function importUpdate(u: UpdateEntry) {
    const target = u.device_id || deviceId;
    if (!target) {
      message = "No target device selected.";
      return;
    }
    const name = `${u.app_name || u.bundle_id || "update"}-${u.latest_version ?? ""}`;
    if (!confirm(`Download "${name}" into quarantine for review?`)) return;
    busyKey = `update:${u.bundle_id}`;
    try {
      const res = await apiFetch("/api/v1/admin/store/install", {
        method: "POST",
        headers: { "Content-Type": "application/json" },
        body: JSON.stringify({
          name,
          download_url: u.latest_download_url ?? "",
          device_id: target,
          mode: "livecontainer",
        }),
      });
      if (!res.ok) throw new Error(await res.text());
      message = "Downloaded into quarantine.";
      onChanged();
      await load();
    } catch (e) {
      message = e instanceof Error ? e.message : String(e);
    } finally {
      busyKey = null;
    }
  }

  async function watch(bundleId?: string) {
    if (!bundleId) return;
    if (!confirm("Watch this app for updates?")) return;
    try {
      const res = await apiFetch("/api/v1/admin/store/subscriptions", {
        method: "POST",
        headers: { "Content-Type": "application/json" },
        body: JSON.stringify({ bundle_id: bundleId }),
      });
      if (!res.ok) throw new Error(await res.text());
      const body = (await res.json().catch(() => ({}))) as { name?: string; seen_version?: string };
      message = `Watching ${body.name || bundleId} (seen ${body.seen_version || "nothing yet"}).`;
      await load();
    } catch (e) {
      message = e instanceof Error ? e.message : String(e);
    }
  }

  async function addSource(e: SubmitEvent) {
    e.preventDefault();
    if (!newSourceUrl.trim()) {
      message = "Enter a source URL or GitHub owner/repository.";
      return;
    }
    sourceBusy = true;
    message = null;
    try {
      await addStoreSource(newSourceUrl, newSourceName);
      newSourceUrl = "";
      newSourceName = "";
      message = "Source added.";
      await load();
      onChanged();
    } catch (err) {
      message = err instanceof Error ? err.message : String(err);
    } finally {
      sourceBusy = false;
    }
  }

  let token = $state<GithubTokenStatus>({ configured: false });
  let newToken = $state("");
  let tokenLoaded = $state(false);
  let tokenBusy = $state(false);
  let clientId = $state("");
  let code = $state<GithubCode | null>(null);
  let attempt = 0; // a newer action, or leaving the page, stops the waiting
  onDestroy(() => attempt++);
  let tokenMessage = $state<string | null>(null);

  async function changeToken(change?: { token: string } | "remove") {
    attempt++;
    code = null;
    tokenBusy = true;
    tokenMessage = null;
    try {
      token = await githubToken(change);
      clientId = token.client_id ?? "";
      tokenLoaded = true;
      newToken = "";
      if (change) {
        tokenMessage = token.configured ? "Token saved. You can now add your private repository." : "Disconnected.";
        await load();
      }
    } catch (err) {
      tokenMessage = err instanceof Error ? err.message : String(err);
    } finally {
      tokenBusy = false;
    }
  }

  async function connect() {
    const mine = ++attempt;
    code = null;
    tokenMessage = "Asking GitHub for a code…";
    try {
      const result = await connectGithub(clientId, (c) => {
        code = c;
        tokenMessage = null;
      }, () => mine === attempt);
      if (!result) return;
      token = result;
      tokenMessage = "Connected. You can now add your private repository.";
      await load();
    } catch (err) {
      if (mine === attempt) tokenMessage = err instanceof Error ? err.message : String(err);
    } finally {
      if (mine === attempt) code = null;
    }
  }

  onMount(() => void changeToken());

  async function unwatch(bundleId?: string) {
    if (!bundleId) return;
    try {
      const res = await apiFetch(
        `/api/v1/admin/store/subscriptions/${encodeURIComponent(bundleId)}`,
        { method: "DELETE" },
      );
      if (!res.ok) throw new Error(await res.text());
      await load();
    } catch (e) {
      message = e instanceof Error ? e.message : String(e);
    }
  }
</script>

<section class="card">
  <div class="head">
    <h2>App Store</h2>
    <button class="btn" onclick={() => void load()}>↻ Refresh store</button>
  </div>

  <details class="add-source">
    <summary>Add a source or GitHub repository</summary>
    <form class="row" onsubmit={addSource}>
      <input
        bind:value={newSourceUrl}
        placeholder="https://apps.altstore.io or owner/repo"
        aria-label="Source URL or GitHub repository"
        required
      />
      <input
        bind:value={newSourceName}
        placeholder="Display name (optional)"
        aria-label="Source display name"
      />
      <button class="btn" type="submit" disabled={sourceBusy}>
        {sourceBusy ? "Adding…" : "Add source"}
      </button>
    </form>
    <h3>Private GitHub repositories</h3>
    <p>
      {#if token.needs_install}
        Connected as <strong>{token.login}</strong>, but your GitHub App is not installed yet. Open it on GitHub, choose <strong>Install App</strong> and select the repositories.
      {:else if token.configured}
        Reading private repositories as <strong>{token.login || "your GitHub account"}</strong>{#if token.expires_at}, until {new Date(token.expires_at).toLocaleDateString()}{/if}.
      {:else if token.reconnect}
        The GitHub sign-in has ended. Connect again to keep private apps updating.
      {:else}
        Not connected.
      {/if}
    </p>
    {#if code}
      <p role="status">
        Enter <strong class="code">{code.user_code}</strong> at
        <a href={code.verification_uri} target="_blank" rel="noreferrer">github.com/login/device</a>. Sidey is waiting for you to approve it.
      </p>
    {/if}
    <form
      onsubmit={(e) => {
        e.preventDefault();
        void connect();
      }}
    >
      <details open={tokenLoaded && !token.client_id}>
        <summary>One-time setup</summary>
        <ol>
          <li><a href="https://github.com/settings/apps/new?public=false&amp;webhook_active=false&amp;contents=read&amp;url=https%3A%2F%2Fgithub.com" target="_blank" rel="noreferrer">Register a GitHub App</a>. Give it any name, tick <strong>Enable Device Flow</strong> and create it.</li>
          <li>On the app's page choose <strong>Install App</strong> and select the repositories Sidey may read.</li>
          <li>Copy the app's <strong>Client ID</strong> here.</li>
        </ol>
        <div class="row"><input bind:value={clientId} autocomplete="off" spellcheck="false" placeholder="Iv23li…" aria-label="GitHub App Client ID" /></div>
      </details>
      <div class="row">
        <button class="btn-primary" type="submit">{token.configured && token.app ? "Reconnect GitHub" : "Connect GitHub"}</button>
        {#if token.configured || token.reconnect}
          <button class="btn" type="button" disabled={tokenBusy} onclick={() => confirm("Disconnect GitHub? Private apps will stop updating.") && void changeToken("remove")}>Disconnect</button>
        {/if}
      </div>
    </form>
    <details>
      <summary>Use a token instead</summary>
      <p>
        <a href="https://github.com/settings/personal-access-tokens/new" target="_blank" rel="noreferrer">Create a fine-grained token</a>
        for only the repositories you need, with <strong>Contents: Read-only</strong>.
      </p>
      <form
        class="row"
        onsubmit={(e) => {
          e.preventDefault();
          void changeToken({ token: newToken });
        }}
      >
        <input type="password" autocomplete="off" bind:value={newToken} placeholder="github_pat_…" aria-label="GitHub token" required />
        <button class="btn" type="submit" disabled={tokenBusy}>Save token</button>
      </form>
    </details>
    {#if tokenMessage}<p role="status">{tokenMessage}</p>{/if}
  </details>

  <div class="row">
    <input bind:value={query} oninput={() => (limit = pageSize)} placeholder="Search apps…" aria-label="Search apps" />
    <select bind:value={sourceFilter} onchange={() => (limit = pageSize)} aria-label="Source filter">
      <option value="all">All sources</option>
      {#each sources as s (s.id ?? s.name)}
        <option value={s.name}>{s.name} ({s.type})</option>
      {/each}
    </select>
    <select bind:value={deviceId} aria-label="Target device">
      <option value="">Target device…</option>
      {#each devices as d (d.id)}
        <option value={d.id}>{d.device_name ?? d.udid} ({d.model ?? d.platform})</option>
      {/each}
    </select>
    <select bind:value={appleId} aria-label="Signing account">
      <option value="auto">Auto (account with free slots)</option>
      {#each accounts as a (a.id)}
        <option value={a.label}>{a.label}</option>
      {/each}
    </select>
  </div>

  {#if updates.length}
    <h3>Available updates ({updates.length})</h3>
    <table>
      <tbody>
        {#each updates as u (u.bundle_id)}
          <tr>
            <td><strong>{u.app_name ?? u.bundle_id}</strong><div class="muted">{u.bundle_id}</div></td>
            <td>{u.device_name ?? ""}</td>
            <td>{u.current_version ? `${u.current_version} → ` : ""}<strong>{u.latest_version}</strong></td>
            <td>
              <button class="btn" disabled={busyKey === `update:${u.bundle_id}`} onclick={() => void importUpdate(u)}>Import</button>
              {#if u.kind === "subscription"}
                <button class="btn" onclick={() => void unwatch(u.bundle_id)}>Unwatch</button>
              {/if}
            </td>
          </tr>
        {/each}
      </tbody>
    </table>
  {/if}

  {#if loadError}
    <p class="error">Failed to load store: {loadError}</p>
  {:else if filtered.length === 0}
    <p class="muted">No apps found matching your search.</p>
  {:else}
    <div class="grid">
      {#each filtered.slice(0, limit) as app (app.id)}
        {@const versions = appVersions(app)}
        {@const ver = activeVersion(app, selectedVersions)}
        <div class="app-card">
          <div class="app-head">
            {#if isHttpsUrl(app.icon_url)}<img class="icon" src={app.icon_url} alt="" loading="lazy" decoding="async" />{/if}
            <div>
              <div class="app-name">{app.name}</div>
              <div class="muted">{app.developer ?? "Developer"} · {app.source ?? ""}</div>
            </div>
          </div>
          <p class="desc">{app.description ?? "No description provided."}</p>
          {#if versions.length > 1}
            <label class="ver">
              Version
              <select
                value={selectedVersions[app.id] ?? 0}
                onchange={(e) => (selectedVersions[app.id] = Number((e.target as HTMLSelectElement).value))}
              >
                {#each versions as v, i (i)}
                  <option value={i}>{v.channel === "stable" ? "🟢 Stable" : v.channel === "beta" ? "🟡 Beta" : v.channel} ({v.version})</option>
                {/each}
              </select>
            </label>
          {:else}
            <span class="badge {ver.channel && ver.channel !== 'stable' ? 'badge-warning' : 'badge-success'}">
              {(ver.channel ?? "stable").toUpperCase()}
            </span>
            <span class="muted">{ver.version ?? ""}</span>
          {/if}
          <div class="actions">
            {#if isLiveContainerApp(app)}
              <button class="btn-primary" disabled={busyKey === `${app.id}:native`} onclick={() => void install(app, "native")}>
                📲 Install LiveContainer (Native)
              </button>
            {:else}
              {#if app.platform !== "tvos"}
                <button class="btn" disabled={busyKey === `${app.id}:livecontainer`} onclick={() => void install(app, "livecontainer")}>⚡ LiveContainer</button>
              {/if}
              <button class="btn-primary" disabled={busyKey === `${app.id}:native`} onclick={() => void install(app, "native")}>📲 Native</button>
            {/if}
            <button class="btn" onclick={() => void watch(app.bundle_id)}>Watch</button>
            {#if isHttpsUrl(ver.download_url || ver.downloadURL)}
              <a class="btn" href={ver.download_url || ver.downloadURL} target="_blank" rel="noreferrer" title="Download IPA">⬇</a>
            {/if}
          </div>
        </div>
      {/each}
    </div>
    {#if filtered.length > limit}
      <div class="more"><button class="btn" onclick={() => (limit += pageSize)}>Show more ({filtered.length - limit} left)</button></div>
    {/if}
  {/if}
  {#if message}<p class="message" role="status">{message}</p>{/if}
</section>

<style>
  .card { border: 1px solid #e5e7eb; border-radius: 12px; padding: 16px 20px; margin-bottom: 16px; background: #fff; }
  h2 { font-size: 15px; margin: 0; }
  h3 { font-size: 13px; margin: 14px 0 6px; }
  .head { display: flex; justify-content: space-between; align-items: center; margin-bottom: 10px; }
  .add-source { font-size: 12px; color: #4b5563; margin-bottom: 10px; }
  .add-source summary { cursor: pointer; font-weight: 600; }
  .row { display: flex; gap: 8px; flex-wrap: wrap; margin-bottom: 12px; }
  .grid { display: grid; grid-template-columns: repeat(auto-fill, minmax(280px, 1fr)); gap: 12px; }
  .code { font-family: ui-monospace, monospace; font-size: 18px; user-select: all; }
  ol { margin: 8px 0; padding-left: 20px; }
  .more { text-align: center; margin-top: 12px; }
  .app-card { border: 1px solid #e5e7eb; border-radius: 10px; padding: 12px 14px; }
  .app-head { display: flex; gap: 10px; align-items: center; }
  .icon { width: 44px; height: 44px; border-radius: 10px; }
  .app-name { font-weight: 600; }
  .desc { font-size: 12px; color: #4b5563; min-height: 32px; }
  .muted { color: #6b7280; font-size: 12px; }
  .ver { display: flex; gap: 6px; align-items: center; font-size: 12px; margin: 6px 0; }
  .actions { display: flex; gap: 6px; flex-wrap: wrap; margin-top: 10px; }
  .badge { font-size: 10px; font-weight: 700; border-radius: 999px; padding: 2px 8px; }
  .badge-success { background: #dcfce7; color: #166534; }
  .badge-warning { background: #fef3c7; color: #92400e; }
  .btn { border: 1px solid #d1d5db; background: #fff; border-radius: 8px; padding: 5px 10px; font-size: 12px; cursor: pointer; text-decoration: none; color: inherit; }
  .btn-primary { background: #2563eb; border: 1px solid #2563eb; color: #fff; border-radius: 8px; padding: 5px 12px; font-size: 12px; cursor: pointer; }
  .btn-primary:disabled { opacity: 0.6; }
  .error { color: #b91c1c; font-size: 13px; }
  .message { font-size: 13px; margin-top: 10px; }
  input, select { border: 1px solid #d1d5db; border-radius: 8px; padding: 6px 10px; }
  table { width: 100%; border-collapse: collapse; font-size: 13px; }
  td { padding: 6px 8px; border-bottom: 1px solid #f3f4f6; text-align: left; }
</style>
