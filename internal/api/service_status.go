package api

import (
	"fmt"
	"net/http"
	"os"
	"strconv"
	"strings"
	"time"
)

// Operational visibility (review §7): one server-side snapshot behind
// the dashboard Service status card — worker heartbeats, queue age,
// last successful renewal, renewal health, Apple auth attention and
// backup freshness — rolled up into ok / degraded / attention with
// human-readable reasons. Previously the dashboard derived a subset
// client-side from the raw agents/jobs tables.

const (
	// opsWorkerStaleAfter matches the dashboard's long-standing
	// "online" threshold for agent heartbeats.
	opsWorkerStaleAfter = 3 * time.Minute
	// opsQueueAgeWarnDegrades flags a pending queue nobody is draining.
	opsQueueAgeWarnDegrades = 10 * time.Minute
	// opsBackupStaleAfter: a configured backup older than this is degraded.
	opsBackupStaleAfter = 7 * 24 * time.Hour
)

type opsWorker struct {
	Present             bool       `json:"present"`
	Online              bool       `json:"online"`
	State               string     `json:"state"`
	LastHeartbeatAt     *time.Time `json:"last_heartbeat_at"`
	HeartbeatAgeSeconds *int64     `json:"heartbeat_age_seconds"`
}

type opsSnapshot struct {
	GeneratedAt time.Time `json:"generated_at"`

	SigningWorker opsWorker `json:"signing_worker"`
	DeviceService opsWorker `json:"device_service"`

	QueuePending            int        `json:"queue_pending"`
	QueueClaimed            int        `json:"queue_claimed"`
	QueueInProgress         int        `json:"queue_in_progress"`
	QueueFailed             int        `json:"queue_failed"`
	QueueDead               int        `json:"queue_dead"`
	QueueDeadNeedsAttention int        `json:"queue_dead_requires_attention"`
	OldestPendingAt         *time.Time `json:"oldest_pending_at"`
	OldestPendingAgeSeconds *int64     `json:"oldest_pending_age_seconds"`

	RenewalsDeployments     int        `json:"renewals_deployments"`
	RenewalsHealthy         int        `json:"renewals_healthy"`
	RenewalsUnverified      int        `json:"renewals_unverified"`
	RenewalsAttention       int        `json:"renewals_attention"`
	RenewalsExpired         int        `json:"renewals_expired"`
	RenewalsDueNow          int        `json:"renewals_due_now"`
	NextDueAt               *time.Time `json:"next_due_at"`
	LastSuccessfulRenewalAt *time.Time `json:"last_successful_renewal_at"`

	AuthAccounts       int `json:"auth_accounts"`
	AuthAuthenticated  int `json:"auth_authenticated"`
	AuthNeedsAttention int `json:"auth_needs_attention"`

	BackupConfigured bool       `json:"backup_configured"`
	BackupLastAt     *time.Time `json:"backup_last_at"`
	BackupAgeSeconds *int64     `json:"backup_age_seconds"`
	BackupStale      bool       `json:"backup_stale"`

	ArtifactsTotal       int `json:"artifacts_total"`
	SignedArtifactsTotal int `json:"signed_artifacts_total"`
	DevicesTotal         int `json:"devices_total"`
}

// opsRollup reduces a snapshot to an overall status and reasons.
// Attention = a human must act (dead work, locked auth, expired or
// attention-flagged renewals). Degraded = something is wrong but
// nothing has expired/broken terminally yet (worker offline, stale
// queue, unverified installs, stale backup).
func opsRollup(s opsSnapshot) (string, []string) {
	var attention, degraded []string
	if s.QueueDeadNeedsAttention > 0 {
		attention = append(attention, fmt.Sprintf("%d dead job(s) require attention", s.QueueDeadNeedsAttention))
	}
	if s.AuthNeedsAttention > 0 {
		attention = append(attention, fmt.Sprintf("%d Apple account(s) need attention (locked or repeated auth failures)", s.AuthNeedsAttention))
	}
	if s.RenewalsAttention > 0 {
		attention = append(attention, fmt.Sprintf("%d deployment(s) flagged for attention", s.RenewalsAttention))
	}
	if s.RenewalsExpired > 0 {
		attention = append(attention, fmt.Sprintf("%d app(s) past provisioning expiry", s.RenewalsExpired))
	}
	if !s.SigningWorker.Present || !s.SigningWorker.Online {
		degraded = append(degraded, "signing worker offline")
	}
	if !s.DeviceService.Present || !s.DeviceService.Online {
		degraded = append(degraded, "device service offline")
	}
	if s.OldestPendingAgeSeconds != nil && *s.OldestPendingAgeSeconds >= int64(opsQueueAgeWarnDegrades/time.Second) {
		degraded = append(degraded, "oldest pending job waiting "+durationLabel(*s.OldestPendingAgeSeconds))
	}
	if s.RenewalsUnverified > 0 {
		degraded = append(degraded, fmt.Sprintf("%d app(s) installed but unverified", s.RenewalsUnverified))
	}
	if s.BackupConfigured && s.BackupStale {
		degraded = append(degraded, "last backup is stale (>7 days)")
	}
	switch {
	case len(attention) > 0:
		return "attention", attention
	case len(degraded) > 0:
		return "degraded", degraded
	default:
		return "ok", []string{"all workers online, no queued or dead work"}
	}
}

func durationLabel(seconds int64) string {
	switch {
	case seconds < 120:
		return "just now"
	case seconds < 3600:
		return strconv.FormatInt(seconds/60, 10) + "m"
	case seconds < 86400:
		return strconv.FormatInt(seconds/3600, 10) + "h"
	default:
		return strconv.FormatInt(seconds/86400, 10) + "d"
	}
}

// backupFreshness inspects a backup destination directory (the layout
// deploy/host/backup-sidey.sh produces: one timestamped directory per
// backup). The newest entry's mtime is the last backup time.
func backupFreshness(dir string, now time.Time) (configured bool, lastAt *time.Time, ageSeconds *int64, stale bool) {
	if strings.TrimSpace(dir) == "" {
		return false, nil, nil, false
	}
	entries, err := os.ReadDir(dir)
	if err != nil || len(entries) == 0 {
		return true, nil, nil, true
	}
	var newest time.Time
	for _, e := range entries {
		// Only finished snapshots count. A failed run still touches its lock
		// and staging entries, which must not make backups look fresh.
		if !e.IsDir() || !strings.HasPrefix(e.Name(), "sidey-") {
			continue
		}
		info, err := e.Info()
		if err != nil {
			continue
		}
		if info.ModTime().After(newest) {
			newest = info.ModTime()
		}
	}
	if newest.IsZero() {
		return true, nil, nil, true
	}
	age := int64(now.Sub(newest).Seconds())
	if age < 0 {
		age = 0
	}
	t := newest
	return true, &t, &age, age >= int64(opsBackupStaleAfter/time.Second)
}

func workerFromHeartbeat(role string, heartbeat *time.Time, state string, now time.Time) opsWorker {
	w := opsWorker{Present: true, State: state}
	if heartbeat != nil {
		w.LastHeartbeatAt = heartbeat
		age := int64(now.Sub(*heartbeat).Seconds())
		if age < 0 {
			age = 0
		}
		w.HeartbeatAgeSeconds = &age
		w.Online = age < int64(opsWorkerStaleAfter/time.Second)
	}
	return w
}

func (s *Server) handleServiceStatus(w http.ResponseWriter, r *http.Request) {
	ctx := r.Context()
	now := s.now()
	snap := opsSnapshot{GeneratedAt: now}

	// Workers: most recent heartbeat per role.
	rows, err := s.pool.Query(ctx, `
		SELECT role, connection_state, last_heartbeat_at FROM agents
		WHERE role IN ('signing_worker', 'device_service')
		ORDER BY last_heartbeat_at DESC NULLS LAST`)
	if err != nil {
		s.writeError(w, http.StatusInternalServerError, "worker query failed")
		return
	}
	seen := map[string]bool{}
	for rows.Next() {
		var role, state string
		var hb *time.Time
		if err := rows.Scan(&role, &state, &hb); err != nil {
			rows.Close()
			s.writeError(w, http.StatusInternalServerError, "worker scan failed")
			return
		}
		if seen[role] {
			continue
		}
		seen[role] = true
		worker := workerFromHeartbeat(role, hb, state, now)
		switch role {
		case "signing_worker":
			snap.SigningWorker = worker
		case "device_service":
			snap.DeviceService = worker
		}
	}
	rows.Close()
	if err := rows.Err(); err != nil {
		s.writeError(w, http.StatusInternalServerError, "worker query failed")
		return
	}

	// Queue by state + oldest pending age.
	var oldestPending *time.Time
	qrows, err := s.pool.Query(ctx, `SELECT state, count(*) FROM jobs GROUP BY state`)
	if err != nil {
		s.writeError(w, http.StatusInternalServerError, "queue query failed")
		return
	}
	for qrows.Next() {
		var state string
		var n int
		if err := qrows.Scan(&state, &n); err != nil {
			qrows.Close()
			s.writeError(w, http.StatusInternalServerError, "queue scan failed")
			return
		}
		switch state {
		case "pending":
			snap.QueuePending = n
		case "claimed":
			snap.QueueClaimed = n
		case "in_progress":
			snap.QueueInProgress = n
		case "failed":
			snap.QueueFailed = n
		case "dead":
			snap.QueueDead = n
		}
	}
	qrows.Close()
	if err := qrows.Err(); err != nil {
		s.writeError(w, http.StatusInternalServerError, "queue query failed")
		return
	}
	if err := s.pool.QueryRow(ctx,
		`SELECT count(*) FROM jobs WHERE state = 'dead' AND requires_attention`).Scan(&snap.QueueDeadNeedsAttention); err != nil {
		s.writeError(w, http.StatusInternalServerError, "queue query failed")
		return
	}
	if err := s.pool.QueryRow(ctx,
		`SELECT min(created_at) FROM jobs WHERE state = 'pending'`).Scan(&oldestPending); err != nil {
		s.writeError(w, http.StatusInternalServerError, "queue query failed")
		return
	}
	if oldestPending != nil {
		snap.OldestPendingAt = oldestPending
		age := int64(now.Sub(*oldestPending).Seconds())
		if age < 0 {
			age = 0
		}
		snap.OldestPendingAgeSeconds = &age
	}

	// Renewal health across deployments.
	if err := s.pool.QueryRow(ctx, `
		SELECT
			count(*),
			count(*) FILTER (WHERE ir.verification_state = 'verified' AND ir.provisioning_expiry_at > now()),
			count(*) FILTER (WHERE ir.verification_state = 'installed_unverified' OR dep.last_refresh_result = 'unverified'),
			count(*) FILTER (WHERE dep.last_refresh_result = 'attention'),
			count(*) FILTER (WHERE ir.provisioning_expiry_at IS NOT NULL AND ir.provisioning_expiry_at < now()),
			count(*) FILTER (WHERE dep.next_refresh_due_at IS NOT NULL AND dep.next_refresh_due_at <= now())
		FROM deployments dep
		JOIN installation_records ir ON ir.deployment_id = dep.id`).Scan(
		&snap.RenewalsDeployments, &snap.RenewalsHealthy, &snap.RenewalsUnverified,
		&snap.RenewalsAttention, &snap.RenewalsExpired, &snap.RenewalsDueNow); err != nil {
		s.writeError(w, http.StatusInternalServerError, "renewal query failed")
		return
	}
	if err := s.pool.QueryRow(ctx, `
		SELECT min(next_refresh_due_at) FROM deployments
		WHERE next_refresh_due_at IS NOT NULL AND next_refresh_due_at > now()`).Scan(&snap.NextDueAt); err != nil {
		s.writeError(w, http.StatusInternalServerError, "renewal query failed")
		return
	}
	if err := s.pool.QueryRow(ctx, `
		SELECT max(last_refresh_at) FROM deployments
		WHERE last_refresh_result = 'ok'`).Scan(&snap.LastSuccessfulRenewalAt); err != nil {
		s.writeError(w, http.StatusInternalServerError, "renewal query failed")
		return
	}

	// Apple auth attention.
	if err := s.pool.QueryRow(ctx, `
		SELECT
			count(*),
			count(*) FILTER (WHERE auth_state = 'authenticated'),
			count(*) FILTER (WHERE locked OR failure_count >= 3)
		FROM apple_accounts`).Scan(
		&snap.AuthAccounts, &snap.AuthAuthenticated, &snap.AuthNeedsAttention); err != nil {
		s.writeError(w, http.StatusInternalServerError, "auth query failed")
		return
	}

	// Backup freshness (host filesystem; unset env = not configured).
	snap.BackupConfigured, snap.BackupLastAt, snap.BackupAgeSeconds, snap.BackupStale =
		backupFreshness(os.Getenv("SIDEY_BACKUP_DIR"), now)

	// Storage counts.
	if err := s.pool.QueryRow(ctx, `SELECT
		(SELECT count(*) FROM artifacts),
		(SELECT count(*) FROM signed_artifacts),
		(SELECT count(*) FROM devices)`).Scan(
		&snap.ArtifactsTotal, &snap.SignedArtifactsTotal, &snap.DevicesTotal); err != nil {
		s.writeError(w, http.StatusInternalServerError, "storage query failed")
		return
	}

	status, reasons := opsRollup(snap)
	writeJSON(w, http.StatusOK, map[string]any{
		"status":       status,
		"reasons":      reasons,
		"generated_at": snap.GeneratedAt,
		"workers": map[string]any{
			"signing_worker": snap.SigningWorker,
			"device_service": snap.DeviceService,
		},
		"queue": map[string]any{
			"pending":                    snap.QueuePending,
			"claimed":                    snap.QueueClaimed,
			"in_progress":                snap.QueueInProgress,
			"failed":                     snap.QueueFailed,
			"dead":                       snap.QueueDead,
			"dead_requires_attention":    snap.QueueDeadNeedsAttention,
			"oldest_pending_at":          snap.OldestPendingAt,
			"oldest_pending_age_seconds": snap.OldestPendingAgeSeconds,
		},
		"renewals": map[string]any{
			"deployments":                snap.RenewalsDeployments,
			"healthy":                    snap.RenewalsHealthy,
			"unverified":                 snap.RenewalsUnverified,
			"attention":                  snap.RenewalsAttention,
			"expired":                    snap.RenewalsExpired,
			"due_now":                    snap.RenewalsDueNow,
			"next_due_at":                snap.NextDueAt,
			"last_successful_renewal_at": snap.LastSuccessfulRenewalAt,
		},
		"auth": map[string]any{
			"accounts":        snap.AuthAccounts,
			"authenticated":   snap.AuthAuthenticated,
			"needs_attention": snap.AuthNeedsAttention,
		},
		"backup": map[string]any{
			"configured":     snap.BackupConfigured,
			"last_backup_at": snap.BackupLastAt,
			"age_seconds":    snap.BackupAgeSeconds,
			"stale":          snap.BackupStale,
		},
		"storage": map[string]any{
			"artifacts":        snap.ArtifactsTotal,
			"signed_artifacts": snap.SignedArtifactsTotal,
			"devices":          snap.DevicesTotal,
		},
	})
}
