<script lang="ts">
  import type { AppleAccount } from "../lib/accounts";
  import {
    downloadCertificate,
    installLiveContainer,
    p12ExportMessage,
    p12PushMessage,
    p12TargetDevices,
    pushP12,
  } from "../lib/livecontainer";
  import type { DeviceRow } from "../lib/types";

  let {
    devices,
    accounts,
    onChanged,
  }: { devices: DeviceRow[]; accounts: AppleAccount[]; onChanged: () => void } = $props();

  let installDeviceId = $state("");
  let installAppleId = $state("auto");
  let installing = $state(false);

  let certAccountId = $state("");
  let pushDeviceId = $state("");
  let certBusy = $state(false);
  let pushBusy = $state(false);
  let password = $state<string | null>(null);
  let message = $state<string | null>(null);

  const pushTargets = $derived(p12TargetDevices(devices));

  $effect(() => {
    if (!installDeviceId && devices.length > 0) installDeviceId = devices[0].id ?? "";
    if (!certAccountId && accounts.length > 0) certAccountId = accounts[0].id ?? "";
    if (!pushDeviceId && pushTargets.length > 0) pushDeviceId = pushTargets[0].id ?? "";
  });

  function fail(e: unknown) {
    message = e instanceof Error ? e.message : String(e);
  }

  function deviceName(d: DeviceRow): string {
    return d.device_name ?? d.udid ?? "Device";
  }

  async function install(e: SubmitEvent) {
    e.preventDefault();
    if (!installDeviceId) {
      message = "Select a target device first.";
      return;
    }
    const target = devices.find((d) => d.id === installDeviceId);
    if (
      !confirm(
        `Sign and install the LiveContainer runtime on ${target ? deviceName(target) : "this device"}?`,
      )
    ) {
      return;
    }
    installing = true;
    message = null;
    try {
      await installLiveContainer(installDeviceId, installAppleId);
      message = "LiveContainer installation started. Track progress in Activity.";
      onChanged();
    } catch (err) {
      fail(err);
    } finally {
      installing = false;
    }
  }

  async function download(e: SubmitEvent) {
    e.preventDefault();
    if (!certAccountId) {
      message = "Select a signing account first.";
      return;
    }
    certBusy = true;
    message = null;
    password = null;
    try {
      const account = accounts.find((a) => a.id === certAccountId);
      const cert = await downloadCertificate(certAccountId, account?.label);
      const url = URL.createObjectURL(cert.blob);
      const link = document.createElement("a");
      link.href = url;
      link.download = cert.filename;
      document.body.appendChild(link);
      link.click();
      link.remove();
      setTimeout(() => URL.revokeObjectURL(url), 10_000);
      password = cert.password || null;
      message = password
        ? p12ExportMessage(password)
        : `Certificate exported as ${cert.filename}.`;
    } catch (err) {
      fail(err);
    } finally {
      certBusy = false;
    }
  }

  async function send(e: SubmitEvent) {
    e.preventDefault();
    if (!certAccountId) {
      message = "Select a signing account first.";
      return;
    }
    if (!pushDeviceId) {
      message = "No iOS device found. Add a device first and ensure the wireless tunnel is up.";
      return;
    }
    pushBusy = true;
    message = null;
    password = null;
    try {
      const data = await pushP12(certAccountId, pushDeviceId);
      password = data.password || null;
      message = p12PushMessage(data);
      onChanged();
    } catch (err) {
      fail(err);
    } finally {
      pushBusy = false;
    }
  }

  function copyPassword() {
    if (password) void navigator.clipboard?.writeText(password);
  }
</script>

<section class="card">
  <h2>LiveContainer</h2>
  <p class="muted">
    Install the LiveContainer host app, or move an account’s signing certificate onto the phone
    for JIT-less mode (LiveContainer → Settings → Certificates → Import).
  </p>

  <h3>Install the runtime</h3>
  <form class="row" onsubmit={install}>
    <select bind:value={installDeviceId} aria-label="LiveContainer target device">
      {#each devices as d (d.id)}
        <option value={d.id}>{deviceName(d)} ({d.model ?? d.platform})</option>
      {/each}
    </select>
    <select bind:value={installAppleId} aria-label="LiveContainer signing account">
      <option value="auto">Auto (best available account)</option>
      {#each accounts as a (a.id)}
        <option value={a.label}>{a.label} ({a.registered_app_id_count ?? 0} App IDs used)</option>
      {/each}
    </select>
    <button class="btn-primary" type="submit" disabled={installing || !devices.length}>
      {installing ? "Starting…" : "Sign & install LiveContainer"}
    </button>
  </form>

  <h3>Signing certificate (.p12)</h3>
  {#if accounts.length === 0}
    <p class="muted">Connect an Apple account first.</p>
  {:else}
    <form class="row" onsubmit={download}>
      <select bind:value={certAccountId} aria-label="Certificate signing account">
        {#each accounts as a (a.id)}
          <option value={a.id}>{a.label}</option>
        {/each}
      </select>
      <button class="btn" type="submit" disabled={certBusy}>
        {certBusy ? "Exporting…" : "🔑 Download .p12"}
      </button>
    </form>
    <form class="row" onsubmit={send}>
      <select bind:value={pushDeviceId} aria-label="Certificate push device">
        {#each pushTargets as d (d.id)}
          <option value={d.id}>{deviceName(d)}</option>
        {/each}
      </select>
      <button class="btn" type="submit" disabled={pushBusy || pushTargets.length === 0}>
        {pushBusy ? "Sending…" : "📲 Send to phone"}
      </button>
    </form>
  {/if}

  {#if password}
    <div class="password">
      <span>Password for LiveContainer import:</span>
      <code>{password}</code>
      <button class="btn" onclick={copyPassword}>Copy</button>
    </div>
  {/if}
  {#if message}<p class="message" role="status">{message}</p>{/if}
</section>

<style>
  .card { border: 1px solid #e5e7eb; border-radius: 12px; padding: 16px 20px; margin-bottom: 16px; background: #fff; }
  h2 { font-size: 15px; margin: 0 0 10px; }
  h3 { font-size: 13px; margin: 16px 0 6px; }
  .muted { color: #6b7280; font-size: 12px; }
  .row { display: flex; gap: 8px; flex-wrap: wrap; align-items: center; margin-bottom: 8px; }
  select { border: 1px solid #d1d5db; border-radius: 8px; padding: 6px 10px; }
  .btn {
    border: 1px solid #d1d5db;
    background: #fff;
    border-radius: 8px;
    padding: 5px 12px;
    font-size: 12px;
    cursor: pointer;
  }
  .btn-primary {
    background: #2563eb;
    border: 1px solid #2563eb;
    color: #fff;
    border-radius: 8px;
    padding: 6px 14px;
    cursor: pointer;
  }
  .btn:disabled,
  .btn-primary:disabled { opacity: 0.5; }
  .password {
    display: flex;
    gap: 8px;
    align-items: center;
    flex-wrap: wrap;
    margin-top: 8px;
    font-size: 12px;
  }
  .password code { background: #f3f4f6; padding: 6px 8px; border-radius: 6px; }
  .message { font-size: 13px; white-space: pre-line; margin-top: 8px; }
</style>
