import type { DeviceRow, RefreshEntry } from "./types";

/**
 * Single health model shared by every view — ported from the legacy
 * dashboard's deploymentHealth() and the iOS companion's Health enum
 * so all three surfaces agree on what "healthy" means.
 *
 * Precedence: attention > expired > unverified > unknown >
 * expiring soon > healthy.
 */
export type HealthLevel =
  | "attention"
  | "expired"
  | "unverified"
  | "unknown"
  | "expiringSoon"
  | "healthy";

export interface Health {
  level: HealthLevel;
  label: string;
  /** tailwind-free badge class kept aligned with legacy styling names */
  badgeClass: "badge-error" | "badge-warning" | "badge-success" | "badge-neutral";
}

export function deploymentHealth(
  row: RefreshEntry,
  now: Date = new Date(),
): Health {
  const unverified =
    row.verification_state === "installed_unverified" ||
    row.last_refresh_result === "unverified";
  const expiry = row.profile_expiry_at ? new Date(row.profile_expiry_at) : null;
  const expired = expiry !== null && expiry.getTime() < now.getTime();

  if (
    row.last_refresh_result === "attention" ||
    row.last_refresh_result === "failed" ||
    row.refresh_job_state === "dead"
  ) {
    return { level: "attention", label: "needs attention", badgeClass: "badge-error" };
  }
  if (expired) {
    return { level: "expired", label: "expired", badgeClass: "badge-error" };
  }
  if (unverified) {
    return {
      level: "unverified",
      label: "installed · unverified",
      badgeClass: "badge-warning",
    };
  }
  if (!expiry) {
    return { level: "unknown", label: "unknown", badgeClass: "badge-neutral" };
  }
  const days = Math.ceil((expiry.getTime() - now.getTime()) / 86_400_000);
  if (days <= 2) {
    return {
      level: "expiringSoon",
      label: `${days} day${days === 1 ? "" : "s"} left`,
      badgeClass: "badge-warning",
    };
  }
  if (days <= 7) {
    return {
      level: "expiringSoon",
      label: `${days} days left`,
      badgeClass: "badge-warning",
    };
  }
  return { level: "healthy", label: "healthy", badgeClass: "badge-success" };
}

export interface HealthSummary {
  total: number;
  healthy: number;
  expiringSoon: number;
  unverified: number;
  expired: number;
  attention: number;
  unknown: number;
  headline: string;
}

const WORST_FIRST: HealthLevel[] = [
  "attention",
  "expired",
  "unverified",
  "unknown",
  "expiringSoon",
  "healthy",
];

export function summarizeHealth(
  rows: RefreshEntry[],
  now: Date = new Date(),
): HealthSummary {
  const counts: Record<HealthLevel, number> = {
    healthy: 0,
    expiringSoon: 0,
    unverified: 0,
    expired: 0,
    attention: 0,
    unknown: 0,
  };
  for (const row of rows) counts[deploymentHealth(row, now).level] += 1;

  let headline = "All your apps are healthy";
  if (rows.length === 0) headline = "No apps installed yet";
  else if (counts.attention > 0)
    headline = `${counts.attention} app${counts.attention === 1 ? "" : "s"} need attention`;
  else if (counts.expired > 0)
    headline = `${counts.expired} expired app${counts.expired === 1 ? "" : "s"}`;
  else if (counts.unverified > 0)
    headline = `${counts.unverified} app${counts.unverified === 1 ? "" : "s"} installed but unverified`;

  return { total: rows.length, ...counts, headline };
}

export function worstOf(summary: HealthSummary): HealthLevel {
  for (const level of WORST_FIRST) {
    const key = {
      attention: "attention",
      expired: "expired",
      unverified: "unverified",
      unknown: "unknown",
      expiringSoon: "expiringSoon",
      healthy: "healthy",
    }[level] as keyof HealthSummary;
    if ((summary[key] as number) > 0) return level;
  }
  return "healthy";
}

/** Pure onboarding step model (parity with legacy renderOnboarding). */
export interface OnboardingState {
  serverLive: boolean;
  accountCount: number;
  devices: DeviceRow[];
  refRows: RefreshEntry[];
}

export interface OnboardingStep {
  key: string;
  title: string;
  done: boolean;
  actionLabel: string;
  dest: string;
}

export function onboardingSteps(
  state: OnboardingState,
  now: Date = new Date(),
): OnboardingStep[] {
  const reachable = (d: DeviceRow) => {
    if (!d.last_connected_at) return false;
    const seen = Date.parse(d.last_connected_at);
    return Number.isFinite(seen) && now.getTime() - seen < 3 * 60 * 1000;
  };
  return [
    {
      key: "server",
      title: "Check server configuration",
      done: state.serverLive,
      actionLabel: "View service status",
      dest: "overview",
    },
    {
      key: "account",
      title: "Connect Apple account",
      done: state.accountCount > 0,
      actionLabel: "Connect Apple Account",
      dest: "settings",
    },
    {
      key: "pair",
      title: "Pair your first device",
      done: state.devices.some((d) => d.pairing_status === "paired"),
      actionLabel: "Pair iPhone over USB",
      dest: "devices",
    },
    {
      key: "wireless",
      title: "Verify wireless connectivity",
      done: state.devices.some(reachable),
      actionLabel: "Recheck devices",
      dest: "devices",
    },
    {
      key: "install",
      title: "Install your first application",
      done: state.refRows.length > 0,
      actionLabel: "Choose IPA",
      dest: "library",
    },
    {
      key: "renew",
      title: "Confirm automatic renewal",
      done: state.refRows.some((r) => !!r.next_refresh_due_at),
      actionLabel: "View renewal schedule",
      dest: "overview",
    },
  ];
}
