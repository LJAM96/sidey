package api

// Recovery integration tests (review Phase 2): the behaviours that must
// hold when the server, a worker or a device disappears mid-workflow.
// These run against real PostgreSQL via the api_test harness: leases
// are expired by rewriting lease_expires_at, then jobs.Reap (the same
// call the scheduler makes periodically) performs recovery.

import (
	"encoding/json"
	"fmt"
	"sync"
	"testing"
	"time"

	"github.com/google/uuid"
	"sidey/internal/jobs"
	"sidey/internal/scheduler"
)

// plantSignedDeployment creates account/source/signed artifacts and an
// installation record for a deployment created by newDeployment.
func plantSignedDeployment(t *testing.T, deviceID, depID uuid.UUID, bundle string, expiry time.Time) (sourceID, signedID uuid.UUID) {
	t.Helper()
	ctx := t.Context()
	var accountID uuid.UUID
	if err := pool.QueryRow(ctx, `INSERT INTO apple_accounts (label) VALUES ($1) RETURNING id`, "acct-"+bundle).Scan(&accountID); err != nil {
		t.Fatal(err)
	}
	if err := pool.QueryRow(ctx, `
		INSERT INTO artifacts (sha256, filename, version, bundle_identifier, platform, quarantine_state)
		VALUES ($1, 'App.ipa', '1.0', $2, 'ios', 'approved') RETURNING id`,
		uuid.NewString(), bundle).Scan(&sourceID); err != nil {
		t.Fatal(err)
	}
	if err := pool.QueryRow(ctx, `
		INSERT INTO signed_artifacts (source_artifact_id, device_id, account_id, signed_bundle_identifier, profile_expiry_at)
		VALUES ($1, $2, $3, $4, $5) RETURNING id`,
		sourceID, deviceID, accountID, bundle+".TEAM", expiry).Scan(&signedID); err != nil {
		t.Fatal(err)
	}
	if _, err := pool.Exec(ctx, `
		INSERT INTO installation_records (deployment_id, provisioning_expiry_at, signed_artifact_id)
		VALUES ($1, $2, $3)`, depID, expiry, signedID); err != nil {
		t.Fatal(err)
	}
	return sourceID, signedID
}

func expireLease(t *testing.T, jobID uuid.UUID) {
	t.Helper()
	if _, err := pool.Exec(t.Context(), `
		UPDATE jobs SET lease_expires_at = now() - interval '2 minutes' WHERE id = $1`, jobID); err != nil {
		t.Fatal(err)
	}
}

func makeRetryDue(t *testing.T, jobID uuid.UUID) {
	t.Helper()
	if _, err := pool.Exec(t.Context(), `
		UPDATE jobs SET retry_at = now() - interval '1 second' WHERE id = $1`, jobID); err != nil {
		t.Fatal(err)
	}
}

func jobState(t *testing.T, jobID uuid.UUID) string {
	t.Helper()
	var state string
	if err := pool.QueryRow(t.Context(), `SELECT state FROM jobs WHERE id = $1`, jobID).Scan(&state); err != nil {
		t.Fatal(err)
	}
	return state
}

// TestRestartDuringSigningRequeuesAndCompletes: a sign job claimed by a
// worker that then disappears (server/worker restart) has its lease
// reaped back to pending and can be claimed again and completed — the
// same job row, no duplicate signing work.
func TestRestartDuringSigningRequeuesAndCompletes(t *testing.T) {
	truncate(t)
	ctx := t.Context()
	agentID, _ := enrolAgent(t, "sign-restart")
	var jobID uuid.UUID
	params, _ := json.Marshal(map[string]any{"artifact_id": uuid.NewString()})
	job, err := server.jobs.Create(ctx, "test", jobs.CreateRequest{
		JobType: jobs.JobTypeSign, Parameters: params,
		IdempotencyKey: "recovery-sign-1",
	})
	if err != nil {
		t.Fatal(err)
	}
	jobID = job.ID
	claimed, err := server.jobs.ClaimSpecific(ctx, agentID, jobID)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := server.jobs.Update(ctx, agentID, jobID, jobs.UpdateRequest{State: jobs.StateInProgress}); err != nil {
		t.Fatal(err)
	}
	if claimed.Attempt != 1 {
		t.Fatalf("attempt = %d, want 1", claimed.Attempt)
	}

	// Worker vanishes mid-sign: lease expires, reaper runs.
	expireLease(t, jobID)
	if _, err := server.jobs.Reap(ctx); err != nil {
		t.Fatal(err)
	}
	if got := jobState(t, jobID); got != jobs.StatePending {
		t.Fatalf("after reap state = %q, want pending", got)
	}

	// After the retry delay the job is claimable again and completes.
	makeRetryDue(t, jobID)
	if _, err := server.jobs.ClaimSpecific(ctx, agentID, jobID); err != nil {
		t.Fatal(err)
	}
	result, _ := json.Marshal(map[string]any{"signed_artifact_id": uuid.NewString()})
	if _, err := server.jobs.Update(ctx, agentID, jobID, jobs.UpdateRequest{
		State: jobs.StateCompleted, Result: result,
	}); err != nil {
		t.Fatal(err)
	}
	var count int
	if err := pool.QueryRow(ctx, `SELECT count(*) FROM jobs WHERE idempotency_key = 'recovery-sign-1'`).Scan(&count); err != nil {
		t.Fatal(err)
	}
	if count != 1 {
		t.Fatalf("sign job rows = %d, want exactly 1 (no duplicate signing)", count)
	}
}

// TestRestartDuringInstallationDoesNotDuplicate: an install interrupted
// after being claimed is reaped, reclaimed and completed verified; the
// installation record is created exactly once.
func TestRestartDuringInstallationDoesNotDuplicate(t *testing.T) {
	truncate(t)
	ctx := t.Context()
	agentID, apiKey := enrolAgent(t, "install-restart")
	deviceID := reportDevice(t, apiKey, "00008120-40000000000301")
	expiry := time.Now().UTC().Add(5 * 24 * time.Hour).Truncate(time.Second)
	// No pre-planted deployment: a verified standalone install enrolls
	// its own deployment + installation record (recordDirectInstall).
	var accountID, sourceID, signedID uuid.UUID
	if err := pool.QueryRow(ctx, `INSERT INTO apple_accounts (label) VALUES ('restart-acct') RETURNING id`).Scan(&accountID); err != nil {
		t.Fatal(err)
	}
	if err := pool.QueryRow(ctx, `
		INSERT INTO artifacts (sha256, filename, version, bundle_identifier, platform, quarantine_state)
		VALUES ($1, 'App.ipa', '1.0', 'com.example.restart', 'ios', 'approved') RETURNING id`,
		uuid.NewString()).Scan(&sourceID); err != nil {
		t.Fatal(err)
	}
	if err := pool.QueryRow(ctx, `
		INSERT INTO signed_artifacts (source_artifact_id, device_id, account_id, signed_bundle_identifier, profile_expiry_at)
		VALUES ($1, $2, $3, 'com.example.restart.TEAM', $4) RETURNING id`,
		sourceID, deviceID, accountID, expiry).Scan(&signedID); err != nil {
		t.Fatal(err)
	}

	params, _ := json.Marshal(map[string]any{"artifact_id": signedID.String()})
	job, err := server.jobs.Create(ctx, "test", jobs.CreateRequest{
		JobType: jobs.JobTypeInstall, DeviceID: &deviceID, Parameters: params,
		IdempotencyKey: "recovery-install-1",
	})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := server.jobs.ClaimSpecific(ctx, agentID, job.ID); err != nil {
		t.Fatal(err)
	}
	if _, err := server.jobs.Update(ctx, agentID, job.ID, jobs.UpdateRequest{State: jobs.StateInProgress}); err != nil {
		t.Fatal(err)
	}

	// Device service dies mid-install; lease expires and is reaped.
	expireLease(t, job.ID)
	if _, err := server.jobs.Reap(ctx); err != nil {
		t.Fatal(err)
	}
	if got := jobState(t, job.ID); got != jobs.StatePending {
		t.Fatalf("after reap state = %q, want pending", got)
	}
	makeRetryDue(t, job.ID)
	if _, err := server.jobs.ClaimSpecific(ctx, agentID, job.ID); err != nil {
		t.Fatal(err)
	}
	result, _ := json.Marshal(map[string]any{
		"status": "verified", "verified": true,
		"signed_bundle_identifier": "com.example.restart.TEAM",
		"profile_expiry_at":        expiry.Format(time.RFC3339),
	})
	if _, err := server.jobs.Update(ctx, agentID, job.ID, jobs.UpdateRequest{
		State: jobs.StateCompleted, Result: result,
	}); err != nil {
		t.Fatal(err)
	}
	var records int
	var state string
	if err := pool.QueryRow(ctx, `
		SELECT count(*), max(verification_state) FROM installation_records ir
		JOIN deployments dep ON dep.id = ir.deployment_id
		WHERE dep.device_id = $1`, deviceID).Scan(&records, &state); err != nil {
		t.Fatal(err)
	}
	if records != 1 {
		t.Fatalf("installation_records = %d, want exactly 1 (reap+retry must not duplicate)", records)
	}
	if state != jobs.VerificationVerified {
		t.Fatalf("verification_state = %q, want verified", state)
	}
}

// TestExpiredLeaseExhaustionGoesDead: a job that keeps losing its worker
// past max_attempts is retired to dead with requires_attention instead
// of retrying forever.
func TestExpiredLeaseExhaustionGoesDead(t *testing.T) {
	truncate(t)
	ctx := t.Context()
	agentID, _ := enrolAgent(t, "lease-exhaust")
	params, _ := json.Marshal(map[string]any{})
	job, err := server.jobs.Create(ctx, "test", jobs.CreateRequest{
		JobType: jobs.JobTypeSign, Parameters: params,
		IdempotencyKey: "recovery-sign-exhaust",
	})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := server.jobs.ClaimSpecific(ctx, agentID, job.ID); err != nil {
		t.Fatal(err)
	}
	// Simulate a job that has already burned its whole attempt budget.
	if _, err := pool.Exec(ctx, `
		UPDATE jobs SET attempt = 5, max_attempts = 5,
			lease_expires_at = now() - interval '1 minute' WHERE id = $1`, job.ID); err != nil {
		t.Fatal(err)
	}
	if _, err := server.jobs.Reap(ctx); err != nil {
		t.Fatal(err)
	}
	var state string
	var attention bool
	var reason string
	if err := pool.QueryRow(ctx,
		`SELECT state, requires_attention, COALESCE(dead_reason, '') FROM jobs WHERE id = $1`,
		job.ID).Scan(&state, &attention, &reason); err != nil {
		t.Fatal(err)
	}
	if state != jobs.StateDead || !attention || reason != "max_attempts" {
		t.Fatalf("exhausted job: state=%q attention=%v reason=%q, want dead/true/max_attempts", state, attention, reason)
	}
}

// TestTerminalSignFailureGoesDeadNotRetryLoop: a sign failure with a
// terminal category (auth) is retired to dead on reap, so a broken
// credential can never hammer Apple in a retry loop.
func TestTerminalSignFailureGoesDeadNotRetryLoop(t *testing.T) {
	truncate(t)
	ctx := t.Context()
	agentID, _ := enrolAgent(t, "sign-terminal")
	params, _ := json.Marshal(map[string]any{})
	job, err := server.jobs.Create(ctx, "test", jobs.CreateRequest{
		JobType: jobs.JobTypeSign, Parameters: params,
		IdempotencyKey: "recovery-sign-terminal",
	})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := server.jobs.ClaimSpecific(ctx, agentID, job.ID); err != nil {
		t.Fatal(err)
	}
	cat := "auth"
	details := "Apple ID session expired"
	if _, err := server.jobs.Update(ctx, agentID, job.ID, jobs.UpdateRequest{
		State: jobs.StateFailed, ErrorCategory: &cat, ErrorDetails: &details,
	}); err != nil {
		t.Fatal(err)
	}
	if _, err := server.jobs.Reap(ctx); err != nil {
		t.Fatal(err)
	}
	var state string
	var reason string
	if err := pool.QueryRow(ctx,
		`SELECT state, COALESCE(dead_reason, '') FROM jobs WHERE id = $1`, job.ID).
		Scan(&state, &reason); err != nil {
		t.Fatal(err)
	}
	if state != jobs.StateDead || reason != "terminal_error:auth" {
		t.Fatalf("terminal sign failure: state=%q reason=%q, want dead/terminal_error:auth", state, reason)
	}
}

// TestSimultaneousRefreshCreatesOneJob: concurrent refresh creation
// with the same idempotency key (scheduler + manual + retries racing)
// yields exactly one job row and one id.
func TestSimultaneousRefreshCreatesOneJob(t *testing.T) {
	truncate(t)
	ctx := t.Context()
	_, apiKey := enrolAgent(t, "simultaneous")
	deviceID := reportDevice(t, apiKey, "00008120-40000000000302")
	params, _ := json.Marshal(map[string]any{"deployment_id": uuid.NewString()})
	key := "refresh:simultaneous-cycle"

	const workers = 8
	ids := make([]uuid.UUID, workers)
	errs := make([]error, workers)
	var wg sync.WaitGroup
	for i := 0; i < workers; i++ {
		wg.Add(1)
		go func(i int) {
			defer wg.Done()
			job, err := server.jobs.CreateRefresh(ctx, "test", &deviceID, params, key, 15, "refresh")
			if err == nil {
				ids[i] = job.ID
			}
			errs[i] = err
		}(i)
	}
	wg.Wait()
	for i, err := range errs {
		if err != nil {
			t.Fatalf("worker %d: %v", i, err)
		}
		if ids[i] != ids[0] {
			t.Fatalf("worker %d got job %s, want %s (duplicate refresh created)", i, ids[i], ids[0])
		}
	}
	var count int
	if err := pool.QueryRow(ctx, `SELECT count(*) FROM jobs WHERE idempotency_key = $1`, key).Scan(&count); err != nil {
		t.Fatal(err)
	}
	if count != 1 {
		t.Fatalf("refresh rows for key = %d, want 1", count)
	}
}

// TestSimultaneousClaimOnlyOneAgentWins: two agents racing for the same
// specific job (e.g. device service restart overlapping a retry) —
// exactly one claim succeeds.
func TestSimultaneousClaimOnlyOneAgentWins(t *testing.T) {
	truncate(t)
	ctx := t.Context()
	agentA, _ := enrolAgent(t, "claim-a")
	agentB, _ := enrolAgent(t, "claim-b")
	params, _ := json.Marshal(map[string]any{})
	job, err := server.jobs.Create(ctx, "test", jobs.CreateRequest{
		JobType: jobs.JobTypeSign, Parameters: params,
		IdempotencyKey: "recovery-claim-race",
	})
	if err != nil {
		t.Fatal(err)
	}
	results := make(chan error, 2)
	for _, agent := range []uuid.UUID{agentA, agentB} {
		go func(agent uuid.UUID) {
			_, err := server.jobs.ClaimSpecific(ctx, agent, job.ID)
			results <- err
		}(agent)
	}
	successes, failures := 0, 0
	for i := 0; i < 2; i++ {
		if err := <-results; err == nil {
			successes++
		} else {
			failures++
		}
	}
	if successes != 1 || failures != 1 {
		t.Fatalf("claim race: successes=%d failures=%d, want exactly 1/1", successes, failures)
	}
}

// TestOfflineDeviceReturningBeforeExpiryGetsRefresh: a device offline
// past the scheduler recency window gets no job while offline (no
// hammering a dead tunnel), but as soon as it reconnects — still before
// expiry — the scheduler creates its refresh.
func TestOfflineDeviceReturningBeforeExpiryGetsRefresh(t *testing.T) {
	truncate(t)
	ctx := t.Context()
	_, apiKey := enrolAgent(t, "offline-return")
	deviceID := reportDevice(t, apiKey, "00008120-40000000000303")
	depID := newDeployment(t, deviceID, "offline")
	expiry := time.Now().UTC().Add(12 * time.Hour).Truncate(time.Second)
	plantSignedDeployment(t, deviceID, depID, "com.example.offline", expiry)
	sched := scheduler.NewService(pool, server.logger, server.jobs, server.audit, scheduler.DefaultLead)

	if _, err := pool.Exec(ctx, `UPDATE devices SET last_connected_at = now() - interval '30 minutes' WHERE id = $1`, deviceID); err != nil {
		t.Fatal(err)
	}
	if n, err := sched.Run(ctx); err != nil || n != 0 {
		t.Fatalf("offline device scheduled %d jobs (%v), want 0", n, err)
	}
	if _, err := pool.Exec(ctx, `UPDATE devices SET last_connected_at = now() WHERE id = $1`, deviceID); err != nil {
		t.Fatal(err)
	}
	if n, err := sched.Run(ctx); err != nil || n < 1 {
		t.Fatalf("returned device scheduled %d jobs (%v), want >= 1 before expiry", n, err)
	}
	var platform string
	if err := pool.QueryRow(ctx, `
		SELECT parameters->>'platform' FROM jobs
		WHERE job_type = 'refresh' AND device_id = $1 ORDER BY created_at DESC LIMIT 1`,
		deviceID).Scan(&platform); err != nil {
		t.Fatal(err)
	}
	if platform != "ios" {
		t.Fatalf("refresh platform = %q, want ios", platform)
	}
}

// TestSchedulerRefreshesSeveralAppsOnOneDevice: two due deployments on
// the same device each get their own refresh job in one tick.
func TestSchedulerRefreshesSeveralAppsOnOneDevice(t *testing.T) {
	truncate(t)
	ctx := t.Context()
	_, apiKey := enrolAgent(t, "multi-app")
	deviceID := reportDevice(t, apiKey, "00008120-40000000000304")
	expiry := time.Now().UTC().Add(time.Hour).Truncate(time.Second)
	for _, suffix := range []string{"multi1", "multi2"} {
		depID := newDeployment(t, deviceID, suffix)
		plantSignedDeployment(t, deviceID, depID, "com.example."+suffix, expiry)
	}
	if _, err := pool.Exec(ctx, `UPDATE devices SET last_connected_at = now() WHERE id = $1`, deviceID); err != nil {
		t.Fatal(err)
	}
	sched := scheduler.NewService(pool, server.logger, server.jobs, server.audit, scheduler.DefaultLead)
	created, err := sched.Run(ctx)
	if err != nil {
		t.Fatal(err)
	}
	if created < 2 {
		t.Fatalf("scheduler created %d jobs, want >= 2 (one per app)", created)
	}
	var distinct int
	if err := pool.QueryRow(ctx, `
		SELECT count(DISTINCT parameters->>'deployment_id') FROM jobs
		WHERE job_type = 'refresh' AND device_id = $1`, deviceID).Scan(&distinct); err != nil {
		t.Fatal(err)
	}
	if distinct != 2 {
		t.Fatalf("distinct deployments refreshed = %d, want 2", distinct)
	}
}

// TestDirectInstallFailedVerificationNotEnrolled: a standalone install
// whose result does not verify (verified=false) must not enroll the app
// in the scheduler — no deployment/installation record is created even
// though the job completed and an expiry is present.
func TestDirectInstallFailedVerificationNotEnrolled(t *testing.T) {
	truncate(t)
	ctx := t.Context()
	agentID, apiKey := enrolAgent(t, "install-unverified")
	deviceID := reportDevice(t, apiKey, "00008120-40000000000305")
	expiry := time.Now().UTC().Add(5 * 24 * time.Hour).Truncate(time.Second)
	var accountID, sourceID, signedID uuid.UUID
	if err := pool.QueryRow(ctx, `INSERT INTO apple_accounts (label) VALUES ('unverified-acct') RETURNING id`).Scan(&accountID); err != nil {
		t.Fatal(err)
	}
	if err := pool.QueryRow(ctx, `
		INSERT INTO artifacts (sha256, filename, version, bundle_identifier, platform, quarantine_state)
		VALUES ($1, 'App.ipa', '1.0', 'com.example.unverified', 'ios', 'approved') RETURNING id`,
		uuid.NewString()).Scan(&sourceID); err != nil {
		t.Fatal(err)
	}
	if err := pool.QueryRow(ctx, `
		INSERT INTO signed_artifacts (source_artifact_id, device_id, account_id, signed_bundle_identifier, profile_expiry_at)
		VALUES ($1, $2, $3, 'com.example.unverified.TEAM', $4) RETURNING id`,
		sourceID, deviceID, accountID, expiry).Scan(&signedID); err != nil {
		t.Fatal(err)
	}
	params, _ := json.Marshal(map[string]any{"artifact_id": signedID.String()})
	job, err := server.jobs.Create(ctx, "test", jobs.CreateRequest{
		JobType: jobs.JobTypeInstall, DeviceID: &deviceID, Parameters: params,
		IdempotencyKey: fmt.Sprintf("install-unverified-%s", signedID),
	})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := server.jobs.ClaimSpecific(ctx, agentID, job.ID); err != nil {
		t.Fatal(err)
	}
	result, _ := json.Marshal(map[string]any{
		"status": "missing", "verified": false,
		"profile_expiry_at": expiry.Format(time.RFC3339),
	})
	if _, err := server.jobs.Update(ctx, agentID, job.ID, jobs.UpdateRequest{
		State: jobs.StateCompleted, Result: result,
	}); err != nil {
		t.Fatal(err)
	}
	var deployments, records int
	if err := pool.QueryRow(ctx, `SELECT count(*) FROM deployments WHERE device_id = $1`, deviceID).Scan(&deployments); err != nil {
		t.Fatal(err)
	}
	if err := pool.QueryRow(ctx, `SELECT count(*) FROM installation_records`).Scan(&records); err != nil {
		t.Fatal(err)
	}
	if deployments != 0 || records != 0 {
		t.Fatalf("unverified install enrolled app: deployments=%d records=%d, want 0/0", deployments, records)
	}
}
