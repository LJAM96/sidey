<script lang="ts">
  import { onDestroy } from "svelte";
  import { apiFetch, fetchTable } from "../lib/api";
  import type { AppleAccount } from "../lib/accounts";
  import {
    friendlyJobError,
    parseJobResult,
    sideloadPhase,
    sideloadReady,
    slotInfo,
    validateIpaFile,
    type SideloadMode,
  } from "../lib/store";
  import type { DeviceRow, JobRow } from "../lib/types";

  let {
    devices,
    accounts,
    onChanged,
    openSignal = 0,
  }: {
    devices: DeviceRow[];
    accounts: AppleAccount[];
    onChanged: () => void;
    openSignal?: number;
  } = $props();

  let file = $state<File | null>(null);
  let fileError = $state<string | null>(null);
  let mode = $state<SideloadMode>("native");
  let deviceId = $state("");
  let appleId = $state("auto");
  let running = $state(false);
  let dragOver = $state(false);
  let fileInput = $state<HTMLInputElement | null>(null);

  type StepStatus = "idle" | "active" | "done" | "failed" | "warn";
  let steps = $state<{ n: number; label: string; status: StepStatus; hint: string }[]>([
    { n: 1, label: "Upload source IPA archive to control plane", status: "idle", hint: "" },
    { n: 2, label: "Verify artifact & quarantine state", status: "idle", hint: "" },
    { n: 3, label: "Sign with selected Apple account certificate & profile", status: "idle", hint: "" },
    { n: 4, label: "Deploy to device via wireless RSD tunnel / USB", status: "idle", hint: "" },
  ]);

  let pollTimer: ReturnType<typeof setInterval> | null = null;
  onDestroy(() => {
    if (pollTimer) clearInterval(pollTimer);
  });

  // Onboarding "install" action bumps this: open the picker.
  let lastSignal = $state(0);
  $effect(() => {
    if (openSignal > lastSignal) {
      lastSignal = openSignal;
      fileInput?.click();
    }
  });

  const ready = $derived(sideloadReady(file, deviceId));
  const selectedAccount = $derived(accounts.find((a) => a.label === appleId));
  const slotLabel = $derived.by(() => {
    if (mode === "livecontainer") return "0 slots used";
    if (appleId === "auto" || !selectedAccount) return "Auto-routes to a free slot";
    const s = slotInfo(selectedAccount);
    return `${s.free}/${s.max} slots free`;
  });

  function setStep(n: number, status: StepStatus, hint = "") {
    steps = steps.map((s) => (s.n === n ? { ...s, status, hint } : s));
  }

  function pickFile(f: File | undefined) {
    if (!f) return;
    const check = validateIpaFile(f);
    if (!check.ok) {
      fileError = check.error;
      file = null;
      return;
    }
    fileError = null;
    file = f;
  }

  function humanAge(iso?: string | null): string | null {
    if (!iso) return null;
    const ms = Date.now() - new Date(iso).getTime();
    if (ms < 0 || !Number.isFinite(ms)) return null;
    const mins = Math.floor(ms / 60_000);
    if (mins < 1) return "just now";
    if (mins < 60) return `${mins} min ago`;
    const hours = Math.floor(mins / 60);
    if (hours < 24) return `${hours} h ago`;
    return `${Math.floor(hours / 24)} d ago`;
  }

  function jobParams(job: JobRow): Record<string, unknown> {
    const p = (job as { parameters?: unknown }).parameters;
    if (p && typeof p === "object") return p as Record<string, unknown>;
    if (typeof p === "string" && p) {
      try {
        return JSON.parse(p) as Record<string, unknown>;
      } catch {
        return {};
      }
    }
    return {};
  }

  async function start() {
    if (!ready || !file) return;
    running = true;
    steps = [
      { n: 1, label: "Upload source IPA archive to control plane", status: "active", hint: "" },
      { n: 2, label: "Verify artifact & quarantine state", status: "idle", hint: "" },
      {
        n: 3,
        label:
          mode === "livecontainer"
            ? "Transfer IPA to phone over wireless tunnel (no Apple signing needed)"
            : "Sign with selected Apple account certificate & profile",
        status: "idle",
        hint: "",
      },
      {
        n: 4,
        label:
          mode === "livecontainer"
            ? "Import IPA into LiveContainer on your phone"
            : "Deploy to device via wireless RSD tunnel / USB",
        status: "idle",
        hint: "",
      },
    ];

    const startedAt = Date.now();
    try {
      const uploadRes = await apiFetch(
        `/api/v1/artifacts?filename=${encodeURIComponent(file.name)}`,
        { method: "POST", headers: { "Content-Type": "application/octet-stream" }, body: file },
      );
      if (!uploadRes.ok) throw new Error(`Upload failed: ${await uploadRes.text()}`);
      const artifact = (await uploadRes.json()) as { id: string };
      setStep(1, "done");
      setStep(2, "active");

      const deployRes = await apiFetch(
        mode === "livecontainer" ? "/api/v1/admin/livecontainer/push" : "/api/v1/admin/deploy",
        {
          method: "POST",
          headers: { "Content-Type": "application/json" },
          body: JSON.stringify(
            mode === "livecontainer"
              ? { artifact_id: artifact.id, device_id: deviceId }
              : { artifact_id: artifact.id, device_id: deviceId, apple_id: appleId, auto_approve: true },
          ),
        },
      );
      if (!deployRes.ok) throw new Error(`Deployment failed: ${await deployRes.text()}`);
      const deploy = (await deployRes.json().catch(() => ({}))) as {
        sign_job_id?: string;
        job_id?: string;
      };
      setStep(2, "done");
      setStep(3, "active", "Starting…");

      const device = devices.find((d) => d.id === deviceId);
      const seen = humanAge(device?.last_connected_at);
      const preWarn =
        seen && seen !== "just now"
          ? `⚠️ Device last seen ${seen}. If this stalls, wake it and check that Tailscale is connected.`
          : null;
      if (preWarn) setStep(3, "warn", preWarn);

      const jobId = deploy.sign_job_id || deploy.job_id;
      if (!jobId) {
        setStep(3, "done");
        setStep(4, "done");
        running = false;
        onChanged();
        return;
      }

      pollTimer = setInterval(async () => {
        try {
          const rows = await fetchTable<JobRow>("/api/v1/dashboard/jobs");
          const sign = rows.find((j) => j.id === jobId);
          const install =
            mode === "livecontainer"
              ? undefined
              : rows.find((j) => j.job_type === "install" && jobParams(j).source_job_id === jobId);
          const phase = sideloadPhase({
            mode,
            signState: sign?.state,
            installState: install?.state,
            installVerified: install ? parseJobResult(install).verified === true : undefined,
          });
          const elapsed = Math.round((Date.now() - startedAt) / 1000);

          if (phase === "sign-failed" || phase === "failed") {
            if (pollTimer) clearInterval(pollTimer);
            pollTimer = null;
            const failedJob = phase === "sign-failed" ? sign : install;
            const failedStep = phase === "sign-failed" || mode === "livecontainer" ? 3 : 4;
            if (failedStep === 4) setStep(3, "done", "Signed.");
            setStep(failedStep, "failed", failedJob ? friendlyJobError(failedJob) : "Job failed.");
            running = false;
            return;
          }
          if (phase === "done-verified" || phase === "done-unverified") {
            if (pollTimer) clearInterval(pollTimer);
            pollTimer = null;
            setStep(3, "done", mode === "livecontainer" ? `IPA transferred (${elapsed}s).` : "Signed.");
            if (mode === "livecontainer") {
              setStep(4, "warn", "Now import it on the phone: LiveContainer → My Apps → ➕ → pick the .ipa in Documents.");
            } else if (phase === "done-verified") {
              setStep(4, "done", "Verified the installed bundle and version. Open the app on your device.");
            } else {
              setStep(4, "warn", "The device service did not report verification. Check the app on your device.");
            }
            running = false;
            onChanged();
            return;
          }
          const active = phase === "install-running" ? install : sign;
          if (phase === "install-running") {
            setStep(3, "done", "Signed.");
            setStep(4, "active", `Installing… ${elapsed}s elapsed. If the app is open on the device, close it.`);
            return;
          }
          const progress = `Working… attempt ${active?.attempt ?? "?"}, ${elapsed}s elapsed`;
          setStep(
            3,
            preWarn ? "warn" : "active",
            active?.error_details
              ? `${progress} · last error: ${active.error_details}`
              : preWarn
                ? `${preWarn} · ${progress}`
                : phase === "waiting-install"
                  ? "Signed. Waiting for the device service to claim the install."
                  : progress,
          );
        } catch {}
      }, 2000);
    } catch (e) {
      setStep(1, "failed", e instanceof Error ? e.message : String(e));
      running = false;
    }
  }
</script>

<section class="card">
  <h2>Sideload an IPA</h2>

  <div
    class="dropzone"
    class:over={dragOver}
    role="button"
    tabindex="0"
    onclick={() => fileInput?.click()}
    onkeydown={(e) => e.key === "Enter" && fileInput?.click()}
    ondragover={(e) => {
      e.preventDefault();
      dragOver = true;
    }}
    ondragleave={() => (dragOver = false)}
    ondrop={(e) => {
      e.preventDefault();
      dragOver = false;
      pickFile(e.dataTransfer?.files[0]);
    }}
  >
    <div class="drop-icon">📦</div>
    <div>{file ? `Selected: ${file.name} (${(file.size / 1_048_576).toFixed(2)} MB)` : "Click or drag & drop .ipa file here"}</div>
  </div>
  <input
    bind:this={fileInput}
    type="file"
    accept=".ipa"
    hidden
    onchange={(e) => pickFile((e.target as HTMLInputElement).files?.[0])}
  />
  {#if fileError}<p class="error">{fileError}</p>{/if}

  <div class="modes" role="radiogroup" aria-label="Install mode">
    <label class="mode-option">
      <input type="radio" name="deployMode" value="native" bind:group={mode} />
      <span><strong>Home Screen App (Native)</strong><small>Signs with your Apple account. Uses 1 slot · {slotLabel}</small></span>
    </label>
    <label class="mode-option">
      <input type="radio" name="deployMode" value="livecontainer" bind:group={mode} />
      <span><strong>LiveContainer Guest App (Unlimited)</strong><small>Transfers directly into LiveContainer. 0 slots used.</small></span>
    </label>
  </div>

  <div class="row">
    <label>
      Target device
      <select bind:value={deviceId}>
        <option value="">Select device…</option>
        {#each devices as d (d.id)}
          <option value={d.id}>{d.device_name ?? d.udid} ({d.model ?? d.platform})</option>
        {/each}
      </select>
    </label>
    {#if mode === "native"}
      <label>
        Signing Apple account
        <select bind:value={appleId}>
          <option value="auto">Auto (choose account with open slots)</option>
          {#each accounts as a (a.id)}
            <option value={a.label}>{a.label}</option>
          {/each}
        </select>
      </label>
    {/if}
  </div>

  <button class="btn-primary" disabled={!ready || running} onclick={() => void start()}>
    {running
      ? "Working…"
      : mode === "livecontainer"
        ? "Push & install into LiveContainer (0 slots used)"
        : "Sign & sideload as native app (uses 1 slot)"}
  </button>

  {#if steps.some((s) => s.status !== "idle")}
    <ol class="steps">
      {#each steps as s (s.n)}
        <li>
          <span class="marker marker-{s.status}">
            {s.status === "done" ? "✓" : s.status === "active" ? "⏳" : s.status === "failed" ? "✗" : s.status === "warn" ? "!" : s.n}
          </span>
          <span>{s.label}{#if s.hint}<small class="hint">{s.hint}</small>{/if}</span>
        </li>
      {/each}
    </ol>
  {/if}
</section>

<style>
  .card { border: 1px solid #e5e7eb; border-radius: 12px; padding: 16px 20px; margin-bottom: 16px; background: #fff; }
  h2 { font-size: 15px; margin: 0 0 12px; }
  .dropzone { border: 2px dashed #d1d5db; border-radius: 10px; padding: 22px; text-align: center; cursor: pointer; margin-bottom: 12px; }
  .dropzone.over { border-color: #2563eb; background: #eff6ff; }
  .drop-icon { font-size: 28px; }
  .error { color: #b91c1c; font-size: 13px; }
  .modes { display: flex; flex-direction: column; gap: 8px; margin-bottom: 12px; }
  .mode-option { display: flex; gap: 8px; align-items: flex-start; border: 1px solid #e5e7eb; border-radius: 8px; padding: 10px 12px; cursor: pointer; }
  .mode-option small { display: block; color: #6b7280; }
  .row { display: flex; gap: 12px; flex-wrap: wrap; margin-bottom: 12px; }
  label { display: flex; flex-direction: column; gap: 4px; font-size: 13px; font-weight: 600; }
  select { border: 1px solid #d1d5db; border-radius: 8px; padding: 6px 10px; font-weight: 400; }
  .btn-primary { background: #2563eb; border: 1px solid #2563eb; color: #fff; border-radius: 8px; padding: 7px 16px; cursor: pointer; }
  .btn-primary:disabled { opacity: 0.5; }
  .steps { list-style: none; padding: 0; margin: 14px 0 0; display: flex; flex-direction: column; gap: 8px; font-size: 13px; }
  .steps li { display: flex; gap: 10px; align-items: flex-start; }
  .marker { min-width: 26px; height: 26px; border-radius: 50%; background: #e5e7eb; display: inline-flex; align-items: center; justify-content: center; font-size: 12px; font-weight: 700; }
  .marker-done { background: #dcfce7; }
  .marker-active { background: #dbeafe; }
  .marker-failed { background: #fee2e2; }
  .marker-warn { background: #fef3c7; }
  .hint { display: block; color: #6b7280; font-size: 12px; }
</style>
