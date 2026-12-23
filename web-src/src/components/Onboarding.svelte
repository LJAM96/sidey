<script lang="ts">
  import { onboardingSteps, type OnboardingStep } from "../lib/health";

  let {
    serverLive,
    accountCount,
    devices,
    refRows,
    onAction,
  }: {
    serverLive: boolean;
    accountCount: number;
    devices: import("../lib/types").DeviceRow[];
    refRows: import("../lib/types").RefreshEntry[];
    onAction: (step: OnboardingStep) => void;
  } = $props();

  const steps = $derived(onboardingSteps({ serverLive, accountCount, devices, refRows }));
  const allDone = $derived(steps.every((s) => s.done));
  const nextKey = $derived(steps.find((s) => !s.done)?.key);

  const DISMISS_KEY = "sidey2.onboarding.dismissed";
  let dismissed = $state(false);
  try {
    dismissed = localStorage.getItem(DISMISS_KEY) === "1";
  } catch {
    dismissed = false;
  }
  function dismiss() {
    dismissed = true;
    try {
      localStorage.setItem(DISMISS_KEY, "1");
    } catch {}
  }
  function resume() {
    dismissed = false;
    try {
      localStorage.removeItem(DISMISS_KEY);
    } catch {}
  }
</script>

{#if dismissed && !allDone}
  <section class="card slim">
    <span>Setup guide hidden.</span>
    <button class="btn" onclick={resume}>Resume setup</button>
  </section>
{:else if !dismissed}
  <section class="card">
    <div class="head">
      <h2>Welcome to Sidey — get set up</h2>
      <button class="btn" onclick={dismiss}>Hide setup guide</button>
    </div>
    {#each steps as step (step.key)}
      <div class="step">
        <span class="marker">{step.done ? "✓" : "○"} {step.title}</span>
        <span class="badge {step.done ? 'badge-success' : 'badge-neutral'}">
          {step.done ? "done" : "todo"}
        </span>
        {#if !step.done}
          <button
            class="btn {step.key === nextKey ? 'btn-primary' : ''}"
            onclick={() => onAction(step)}
          >
            {step.actionLabel}
          </button>
        {/if}
      </div>
    {/each}
    <p class="muted">
      {#if allDone}
        You're all set ✓ — Sidey will keep your apps signed, renewed and verified.
      {:else}
        This guide re-checks automatically as you go.
      {/if}
    </p>
  </section>
{/if}

<style>
  .card {
    border: 1px solid #e5e7eb;
    border-radius: 12px;
    padding: 16px 20px;
    margin-bottom: 16px;
    background: #fff;
  }
  .card.slim { display: flex; align-items: center; gap: 10px; font-size: 13px; }
  .head { display: flex; justify-content: space-between; align-items: center; }
  h2 { font-size: 15px; margin: 0 0 8px; }
  .step { display: flex; align-items: center; gap: 10px; flex-wrap: wrap; padding: 5px 0; }
  .marker { min-width: 240px; font-weight: 600; font-size: 13px; }
  .muted { color: #6b7280; font-size: 12px; margin-top: 8px; }
  .badge { font-size: 11px; font-weight: 600; border-radius: 999px; padding: 2px 8px; }
  .badge-success { background: #dcfce7; color: #166534; }
  .badge-neutral { background: #e5e7eb; color: #374151; }
  .btn {
    border: 1px solid #d1d5db;
    background: #fff;
    border-radius: 8px;
    padding: 4px 10px;
    font-size: 12px;
    cursor: pointer;
  }
  .btn-primary { background: #2563eb; border-color: #2563eb; color: #fff; }
</style>
