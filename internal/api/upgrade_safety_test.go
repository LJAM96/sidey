package api

// Database upgrade-safety test (review Phase 3): seed rows under the
// pre-000020 schema (no verification_state column), apply migration
// 000020 exactly as deploy/migrate would, and assert the backfill is
// correct, the check constraint holds, re-applying is idempotent, and
// renewal scheduling still works on the upgraded schema.

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/google/uuid"
	"sidey/internal/jobs"
	"sidey/internal/scheduler"
)

func applyMigration000020(t *testing.T) {
	t.Helper()
	path, err := filepath.Abs("../../migrations/000020_installation_verification.sql")
	if err != nil {
		t.Fatal(err)
	}
	raw, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	// Strip line comments, then execute statement by statement (pgx
	// extended protocol does not accept multi-statement strings).
	var kept []string
	for _, line := range strings.Split(string(raw), "\n") {
		if strings.HasPrefix(strings.TrimSpace(line), "--") {
			continue
		}
		kept = append(kept, line)
	}
	for _, stmt := range strings.Split(strings.Join(kept, "\n"), ";") {
		if strings.TrimSpace(stmt) == "" {
			continue
		}
		if _, err := pool.Exec(t.Context(), stmt); err != nil {
			t.Fatalf("migration statement failed: %v\n---\n%s", err, stmt)
		}
	}
}

func verificationColumnExists(t *testing.T) bool {
	t.Helper()
	var exists bool
	if err := pool.QueryRow(t.Context(), `
		SELECT EXISTS(SELECT 1 FROM information_schema.columns
			WHERE table_name = 'installation_records' AND column_name = 'verification_state')`).Scan(&exists); err != nil {
		t.Fatal(err)
	}
	return exists
}

func TestUpgrade000020BackfillsVerificationState(t *testing.T) {
	truncate(t)
	ctx := t.Context()

	// Safety net: if this test fails mid-upgrade, restore the column so
	// the rest of the suite is not poisoned.
	defer func() {
		if !verificationColumnExists(t) {
			applyMigration000020(t)
		}
	}()

	// Downgrade to the pre-000020 schema.
	for _, stmt := range []string{
		`ALTER TABLE installation_records DROP CONSTRAINT IF EXISTS chk_installation_verification_state`,
		`ALTER TABLE installation_records DROP COLUMN verification_state`,
	} {
		if _, err := pool.Exec(ctx, stmt); err != nil {
			t.Fatal(err)
		}
	}
	if verificationColumnExists(t) {
		t.Fatal("precondition: verification_state should not exist after downgrade")
	}

	// Seed under the old schema: three deployments/records covering the
	// backfill branches.
	_, apiKey := enrolAgent(t, "upgrade-000020")
	deviceID := reportDevice(t, apiKey, "00008120-40000000000401")
	now := time.Now().UTC().Truncate(time.Second)
	cases := []struct {
		suffix     string
		expiry     *time.Time
		verifiedAt *time.Time
		want       string
	}{
		{"upgrade-verified", &now, &now, jobs.VerificationVerified},
		{"upgrade-unverified", &now, nil, jobs.VerificationUnknown},
		{"upgrade-noexpiry", nil, &now, jobs.VerificationUnknown},
	}
	depIDs := make([]uuid.UUID, len(cases))
	for i, c := range cases {
		depIDs[i] = newDeployment(t, deviceID, c.suffix)
		if _, err := pool.Exec(ctx, `
			INSERT INTO installation_records (deployment_id, provisioning_expiry_at, verified_at)
			VALUES ($1, $2, $3)`, depIDs[i], c.expiry, c.verifiedAt); err != nil {
			t.Fatalf("seed %s: %v", c.suffix, err)
		}
	}

	// Apply the migration as deployment would.
	applyMigration000020(t)
	if !verificationColumnExists(t) {
		t.Fatal("verification_state missing after migration")
	}
	for i, c := range cases {
		var state string
		if err := pool.QueryRow(ctx,
			`SELECT verification_state FROM installation_records WHERE deployment_id = $1`,
			depIDs[i]).Scan(&state); err != nil {
			t.Fatal(err)
		}
		if state != c.want {
			t.Errorf("case %s: verification_state = %q, want %q", c.suffix, state, c.want)
		}
	}

	// The check constraint rejects bogus states on the upgraded schema.
	if _, err := pool.Exec(ctx, `
		INSERT INTO installation_records (deployment_id, verification_state)
		VALUES ($1, 'bogus')`, depIDs[0]); err == nil {
		t.Error("bogus verification_state accepted, want constraint violation")
	}

	// Re-applying is idempotent (ADD COLUMN IF NOT EXISTS etc.).
	applyMigration000020(t)
	var state string
	if err := pool.QueryRow(ctx,
		`SELECT verification_state FROM installation_records WHERE deployment_id = $1`,
		depIDs[0]).Scan(&state); err != nil {
		t.Fatal(err)
	}
	if state != jobs.VerificationVerified {
		t.Errorf("after idempotent re-apply: state = %q, want verified", state)
	}

	// Renewal scheduling intact on the upgraded schema: a fresh due
	// deployment (record written under the new schema) is picked up by
	// the scheduler and gets a refresh job.
	dueDep := newDeployment(t, deviceID, "upgrade-due")
	expiry := now.Add(time.Hour)
	plantSignedDeployment(t, deviceID, dueDep, "com.example.upgrade", expiry)
	if _, err := pool.Exec(ctx, `UPDATE devices SET last_connected_at = now() WHERE id = $1`, deviceID); err != nil {
		t.Fatal(err)
	}
	sched := scheduler.NewService(pool, server.logger, server.jobs, server.audit, scheduler.DefaultLead)
	created, err := sched.Run(ctx)
	if err != nil {
		t.Fatal(err)
	}
	if created < 1 {
		t.Fatalf("scheduler created %d jobs after upgrade, want >= 1", created)
	}
	var jobDep string
	if err := pool.QueryRow(ctx, `
		SELECT parameters->>'deployment_id' FROM jobs
		WHERE job_type = 'refresh' AND device_id = $1 ORDER BY created_at DESC LIMIT 1`,
		deviceID).Scan(&jobDep); err != nil {
		t.Fatal(err)
	}
	if jobDep != dueDep.String() {
		t.Fatalf("scheduled refresh for deployment %s, want %s", jobDep, dueDep)
	}
}
