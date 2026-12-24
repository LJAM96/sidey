<script lang="ts">
  import { onMount } from "svelte";
  import {
    accountStatus,
    connectAccount,
    deleteAccount,
    fetchSigningPrompts,
    promptMessage,
    submitPromptAnswer,
    validateConnectForm,
    validatePromptAnswer,
    type AppleAccount,
    type SigningPrompt,
  } from "../lib/accounts";

  let { accounts, onChanged }: { accounts: AppleAccount[]; onChanged: () => void } = $props();

  let appleId = $state("");
  let password = $state("");
  let busy = $state(false);
  let message = $state<string | null>(null);

  // 2FA prompt polling (mirrors legacy scan2FA): replaces the active
  // prompt only when its id changes.
  let prompt = $state<SigningPrompt | null>(null);
  let promptCode = $state("");
  let promptBusy = $state(false);

  async function scanPrompt() {
    const prompts = await fetchSigningPrompts();
    const next = prompts[0] ?? null;
    if (next?.id === prompt?.id) return;
    prompt = next;
    promptCode = "";
  }

  onMount(() => {
    void scanPrompt();
    const timer = setInterval(() => void scanPrompt(), 4000);
    return () => clearInterval(timer);
  });

  async function submitConnect(e: SubmitEvent) {
    e.preventDefault();
    const check = validateConnectForm(appleId, password);
    if (!check.ok) {
      message = check.error;
      return;
    }
    busy = true;
    message = null;
    try {
      await connectAccount(appleId, password);
      password = "";
      message = "Password saved. Signing in to Apple: a verification prompt should appear above within a minute.";
      onChanged();
      void scanPrompt();
    } catch (err) {
      message = err instanceof Error ? err.message : String(err);
    } finally {
      busy = false;
    }
  }

  async function remove(acc: AppleAccount) {
    if (!acc.id) return;
    if (!confirm(`Remove Apple account "${acc.label ?? acc.id}"?`)) return;
    try {
      await deleteAccount(acc.id);
      onChanged();
    } catch (err) {
      message = err instanceof Error ? err.message : String(err);
    }
  }

  async function answer(value: string) {
    if (!prompt || promptBusy) return;
    if (!validatePromptAnswer(prompt, value)) {
      message = "Enter the six-digit code from Apple, or choose a method below.";
      return;
    }
    promptBusy = true;
    try {
      await submitPromptAnswer(prompt, value);
      promptCode = "";
      message = "Response sent.";
    } catch (err) {
      message = err instanceof Error ? err.message : String(err);
    } finally {
      promptBusy = false;
      await scanPrompt();
    }
  }
</script>

<section class="card">
  <h2>Apple accounts</h2>

  {#if prompt}
    <div class="prompt" role="alert">
      <strong>{promptMessage(prompt)}</strong>
      <span class="muted">Apple wants a verification response for a sign-in in progress.</span>
      {#if prompt.method !== "choose_method"}
        <div class="row">
          <input
            bind:value={promptCode}
            inputmode="numeric"
            autocomplete="one-time-code"
            placeholder="6 digits"
            maxlength="6"
            aria-label="Verification code"
            onkeydown={(e) => e.key === "Enter" && void answer(promptCode.trim())}
          />
          <button class="btn-primary" disabled={promptBusy} onclick={() => void answer(promptCode.trim())}>
            Send code
          </button>
        </div>
      {/if}
      <div class="row">
        <button class="btn" disabled={promptBusy} onclick={() => void answer("d")}>Use trusted device</button>
        {#each prompt.numbers ?? [] as n (n.id)}
          <button class="btn" disabled={promptBusy} onclick={() => void answer(`p${n.id}`)}>
            Text ••{n.last_two_digits}
          </button>
        {/each}
        {#if prompt.method !== "choose_method"}
          <button class="btn" disabled={promptBusy} onclick={() => void answer("r")}>Resend</button>
        {/if}
        <button class="btn danger" disabled={promptBusy} onclick={() => void answer("cancel")}>Cancel sign-in</button>
      </div>
    </div>
  {/if}

  {#if accounts.length === 0}
    <p class="muted">No Apple account connected yet.</p>
  {:else}
    <ul>
      {#each accounts as acc (acc.id)}
        <li>
          <strong>{acc.label ?? acc.id}</strong>
          <span class="muted">
            {accountStatus(acc)}
            {#if acc.locked}· locked{/if}
            {#if (acc.failure_count ?? 0) > 0}· {acc.failure_count} failure(s){/if}
            {#if acc.registered_app_id_count != null}· {acc.registered_app_id_count} App IDs{/if}
          </span>
          {#if acc.id}
            <button class="btn" onclick={() => void remove(acc)}>Remove</button>
          {/if}
        </li>
      {/each}
    </ul>
  {/if}

  <form onsubmit={submitConnect}>
    <label>
      Apple ID (email)
      <input type="email" bind:value={appleId} placeholder="apple@example.com" autocomplete="off" required />
    </label>
    <label>
      Apple password
      <input type="password" bind:value={password} placeholder="Account password" autocomplete="new-password" required />
    </label>
    <button class="btn-primary" type="submit" disabled={busy}>
      {busy ? "Connecting…" : "Connect account"}
    </button>
  </form>
  <p class="muted">
    Credentials go to the signing worker only. Connecting signs in to Apple straight away. Apple
    will usually send a code, and you have three minutes to enter it above.
  </p>
  {#if message}<p class="message" role="status">{message}</p>{/if}
</section>

<style>
  .card { border: 1px solid #e5e7eb; border-radius: 12px; padding: 16px 20px; margin-bottom: 16px; background: #fff; }
  h2 { font-size: 15px; margin: 0 0 10px; }
  .muted { color: #6b7280; font-size: 12px; }
  .prompt { border: 1px solid #f59e0b; background: #fffbeb; border-radius: 8px; padding: 12px 14px; margin-bottom: 14px; display: flex; flex-direction: column; gap: 8px; }
  .row { display: flex; gap: 8px; flex-wrap: wrap; align-items: center; }
  form { display: flex; flex-direction: column; gap: 10px; max-width: 420px; margin-top: 12px; }
  label { display: flex; flex-direction: column; gap: 4px; font-size: 13px; font-weight: 600; }
  input { border: 1px solid #d1d5db; border-radius: 8px; padding: 7px 10px; font-weight: 400; }
  .btn { border: 1px solid #d1d5db; background: #fff; border-radius: 8px; padding: 4px 10px; font-size: 12px; cursor: pointer; }
  .btn.danger { color: #b91c1c; }
  .btn-primary { background: #2563eb; border: 1px solid #2563eb; color: #fff; border-radius: 8px; padding: 6px 14px; cursor: pointer; }
  .btn-primary:disabled { opacity: 0.6; }
  .message { font-size: 13px; }
  ul { margin: 0 0 8px; padding-left: 18px; font-size: 13px; }
  li { margin-bottom: 4px; }
</style>
