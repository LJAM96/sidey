<script lang="ts">
  import { deploymentHealth } from "../lib/health";
  import type { RefreshEntry } from "../lib/types";

  let { entry }: { entry: RefreshEntry } = $props();
  const health = $derived(deploymentHealth(entry));
</script>

<span class="badge {health.badgeClass}">{health.label}</span>

<style>
  .badge {
    font-size: 11px;
    font-weight: 600;
    border-radius: 999px;
    padding: 2px 8px;
    white-space: nowrap;
  }
  .badge-error { background: #fee2e2; color: #991b1b; }
  .badge-warning { background: #fef3c7; color: #92400e; }
  .badge-success { background: #dcfce7; color: #166534; }
  .badge-neutral { background: #e5e7eb; color: #374151; }
</style>
