<script lang="ts">
  import { onMount } from "svelte";
  import UsbPairingPanel from "./UsbPairingPanel.svelte";
  import {
    buildPairingPayload,
    buildTvosPairPayload,
    createDevice,
    createPairingCode,
    discoveredLabel,
    discoverTvos,
    listDeviceTokens,
    pairTvos,
    revokeDeviceToken,
    validateManualDevice,
    type DeviceToken,
    type TokenScope,
    type TvosDiscovered,
  } from "../lib/pairing";
  import { renderQr } from "../lib/qr";

  let { onChanged }: { onChanged: () => void } = $props();
  let message = $state<string | null>(null);
  const fail = (e: unknown) => (message = e instanceof Error ? e.message : String(e));

  // --- Apple TV PIN pairing ---
  let discovered = $state<TvosDiscovered[]>([]);
  let selected = $state("");
  let tvAddress = $state("");
  let tvPort = $state(49152);
  let tvIdentifier = $state("");
  let tvName = $state("");
  let tvModel = $state("");
  let tvPin = $state("");
  let tvBusy = $state(false);

  async function discover() {
    tvBusy = true;
    message = null;
    try {
      discovered = await discoverTvos();
      message = discovered.length
        ? `Found ${discovered.length} Apple TV(s). Choose one or enter the address manually.`
        : "No Apple TVs found. Enter the address and port manually.";
    } catch (e) {
      fail(e);
    } finally {
      tvBusy = false;
    }
  }

  function applyDiscovered() {
    const dev = discovered[Number(selected)];
    if (!dev) return;
    tvAddress = dev.addresses?.[0] ?? "";
    tvPort = dev.port ?? 49152;
    tvIdentifier = dev.identifier ?? "";
    if (!tvName) tvName = dev.name ?? "";
  }

  async function pairTv() {
    const built = buildTvosPairPayload({
      address: tvAddress,
      port: tvPort,
      pin: tvPin,
      identifier: tvIdentifier,
      name: tvName,
      model: tvModel,
    });
    if (!built.ok) {
      message = built.error;
      return;
    }
    tvBusy = true;
    message = null;
    try {
      const body = await pairTvos(built.payload);
      message = `Paired ${body.identifier ?? body.device_name ?? "Apple TV"}. The device is ready for installs.`;
      tvPin = "";
      onChanged();
    } catch (e) {
      fail(e);
    } finally {
      tvBusy = false;
    }
  }

  // --- Manual device registration ---
  let devName = $state("");
  let devPlatform = $state("ios");
  let devModel = $state("");
  let devUdid = $state("");
  let devOs = $state("");
  let devBusy = $state(false);

  async function registerDevice(e: SubmitEvent) {
    e.preventDefault();
    const input = { name: devName, platform: devPlatform, model: devModel, udid: devUdid, osVersion: devOs };
    const check = validateManualDevice(input);
    if (!check.ok) {
      message = check.error;
      return;
    }
    devBusy = true;
    try {
      await createDevice(input);
      message = "Device registered.";
      onChanged();
    } catch (err) {
      fail(err);
    } finally {
      devBusy = false;
    }
  }

  // --- iOS companion pairing codes + tokens ---
  let tokenName = $state("");
  let tokenScope = $state<TokenScope>("control");
  let pairPayload = $state<string | null>(null);
  let qrEl = $state<HTMLElement | null>(null);
  let tokens = $state<DeviceToken[]>([]);

  $effect(() => {
    if (qrEl && pairPayload) void renderQr(qrEl, pairPayload);
  });

  async function loadTokens() {
    try {
      tokens = await listDeviceTokens();
    } catch {
      tokens = [];
    }
  }
  onMount(() => void loadTokens());

  async function mint(e: SubmitEvent) {
    e.preventDefault();
    if (location.protocol !== "https:") {
      message = "Open Sidey over HTTPS to create a pairing code.";
      return;
    }
    try {
      const body = await createPairingCode(tokenName, tokenScope);
      pairPayload = buildPairingPayload(window.location.origin, body.code);
      message = null;
    } catch (err) {
      fail(err);
    }
  }

  async function revoke(id: string) {
    if (!confirm("Revoke this token? The paired app loses access immediately.")) return;
    try {
      await revokeDeviceToken(id);
      await loadTokens();
    } catch (err) {
      fail(err);
    }
  }

  function copyPayload() {
    if (pairPayload) void navigator.clipboard?.writeText(pairPayload);
  }
</script>

<section class="card">
  <h2>Pair a device</h2>
  <div class="row">
    <UsbPairingPanel {onChanged} />
    <span class="muted">WebUSB pairing needs the HTTPS dashboard in desktop Chrome/Edge.</span>
  </div>

  <h3>Apple TV (PIN pairing)</h3>
  <p class="muted">
    Put the TV in pairing mode (Settings → Remotes and Devices → Remote App and Devices) and
    enter the PIN it shows. The Sidey host must reach the TV’s address.
  </p>
  <div class="row">
    <button class="btn" disabled={tvBusy} onclick={() => void discover()}>Discover Apple TVs</button>
    {#if discovered.length}
      <select bind:value={selected} onchange={applyDiscovered} aria-label="Discovered Apple TVs">
        <option value="">Choose a discovered Apple TV</option>
        {#each discovered as dev, i (i)}
          <option value={i}>{discoveredLabel(dev)}</option>
        {/each}
      </select>
    {/if}
  </div>
  <form
    class="grid"
    onsubmit={(e) => {
      e.preventDefault();
      void pairTv();
    }}
  >
    <label>Address<input bind:value={tvAddress} placeholder="100.64.1.50" /></label>
    <label>Port<input type="number" bind:value={tvPort} min="1" max="65535" /></label>
    <label>Identifier<input bind:value={tvIdentifier} placeholder="(from discovery)" /></label>
    <label>Name<input bind:value={tvName} placeholder="Living Room Apple TV" /></label>
    <label>Model<input bind:value={tvModel} placeholder="Apple TV 4K" /></label>
    <label>PIN (6 digits on TV)<input bind:value={tvPin} inputmode="numeric" maxlength="6" placeholder="123456" /></label>
    <button class="btn-primary" type="submit" disabled={tvBusy}>{tvBusy ? "Working…" : "Pair Apple TV"}</button>
  </form>

  <h3>Register a device manually</h3>
  <form class="grid" onsubmit={registerDevice}>
    <label>Name<input bind:value={devName} /></label>
    <label>
      Platform
      <select bind:value={devPlatform}>
        <option value="ios">iOS</option>
        <option value="tvos">tvOS</option>
      </select>
    </label>
    <label>Model<input bind:value={devModel} /></label>
    <label>UDID<input bind:value={devUdid} required /></label>
    <label>OS version<input bind:value={devOs} /></label>
    <button class="btn-primary" type="submit" disabled={devBusy}>{devBusy ? "Saving…" : "Register device"}</button>
  </form>

  <h3>Pair the iOS companion app</h3>
  <p class="muted">
    Creates a single-use pairing code (shown once, 5-minute expiry). Scan/copy the payload into
    the Sidey iOS app. The server accepts one scope per code.
  </p>
  <form class="row" onsubmit={mint}>
    <input bind:value={tokenName} placeholder="Token name, e.g. Luke's iPhone" aria-label="Token name" />
    <select bind:value={tokenScope} aria-label="Scope">
      <option value="read">Read</option>
      <option value="control">Control</option>
    </select>
    <button class="btn-primary" type="submit">Create pairing code</button>
  </form>
  {#if pairPayload}
    <div class="payload">
      <div class="qr" bind:this={qrEl} aria-label="Pairing QR code"></div>
      <div class="payload-text">
        <code>{pairPayload}</code>
        <button class="btn" onclick={copyPayload}>Copy payload</button>
      </div>
    </div>
  {/if}
  {#if tokens.length}
    <ul>
      {#each tokens as t (t.id)}
        <li>
          <strong>{t.name}</strong>
          <span class="muted">[{(t.scopes ?? []).join(",")}]</span>
          {#if t.revoked_at}<span class="muted">revoked</span>
          {:else}<button class="btn" onclick={() => void revoke(t.id)}>Revoke</button>{/if}
        </li>
      {/each}
    </ul>
  {/if}

  {#if message}<p class="message" role="status">{message}</p>{/if}
</section>

<style>
  .card { border: 1px solid #e5e7eb; border-radius: 12px; padding: 16px 20px; margin-bottom: 16px; background: #fff; }
  h2 { font-size: 15px; margin: 0 0 10px; }
  h3 { font-size: 13px; margin: 18px 0 6px; }
  .muted { color: #6b7280; font-size: 12px; }
  .row { display: flex; gap: 8px; flex-wrap: wrap; align-items: center; margin-bottom: 8px; }
  .grid { display: flex; flex-direction: column; gap: 10px; max-width: 420px; margin-top: 8px; }
  label { display: flex; flex-direction: column; gap: 4px; font-size: 13px; font-weight: 600; }
  input, select { border: 1px solid #d1d5db; border-radius: 8px; padding: 7px 10px; font-weight: 400; }
  .btn { border: 1px solid #d1d5db; background: #fff; border-radius: 8px; padding: 5px 12px; font-size: 12px; cursor: pointer; }
  .btn-primary { background: #2563eb; border: 1px solid #2563eb; color: #fff; border-radius: 8px; padding: 6px 14px; cursor: pointer; align-self: flex-start; }
  .btn-primary:disabled { opacity: 0.6; }
  .payload { display: flex; gap: 8px; align-items: center; flex-wrap: wrap; margin: 8px 0; }
  .payload-text { display: flex; gap: 8px; align-items: center; flex-wrap: wrap; }
  .qr { background: #fff; padding: 8px; border-radius: 8px; border: 1px solid #e5e7eb; }
  .qr :global(img),
  .qr :global(canvas) { display: block; }
  .payload code { background: #f3f4f6; padding: 8px; border-radius: 6px; word-break: break-all; font-size: 12px; }
  .message { font-size: 13px; }
  ul { margin: 6px 0; padding-left: 18px; font-size: 13px; }
</style>
