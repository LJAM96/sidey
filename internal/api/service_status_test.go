package api

// Operational visibility tests (review §7 Phase 3/4 tranche): pure
// rollup rules, backup freshness from a real directory, and the
// /dashboard/service-status endpoint against seeded PostgreSQL rows.

import (
	"os"
	"path/filepath"
	"testing"
	"time"

	"github.com/google/uuid"
)

func TestOpsRollup(t *testing.T) {
	online := opsWorker{Present: true, Online: true}
	age := int64(20 * 60)
	cases := []struct {
		name string
		snap opsSnapshot
		want string
	}{
		{"all healthy", opsSnapshot{SigningWorker: online, DeviceService: online}, "ok"},
		{"worker offline degrades", opsSnapshot{SigningWorker: opsWorker{Present: true}, DeviceService: online}, "degraded"},
		{"worker missing degrades", opsSnapshot{SigningWorker: online}, "degraded"},
		{"stale queue degrades", opsSnapshot{SigningWorker: online, DeviceService: online, QueuePending: 2, OldestPendingAgeSeconds: &age}, "degraded"},
		{"fresh queue ok", opsSnapshot{SigningWorker: online, DeviceService: online, QueuePending: 1, OldestPendingAgeSeconds: func() *int64 { v := int64(30); return &v }()}, "ok"},
		{"dead needs attention", opsSnapshot{SigningWorker: online, DeviceService: online, QueueDeadNeedsAttention: 1}, "attention"},
		{"auth attention beats degraded", opsSnapshot{SigningWorker: opsWorker{}, AuthNeedsAttention: 2}, "attention"},
		{"expired renewals attention", opsSnapshot{SigningWorker: online, DeviceService: online, RenewalsExpired: 1}, "attention"},
		{"unverified degrades", opsSnapshot{SigningWorker: online, DeviceService: online, RenewalsUnverified: 1}, "degraded"},
		{"stale backup degrades", opsSnapshot{SigningWorker: online, DeviceService: online, BackupConfigured: true, BackupStale: true}, "degraded"},
		{"unconfigured backup ignored", opsSnapshot{SigningWorker: online, DeviceService: online}, "ok"},
	}
	for _, c := range cases {
		got, reasons := opsRollup(c.snap)
		if got != c.want {
			t.Errorf("%s: status = %q, want %q (reasons %v)", c.name, got, c.want, reasons)
		}
		if len(reasons) == 0 {
			t.Errorf("%s: empty reasons", c.name)
		}
	}
}

func TestBackupFreshness(t *testing.T) {
	now := time.Now().UTC().Truncate(time.Second)

	// Unconfigured.
	if configured, _, _, _ := backupFreshness("", now); configured {
		t.Error("empty dir should be unconfigured")
	}
	// Configured but missing/empty: stale, no timestamp.
	dir := t.TempDir()
	configured, lastAt, age, stale := backupFreshness(dir, now)
	if !configured || lastAt != nil || age != nil || !stale {
		t.Errorf("empty dir: configured=%v lastAt=%v age=%v stale=%v, want true/nil/nil/true", configured, lastAt, age, stale)
	}
	// A failed run leaves only its lock behind; that is not a backup.
	if err := os.WriteFile(filepath.Join(dir, ".lock"), nil, 0o600); err != nil {
		t.Fatal(err)
	}
	if _, lastAt, _, stale := backupFreshness(dir, now); lastAt != nil || !stale {
		t.Error("a lock file must not count as a backup")
	}
	// Recent backup dir: fresh, age ~1h.
	recent := filepath.Join(dir, "sidey-20261216T000000Z-abc")
	if err := os.Mkdir(recent, 0o755); err != nil {
		t.Fatal(err)
	}
	when := now.Add(-time.Hour)
	if err := os.Chtimes(recent, when, when); err != nil {
		t.Fatal(err)
	}
	configured, lastAt, age, stale = backupFreshness(dir, now)
	if !configured || lastAt == nil || stale {
		t.Fatalf("recent backup: configured=%v lastAt=%v stale=%v, want true/set/false", configured, lastAt, stale)
	}
	if *age < 3500 || *age > 3700 {
		t.Errorf("age = %d, want ≈3600", *age)
	}
	// Old backup: stale.
	old := filepath.Join(dir, "sidey-old")
	if err := os.Mkdir(old, 0o755); err != nil {
		t.Fatal(err)
	}
	oldWhen := now.Add(-30 * 24 * time.Hour)
	if err := os.Chtimes(old, oldWhen, oldWhen); err != nil {
		t.Fatal(err)
	}
	// Newest entry still wins (recent), so remove recent then re-check.
	if err := os.RemoveAll(recent); err != nil {
		t.Fatal(err)
	}
	_, _, _, stale = backupFreshness(dir, now)
	if !stale {
		t.Error("30-day-old backup should be stale")
	}
}

func nestedMap(t *testing.T, m map[string]any, key string) map[string]any {
	t.Helper()
	v, ok := m[key].(map[string]any)
	if !ok {
		t.Fatalf("missing object %q in %v", key, m)
	}
	return v
}

func num(t *testing.T, m map[string]any, key string) float64 {
	t.Helper()
	v, ok := m[key].(float64)
	if !ok {
		t.Fatalf("missing numeric %q in %v", key, m)
	}
	return v
}

func TestServiceStatusEndpoint(t *testing.T) {
	truncate(t)
	ctx := t.Context()
	now := time.Now().UTC().Truncate(time.Second)

	// Workers: signing fresh, device service stale.
	if _, err := pool.Exec(ctx, `
		INSERT INTO agents (name, role, connection_state, last_heartbeat_at)
		VALUES ('signer', 'signing_worker', 'online', $1),
		       ('devsvc', 'device_service', 'online', $2)`, now.Add(-10*time.Second), now.Add(-time.Hour)); err != nil {
		t.Fatal(err)
	}

	// Queue: one old pending, one dead+attention.
	if _, err := pool.Exec(ctx, `
		INSERT INTO jobs (job_type, state, idempotency_key, created_at)
		VALUES ('refresh', 'pending', 'ops-old-pending', $1)`, now.Add(-90*time.Minute)); err != nil {
		t.Fatal(err)
	}
	if _, err := pool.Exec(ctx, `
		INSERT INTO jobs (job_type, state, idempotency_key, requires_attention, dead_reason)
		VALUES ('sign', 'dead', 'ops-dead', true, 'terminal_error:auth')`); err != nil {
		t.Fatal(err)
	}

	// Renewals: healthy (verified, future expiry, ok refresh 2h ago),
	// unverified, and expired deployments on one device.
	_, apiKey := enrolAgent(t, "ops-status")
	deviceID := reportDevice(t, apiKey, "00008120-40000000000501")
	healthyDep := newDeployment(t, deviceID, "ops-healthy")
	plantSignedDeployment(t, deviceID, healthyDep, "com.example.opshealthy", now.Add(6*24*time.Hour))
	unverifiedDep := newDeployment(t, deviceID, "ops-unverified")
	plantSignedDeployment(t, deviceID, unverifiedDep, "com.example.opsunverified", now.Add(6*24*time.Hour))
	expiredDep := newDeployment(t, deviceID, "ops-expired")
	plantSignedDeployment(t, deviceID, expiredDep, "com.example.opsexpired", now.Add(-time.Hour))
	lastRenewal := now.Add(-2 * time.Hour)
	if _, err := pool.Exec(ctx, `
		UPDATE deployments SET last_refresh_result='ok', last_refresh_at=$2,
			next_refresh_due_at=$3 WHERE id=$1`, healthyDep, lastRenewal, now.Add(4*24*time.Hour)); err != nil {
		t.Fatal(err)
	}
	if _, err := pool.Exec(ctx, `
		UPDATE installation_records SET verification_state='verified' WHERE deployment_id=$1`, healthyDep); err != nil {
		t.Fatal(err)
	}
	if _, err := pool.Exec(ctx, `
		UPDATE deployments SET last_refresh_result='unverified' WHERE id=$1`, unverifiedDep); err != nil {
		t.Fatal(err)
	}
	if _, err := pool.Exec(ctx, `
		UPDATE installation_records SET verification_state='installed_unverified' WHERE deployment_id=$1`, unverifiedDep); err != nil {
		t.Fatal(err)
	}
	if _, err := pool.Exec(ctx, `
		UPDATE installation_records SET verification_state='verified' WHERE deployment_id=$1`, expiredDep); err != nil {
		t.Fatal(err)
	}

	// Auth: one authenticated, one locked with repeated failures.
	if _, err := pool.Exec(ctx, `
		INSERT INTO apple_accounts (label, auth_state) VALUES ('ops-ok-acct', 'authenticated'),
			('ops-locked-acct', 'authenticating')`); err != nil {
		t.Fatal(err)
	}
	if _, err := pool.Exec(ctx, `
		UPDATE apple_accounts SET locked=true, failure_count=5 WHERE label='ops-locked-acct'`); err != nil {
		t.Fatal(err)
	}

	// Backup dir with a recent backup.
	backupDir := t.TempDir()
	backupEntry := filepath.Join(backupDir, "sidey-recent")
	if err := os.Mkdir(backupEntry, 0o755); err != nil {
		t.Fatal(err)
	}
	when := now.Add(-time.Hour)
	if err := os.Chtimes(backupEntry, when, when); err != nil {
		t.Fatal(err)
	}
	t.Setenv("SIDEY_BACKUP_DIR", backupDir)

	// Unauthenticated requests are rejected.
	if res, _ := doJSON(t, "GET", "/api/v1/dashboard/service-status", "", nil); res.StatusCode != 401 {
		t.Fatalf("unauthenticated service-status = %d, want 401", res.StatusCode)
	}

	res, status := doJSON(t, "GET", "/api/v1/dashboard/service-status", adminKey, nil)
	if res.StatusCode != 200 {
		t.Fatalf("service-status = %d %v", res.StatusCode, status)
	}
	if status["status"] != "attention" {
		t.Errorf("status = %v, want attention (dead job + expired + auth)", status["status"])
	}
	reasons, _ := status["reasons"].([]any)
	if len(reasons) == 0 {
		t.Error("reasons empty, want attention explanations")
	}

	workers := nestedMap(t, status, "workers")
	signing := nestedMap(t, workers, "signing_worker")
	if signing["online"] != true {
		t.Errorf("signing_worker.online = %v, want true", signing["online"])
	}
	deviceSvc := nestedMap(t, workers, "device_service")
	if deviceSvc["online"] != false {
		t.Errorf("device_service.online = %v, want false (stale heartbeat)", deviceSvc["online"])
	}

	queue := nestedMap(t, status, "queue")
	if num(t, queue, "pending") != 1 || num(t, queue, "dead_requires_attention") != 1 {
		t.Errorf("queue = %v, want pending=1 dead_requires_attention=1", queue)
	}
	if age := num(t, queue, "oldest_pending_age_seconds"); age < 5000 {
		t.Errorf("oldest_pending_age_seconds = %v, want >=5000 (≈90m seeded)", age)
	}

	renewals := nestedMap(t, status, "renewals")
	if num(t, renewals, "healthy") != 1 || num(t, renewals, "unverified") != 1 || num(t, renewals, "expired") != 1 {
		t.Errorf("renewals = %v, want healthy=1 unverified=1 expired=1", renewals)
	}
	if got := renewals["last_successful_renewal_at"]; got == nil {
		t.Error("last_successful_renewal_at missing")
	}

	auth := nestedMap(t, status, "auth")
	// plantSignedDeployment created 3 more accounts (default counters).
	if num(t, auth, "needs_attention") != 1 {
		t.Errorf("auth.needs_attention = %v, want 1 (locked account)", auth["needs_attention"])
	}
	if num(t, auth, "authenticated") != 1 {
		t.Errorf("auth.authenticated = %v, want 1", auth["authenticated"])
	}

	backup := nestedMap(t, status, "backup")
	if backup["configured"] != true || backup["stale"] != false {
		t.Errorf("backup = %v, want configured=true stale=false", backup)
	}
	if age := num(t, backup, "age_seconds"); age < 3500 || age > 3700 {
		t.Errorf("backup age_seconds = %v, want ≈3600", age)
	}

	storage := nestedMap(t, status, "storage")
	if num(t, storage, "devices") < 1 || num(t, storage, "artifacts") < 3 {
		t.Errorf("storage = %v, want seeded counts", storage)
	}
	_ = uuid.Nil
}
