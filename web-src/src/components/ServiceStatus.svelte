<script lang="ts">
  import type { ServiceStatus } from "../lib/types";

  let { status }: { status: ServiceStatus } = $props();

  function ageLabel(seconds: number | null): string {
    if (seconds == null) return "never";
    if (seconds < 120) return "just now";
    if (seconds < 3600) return `${Math.floor(seconds / 60)}m ago`;
    if (seconds < 86400) return `${Math.floor(seconds / 3600)}h ago`;
    return `${Math.floor(seconds / 86400)}d ago`;
  }

  function fmtDate(iso: string | null): string {
    return iso ? new Date(iso).toLocaleString() : "never";
  }

  const worker = (label: string, w: ServiceStatus["workers"]["signing_worker"]) =>
    `${label}: ${w.present ? (w.online ? `Online (${ageLabel(w.heartbeat_age_seconds)})` : "Offline") : "not enrolled"}`;
</script>

<section class="card">
  <h2>
    Service status
    <span
      class="badge"
      class:badge-error={status.status === "attention"}
      class:badge-warning={status.status === "degraded"}
      class:badge-success={status.status === "ok"}
    >
      ● {status.status}
    </span>
  </h2>
  <p class="muted">{status.reasons.join("; ")}</p>
  <ul>
    <li>{worker("Signing worker", status.workers.signing_worker)}</li>
    <li>{worker("Device service", status.workers.device_service)}</li>
    <li>
      Queue: {status.queue.pending} pending
      {#if status.queue.oldest_pending_age_seconds != null}
        · oldest {ageLabel(status.queue.oldest_pending_age_seconds)}
      {/if}
      {#if status.queue.dead_requires_attention > 0}
        · {status.queue.dead_requires_attention} dead need attention
      {/if}
    </li>
    <li>Last successful renewal: {fmtDate(status.renewals.last_successful_renewal_at)}</li>
    <li>
      Backup:
      {#if status.backup.configured}
        {status.backup.last_backup_at ? ageLabel(status.backup.age_seconds) : "none found"}{#if status.backup.stale}
          (stale){/if}
      {:else}
        freshness not configured
      {/if}
    </li>
    <li>
      Apple auth: {status.auth.authenticated}/{status.auth.accounts} authenticated{#if status.auth.needs_attention > 0}
        · {status.auth.needs_attention} need attention{/if}
    </li>
  </ul>
</section>

<style>
  .card {
    border: 1px solid #e5e7eb;
    border-radius: 12px;
    padding: 16px 20px;
    margin-bottom: 16px;
    background: #fff;
  }
  h2 { font-size: 15px; margin: 0 0 8px; }
  .muted { color: #6b7280; font-size: 12px; margin: 0 0 8px; }
  ul { margin: 0; padding-left: 18px; font-size: 13px; }
  .badge { font-size: 11px; font-weight: 600; border-radius: 999px; padding: 2px 8px; }
  .badge-error { background: #fee2e2; color: #991b1b; }
  .badge-warning { background: #fef3c7; color: #92400e; }
  .badge-success { background: #dcfce7; color: #166534; }
</style>
