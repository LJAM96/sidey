<script lang="ts">
  import {
    autoUpdateCatalogSource,
    buildAutoUpdatePayload,
    removeGithubSource,
    saveGithubSource,
    setAutoUpdate,
    validateGithubSource,
  } from "../lib/livecontainer";
  import type { RefreshEntry } from "../lib/types";

  let { entry, onChanged }: { entry: RefreshEntry; onChanged: () => void } = $props();

  let editing = $state(false);
  let busy = $state(false);
  let message = $state<string | null>(null);
  let repository = $state("");
  let assetPattern = $state("");

  const currentRepo = $derived(entry.github_repository ?? "");
  const suggestedRepo = $derived(entry.catalog_github_repository ?? "");
  const suggestedPattern = $derived(entry.catalog_github_asset_pattern ?? "");
  const effectiveRepo = $derived(currentRepo || suggestedRepo);
  const effectivePattern = $derived(entry.github_asset_pattern || suggestedPattern);

  function fail(e: unknown) {
    message = e instanceof Error ? e.message : String(e);
  }

  function openEditor() {
    repository = effectiveRepo;
    assetPattern = effectivePattern;
    message = null;
    editing = true;
  }

  async function toggleAutoUpdate() {
    if (!entry.deployment_id) return;
    const enabled = entry.auto_update !== true;
    const payload = buildAutoUpdatePayload({
      enabled,
      ...autoUpdateCatalogSource(entry),
    });
    if (
      payload.catalog_source &&
      !confirm(
        `Install updates from ${payload.catalog_source.repository} when a stable GitHub release contains one IPA matching ${payload.catalog_source.asset_pattern}?`,
      )
    ) {
      return;
    }
    busy = true;
    message = null;
    try {
      await setAutoUpdate(entry.deployment_id, payload);
      message = enabled ? "Automatic updates are on." : "Automatic updates are off.";
      onChanged();
    } catch (e) {
      fail(e);
    } finally {
      busy = false;
    }
  }

  async function save(e: SubmitEvent) {
    e.preventDefault();
    if (!entry.deployment_id) return;
    const check = validateGithubSource(repository, assetPattern);
    if (!check.ok) {
      message = check.error;
      return;
    }
    busy = true;
    message = null;
    try {
      await saveGithubSource(entry.deployment_id, check.repository, check.assetPattern);
      message = "GitHub update source saved.";
      editing = false;
      onChanged();
    } catch (err) {
      fail(err);
    } finally {
      busy = false;
    }
  }

  async function remove() {
    if (!entry.deployment_id) return;
    if (!confirm("Remove the GitHub update source for this app?")) return;
    busy = true;
    message = null;
    try {
      await removeGithubSource(entry.deployment_id);
      message = "GitHub update source removed.";
      editing = false;
      onChanged();
    } catch (err) {
      fail(err);
    } finally {
      busy = false;
    }
  }

  function fmtDate(iso?: string | null): string {
    return iso ? new Date(iso).toLocaleString() : "";
  }
</script>

<div class="updates">
  <div class="row">
    <button
      class="btn"
      class:on={entry.auto_update === true}
      aria-pressed={entry.auto_update === true}
      disabled={busy || !entry.deployment_id}
      title="Install newer approved stable IPAs during signing refresh"
      onclick={() => void toggleAutoUpdate()}
    >
      Auto-update {entry.auto_update === true ? "on" : "off"}
    </button>
    <button class="btn" disabled={busy || !entry.deployment_id} onclick={openEditor}>
      {currentRepo ? "Edit GitHub source" : "GitHub source"}
    </button>
  </div>
  {#if currentRepo}
    <div class="muted">{currentRepo} · {entry.github_asset_pattern}</div>
  {:else if suggestedRepo}
    <div class="muted">Catalog source {suggestedRepo}</div>
  {/if}
  {#if entry.github_last_checked_at}
    <div class="muted">Last checked {fmtDate(entry.github_last_checked_at)}</div>
  {/if}
  {#if entry.github_last_error}
    <div class="error">{entry.github_last_error}</div>
  {/if}
  {#if editing}
    <form class="editor" onsubmit={save}>
      <input
        bind:value={repository}
        placeholder="owner/repository or GitHub URL"
        aria-label="GitHub repository"
        required
      />
      <input
        bind:value={assetPattern}
        placeholder="App-*.ipa"
        aria-label="IPA asset pattern"
        required
      />
      <div class="row">
        <button class="btn-primary" type="submit" disabled={busy}>
          {busy ? "Saving…" : "Save source"}
        </button>
        {#if currentRepo}
          <button class="btn" type="button" disabled={busy} onclick={() => void remove()}>
            Remove
          </button>
        {/if}
        <button class="btn" type="button" disabled={busy} onclick={() => (editing = false)}>
          Cancel
        </button>
      </div>
    </form>
  {/if}
  {#if message}<div class="message" role="status">{message}</div>{/if}
</div>

<style>
  .updates { min-width: 210px; }
  .row { display: flex; gap: 6px; flex-wrap: wrap; align-items: center; }
  .muted { color: #6b7280; font-size: 11px; margin-top: 4px; }
  .error { color: #b91c1c; font-size: 11px; margin-top: 4px; }
  .message { font-size: 11px; margin-top: 4px; }
  .editor { display: flex; flex-direction: column; gap: 6px; margin-top: 6px; }
  input { border: 1px solid #d1d5db; border-radius: 6px; padding: 4px 8px; font-size: 12px; }
  .btn {
    border: 1px solid #d1d5db;
    background: #fff;
    border-radius: 8px;
    padding: 4px 10px;
    font-size: 12px;
    cursor: pointer;
  }
  .btn.on { background: #2563eb; border-color: #2563eb; color: #fff; }
  .btn-primary {
    background: #2563eb;
    border: 1px solid #2563eb;
    color: #fff;
    border-radius: 8px;
    padding: 4px 10px;
    font-size: 12px;
    cursor: pointer;
  }
  .btn:disabled,
  .btn-primary:disabled { opacity: 0.5; }
</style>
