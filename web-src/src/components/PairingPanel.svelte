<script lang="ts">
  import { onMount } from "svelte";
  import UsbPairingPanel from "./UsbPairingPanel.svelte";
  import {
    buildPairingPayload,
    createDevice,
    createPairingCode,
    discoveredLabel,
    discoverTvos,
    listDeviceTokens,
    finishTvosPairing,
    revokeDeviceToken,
    startTvosPairing,
    validateManualDevice,
    validateTvosPin,
    type DeviceToken,
    type TokenScope,
    type TvosDiscovered,
    type TvosPairResult,
  } from "../lib/pairing";
  import { renderQr } from "../lib/qr";

  let { onChanged }: { onChanged: () => void } = $props();
  let message = $state<string | null>(null);
  const fail = (e: unknown) => (message = e instanceof Error ? e.message : String(e));

  // --- Apple TV PIN pairing ---
  let discovered = $state<TvosDiscovered[]>([]);
  let tvAddress = $state("");
  let tvSession = $state<string | null>(null);
  let tvPin = $state("");
  let tvBusy = $state(false);
  let tvMessage = $state<string | null>(null);

  async function tvStep(progress: string, step: () => Promise<void>) {
    tvBusy = true;
    tvMessage = progress;
    try {
      await step();
    } catch (e) {
      tvSession = null;
      tvMessage = e instanceof Error ? e.message : String(e);
    } finally {
      tvBusy = false;
    }
  }

  const discover = () =>
    tvStep("Looking for Apple TVs…", async () => {
      discovered = await discoverTvos();
      if (discovered.length && !tvAddress) tvAddress = discovered[0].addresses?.[0] ?? "";
      tvMessage = discovered.length ? null : "No Apple TV found. Enter its address below.";
    });

  function showTvResult(result: TvosPairResult) {
    tvPin = "";
    if (result.status === "pin_required" && result.session) {
      tvSession = result.session;
      tvMessage = "Your Apple TV is showing a PIN. Enter it here within 3 minutes.";
      return;
    }
    tvSession = null;
    tvMessage = `${result.device_name || "Apple TV"} is paired and ready for apps.`;
    onChanged();
  }

  const connectTv = () =>
    tvStep("Contacting the Apple TV. This can take a minute…", async () =>
      showTvResult(await startTvosPairing(tvAddress)));

  function sendTvPin() {
    if (!tvSession) return;
    // Checked here so a typo does not end the session.
    if (!validateTvosPin(tvPin)) {
      tvMessage = "The PIN has 6 digits.";
      return;
    }
    const session = tvSession;
    void tvStep("Pairing and testing the connection…", async () =>
      showTvResult(await finishTvosPairing(session, tvPin)));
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
    On the TV, open Settings → Remotes and Devices → Remote App and Devices and stay on that screen.
    Then connect from here: the TV shows a PIN to enter below.
  </p>
  {#if tvSession}
    <form
      class="row"
      onsubmit={(e) => {
        e.preventDefault();
        sendTvPin();
      }}
    >
      <input
        bind:value={tvPin}
        inputmode="numeric"
        autocomplete="off"
        maxlength="6"
        placeholder="6-digit PIN"
        aria-label="PIN shown on the Apple TV"
      />
      <button class="btn-primary" type="submit" disabled={tvBusy}>{tvBusy ? "Pairing…" : "Pair"}</button>
      <button class="btn" type="button" disabled={tvBusy} onclick={() => { tvSession = null; tvMessage = null; }}>Start again</button>
    </form>
  {:else}
    <div class="row">
      <button class="btn" disabled={tvBusy} onclick={() => void discover()}>Find Apple TVs</button>
      {#each discovered as dev, i (i)}
        <button class="btn" disabled={tvBusy} onclick={() => (tvAddress = dev.addresses?.[0] ?? "")}>{discoveredLabel(dev)}</button>
      {/each}
    </div>
    <form
      class="row"
      onsubmit={(e) => {
        e.preventDefault();
        void connectTv();
      }}
    >
      <input bind:value={tvAddress} placeholder="Tailscale or local address" aria-label="Apple TV address" />
      <button class="btn-primary" type="submit" disabled={tvBusy}>{tvBusy ? "Working…" : "Connect"}</button>
    </form>
  {/if}
  {#if tvMessage}<p class="message" role="status">{tvMessage}</p>{/if}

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
