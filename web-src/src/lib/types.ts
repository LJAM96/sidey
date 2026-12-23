/** Types mirroring the Go dashboard API (`/api/v1/dashboard/*`). */

export interface TableResponse<T = Record<string, unknown>> {
  columns: string[];
  rows: T[];
}

export type RefreshEntry = {
  device_name?: string;
  udid?: string;
  platform?: string;
  deployment_id?: string;
  profile_expiry_at?: string | null;
  verified_at?: string | null;
  verification_state?: string;
  next_refresh_due_at?: string | null;
  last_refresh_at?: string | null;
  last_refresh_result?: string | null;
  last_refresh_error?: string | null;
  refresh_job_state?: string | null;
  app_name?: string;
  bundle_identifier?: string;
  auto_update?: boolean;
  apple_id?: string;
  github_repository?: string;
  github_asset_pattern?: string;
  catalog_github_repository?: string;
  catalog_github_asset_pattern?: string;
  github_last_checked_at?: string | null;
  github_last_error?: string | null;
};

export type DeviceRow = {
  id?: string;
  udid?: string;
  platform?: string;
  device_name?: string;
  model?: string;
  os_version?: string;
  agent_name?: string;
  pairing_status?: string;
  last_connected_at?: string | null;
};

export type JobRow = {
  id?: string;
  job_type?: string;
  state?: string;
  attempt?: number;
  progress?: number;
  error_category?: string | null;
  error_details?: string | null;
  created_at?: string;
  parameters?: unknown;
  result?: unknown;
};

export interface ServiceStatus {
  status: "ok" | "degraded" | "attention";
  reasons: string[];
  generated_at: string;
  workers: {
    signing_worker: WorkerStatus;
    device_service: WorkerStatus;
  };
  queue: {
    pending: number;
    claimed: number;
    in_progress: number;
    failed: number;
    dead: number;
    dead_requires_attention: number;
    oldest_pending_at: string | null;
    oldest_pending_age_seconds: number | null;
  };
  renewals: {
    deployments: number;
    healthy: number;
    unverified: number;
    attention: number;
    expired: number;
    due_now: number;
    next_due_at: string | null;
    last_successful_renewal_at: string | null;
  };
  auth: { accounts: number; authenticated: number; needs_attention: number };
  backup: {
    configured: boolean;
    last_backup_at: string | null;
    age_seconds: number | null;
    stale: boolean;
  };
  storage: { artifacts: number; signed_artifacts: number; devices: number };
}

type WorkerStatus = {
  present: boolean;
  online: boolean;
  state: string;
  last_heartbeat_at: string | null;
  heartbeat_age_seconds: number | null;
};
