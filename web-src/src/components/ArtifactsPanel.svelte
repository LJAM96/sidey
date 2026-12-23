<script lang="ts">
  import { onMount } from "svelte";
  import { apiFetch, fetchTable } from "../lib/api";
  import { liveContainerInstallUrl, storeBaseUrl, type ArtifactRow } from "../lib/store";

  let { onChanged }: { onChanged: () => void } = $props();

  let artifacts = $state<ArtifactRow[]>([]);
  let loadError = $state<string | null>(null);
  let busyId = $state<string | null>(null);

  async function load() {
    try {
      artifacts = await fetchTable<ArtifactRow>("/api/v1/dashboard/artifacts");
      loadError = null;
    } catch (e) {
      loadError = e instanceof Error ? e.message : String(e);
    }
  }

  onMount(() => void load());

  async function approve(id: string) {
    busyId = id;
    try {
      const res = await apiFetch(`/api/v1/artifacts/${encodeURIComponent(id)}`, {
        method: "PATCH",
        headers: { "Content-Type": "application/json" },
        body: JSON.stringify({ state: "approved" }),
      });
      if (!res.ok) throw new Error(await res.text());
      await load();
      onChanged();
    } catch (e) {
      loadError = e instanceof Error ? e.message : String(e);
    } finally {
      busyId = null;
    }
  }

  function lcUrl(id: string): string {
    let saved: string | null = null;
    try {
      saved = localStorage.getItem("sideyPublicBaseURL");
    } catch {}
    return liveContainerInstallUrl(storeBaseUrl(saved, window.location.origin), id);
  }
</script>

<section class="card">
  <div class="head">
    <h2>Uploaded IPAs (repository &amp; quarantine)</h2>
    <button class="btn" onclick={() => void load()}>↻ Refresh</button>
  </div>
  {#if loadError}<p class="error">{loadError}</p>{/if}
  {#if artifacts.length === 0 && !loadError}
    <p class="muted">No artifacts uploaded.</p>
  {:else}
    <table>
      <thead>
        <tr><th>Filename</th><th>Bundle</th><th>Version</th><th>Platform</th><th>Quarantine</th><th>SHA256</th><th></th><th></th></tr>
      </thead>
      <tbody>
        {#each artifacts as a (a.id)}
          <tr>
            <td><strong>{a.filename ?? "app.ipa"}</strong></td>
            <td class="mono">{a.bundle_identifier ?? "—"}</td>
            <td>{a.version ?? "—"}</td>
            <td>{a.platform ?? "iPhoneOS"}</td>
            <td><span class="badge {a.quarantine_state === 'approved' ? 'badge-success' : 'badge-warning'}">{a.quarantine_state}</span></td>
            <td class="mono muted">{a.sha256?.slice(0, 16) ?? ""}…</td>
            <td>
              {#if a.quarantine_state !== "approved" && a.id}
                <button class="btn" disabled={busyId === a.id} onclick={() => void approve(a.id!)}>Approve</button>
              {:else}
                <span class="badge badge-success">Approved</span>
              {/if}
            </td>
            <td>
              {#if a.quarantine_state === "approved" && a.id}
                <a class="btn" href={lcUrl(a.id)} title="Install straight into LiveContainer on the phone">⚡ Install</a>
              {/if}
            </td>
          </tr>
        {/each}
      </tbody>
    </table>
  {/if}
</section>

<style>
  .card { border: 1px solid #e5e7eb; border-radius: 12px; padding: 16px 20px; margin-bottom: 16px; background: #fff; }
  h2 { font-size: 15px; margin: 0; }
  .head { display: flex; justify-content: space-between; align-items: center; margin-bottom: 10px; }
  table { width: 100%; border-collapse: collapse; font-size: 13px; }
  th, td { text-align: left; padding: 6px 8px; border-bottom: 1px solid #f3f4f6; }
  .mono { font-family: ui-monospace, monospace; font-size: 12px; }
  .muted { color: #6b7280; font-size: 12px; }
  .error { color: #b91c1c; font-size: 13px; }
  .badge { font-size: 11px; font-weight: 600; border-radius: 999px; padding: 2px 8px; }
  .badge-success { background: #dcfce7; color: #166534; }
  .badge-warning { background: #fef3c7; color: #92400e; }
  .btn { border: 1px solid #d1d5db; background: #fff; border-radius: 8px; padding: 4px 10px; font-size: 12px; cursor: pointer; text-decoration: none; color: inherit; }
</style>
