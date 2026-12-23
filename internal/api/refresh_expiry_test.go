package api

import (
	"encoding/json"
	"net/http"
	"testing"
	"time"

	"github.com/google/uuid"
	"sidey/internal/jobs"
	"sidey/internal/scheduler"
)

// newDeployment plants an application, channel, deployment and installation
// record for a given device, returning the deployment id.
func newDeployment(t *testing.T, deviceID uuid.UUID, suffix string) uuid.UUID {
	t.Helper()
	appID := uuid.New()
	if _, err := pool.Exec(t.Context(),
		`INSERT INTO applications (id, name) VALUES ($1, $2)`, appID, "probe-"+suffix); err != nil {
		t.Fatal(err)
	}
	var channelID uuid.UUID
	if err := pool.QueryRow(t.Context(), `
		INSERT INTO application_channels (application_id, platform, release_channel)
		VALUES ($1, 'ios', 'stable') RETURNING id`, appID).Scan(&channelID); err != nil {
		t.Fatal(err)
	}
	depID := uuid.New()
	if _, err := pool.Exec(t.Context(), `
		INSERT INTO deployments (id, device_id, channel_id)
		VALUES ($1, $2, $3)`, depID, deviceID, channelID); err != nil {
		t.Fatal(err)
	}
	return depID
}

// completeRefresh claims and completes a refresh job in three steps, mimicking
// the refresh agent: in_progress, then completed with an optional result.
func completeRefresh(t *testing.T, apiKey string, deviceID, depID uuid.UUID, result any) {
	t.Helper()
	params, err := json.Marshal(map[string]any{"deployment_id": depID.String()})
	if err != nil {
		t.Fatal(err)
	}
	job, err := server.jobs.Create(t.Context(), "test", jobs.CreateRequest{
		JobType:        jobs.JobTypeRefresh,
		DeviceID:       &deviceID,
		Parameters:     params,
		IdempotencyKey: "test:" + depID.String(),
	})
	if err != nil {
		t.Fatal(err)
	}
	agent := serverAgentID(t, apiKey)
	if _, err := server.jobs.Claim(t.Context(), agent, []uuid.UUID{deviceID}, []string{"refresh"}, 1); err != nil {
		t.Fatal(err)
	}
	if _, err := server.jobs.Update(t.Context(), agent, job.ID, jobs.UpdateRequest{State: jobs.StateInProgress}); err != nil {
		t.Fatal(err)
	}
	var raw json.RawMessage
	if result != nil {
		raw, err = json.Marshal(result)
		if err != nil {
			t.Fatal(err)
		}
	}
	req := jobs.UpdateRequest{State: jobs.StateCompleted}
	if len(raw) > 0 {
		req.Result = raw
	}
	if _, err := server.jobs.Update(t.Context(), agent, job.ID, req); err != nil {
		t.Fatal(err)
	}
}

// TestRefreshCompletedUsesReportedExpiry covers the F2 correctness change:
// a refresh job that reports the real new provisioning expiry (read from the
// signed bundle after a wireless install) drives the deployment's scheduling
// and the installation record, instead of the assumed 7-day window.
func TestRefreshCompletedUsesReportedExpiry(t *testing.T) {
	truncate(t)
	_, apiKey := enrolAgent(t, "refresh-1")
	deviceID := reportDevice(t, apiKey, "00008120-40000000000201")
	depID := newDeployment(t, deviceID, "expiry")
	if _, err := pool.Exec(t.Context(), `
		INSERT INTO installation_records (deployment_id, provisioning_expiry_at)
		VALUES ($1, $2)`, depID, time.Now()); err != nil {
		t.Fatal(err)
	}

	reported := time.Now().UTC().Add(96 * time.Hour).Truncate(time.Second)
	completeRefresh(t, apiKey, deviceID, depID, map[string]any{
		"verified":          true,
		"duration_seconds":  42,
		"profile_expiry_at": reported.Format(time.RFC3339),
	})

	// The installation record must reflect the reported expiry, and the next
	// refresh must be scheduled lead-window before it.
	var storedExpiry time.Time
	var nextDue time.Time
	var state string
	if err := pool.QueryRow(t.Context(),
		`SELECT ir.provisioning_expiry_at, dep.next_refresh_due_at, ir.verification_state
		 FROM installation_records ir JOIN deployments dep ON dep.id = ir.deployment_id
		 WHERE ir.deployment_id = $1`, depID).Scan(&storedExpiry, &nextDue, &state); err != nil {
		t.Fatal(err)
	}
	if !storedExpiry.Equal(reported) {
		t.Fatalf("recorded expiry %s != reported %s", storedExpiry, reported)
	}
	if state != jobs.VerificationVerified {
		t.Fatalf("verification_state = %q, want verified", state)
	}
	wantDue := reported.Add(-48 * time.Hour)
	if !nextDue.Equal(wantDue) {
		t.Fatalf("next due %s != %s", nextDue, wantDue)
	}
}

// TestRefreshWithoutReportedExpiryIsUnverified covers the corrected
// legacy path: a refresh completing without a reported profile expiry
// must NOT be recorded as verified from an assumed validity window.
// The previous expiry and verified_at are left untouched, the record is
// marked installed_unverified, and the next attempt is due after a
// bounded retry delay instead of expiry-minus-lead.
func TestRefreshWithoutReportedExpiryIsUnverified(t *testing.T) {
	truncate(t)
	_, apiKey := enrolAgent(t, "refresh-2")
	deviceID := reportDevice(t, apiKey, "00008120-40000000000202")
	depID := newDeployment(t, deviceID, "fallback")
	oldExpiry := time.Now().UTC().Add(-time.Hour).Truncate(time.Second)
	if _, err := pool.Exec(t.Context(), `
		INSERT INTO installation_records (deployment_id, provisioning_expiry_at)
		VALUES ($1, $2)`, depID, oldExpiry); err != nil {
		t.Fatal(err)
	}
	before := time.Now().UTC()
	completeRefresh(t, apiKey, deviceID, depID, nil)
	after := time.Now().UTC()

	var storedExpiry time.Time
	var verifiedAt *time.Time
	var state, lastResult string
	var nextDue time.Time
	if err := pool.QueryRow(t.Context(), `
		SELECT ir.provisioning_expiry_at, ir.verified_at,
		       ir.verification_state, dep.last_refresh_result, dep.next_refresh_due_at
		FROM installation_records ir JOIN deployments dep ON dep.id = ir.deployment_id
		WHERE ir.deployment_id = $1`, depID).
		Scan(&storedExpiry, &verifiedAt, &state, &lastResult, &nextDue); err != nil {
		t.Fatal(err)
	}
	if !storedExpiry.Equal(oldExpiry) {
		t.Fatalf("unverified refresh must not rewrite expiry: got %s want %s", storedExpiry, oldExpiry)
	}
	if verifiedAt != nil {
		t.Fatalf("unverified refresh must not stamp verified_at, got %s", verifiedAt)
	}
	if state != jobs.VerificationInstalledUnverified {
		t.Fatalf("verification_state = %q, want %q", state, jobs.VerificationInstalledUnverified)
	}
	if lastResult != "unverified" {
		t.Fatalf("last_refresh_result = %q, want unverified", lastResult)
	}
	// Retry is due roughly unverifiedRetryDelay (24h) after completion —
	// never derived from an assumed 7-day expiry.
	if nextDue.Before(before.Add(12*time.Hour)) || nextDue.After(after.Add(36*time.Hour)) {
		t.Fatalf("unverified retry due %s outside expected window %s..%s", nextDue, before, after)
	}
}

// TestRefreshBundleMismatchIsUnverified: a result whose observed bundle
// does not match the signed artifact's bundle must not verify, even when
// it carries an expiry.
func TestRefreshBundleMismatchIsUnverified(t *testing.T) {
	truncate(t)
	_, apiKey := enrolAgent(t, "refresh-mismatch")
	deviceID := reportDevice(t, apiKey, "00008120-40000000000203")
	depID := newDeployment(t, deviceID, "mismatch")
	ctx := t.Context()
	var accountID, sourceID, signedID uuid.UUID
	if err := pool.QueryRow(ctx, `INSERT INTO apple_accounts (label) VALUES ('mismatch-acct') RETURNING id`).Scan(&accountID); err != nil {
		t.Fatal(err)
	}
	if err := pool.QueryRow(ctx, `
		INSERT INTO artifacts (sha256, filename, version, bundle_identifier, platform, quarantine_state)
		VALUES ($1, 'App.ipa', '1.0', 'com.example.expected', 'ios', 'approved') RETURNING id`,
		uuid.NewString()).Scan(&sourceID); err != nil {
		t.Fatal(err)
	}
	expiry := time.Now().UTC().Add(5 * 24 * time.Hour).Truncate(time.Second)
	if err := pool.QueryRow(ctx, `
		INSERT INTO signed_artifacts (source_artifact_id, device_id, account_id, signed_bundle_identifier, profile_expiry_at)
		VALUES ($1, $2, $3, 'com.example.expected.TEAM', $4) RETURNING id`,
		sourceID, deviceID, accountID, expiry).Scan(&signedID); err != nil {
		t.Fatal(err)
	}
	if _, err := pool.Exec(ctx, `
		INSERT INTO installation_records (deployment_id, provisioning_expiry_at, signed_artifact_id)
		VALUES ($1, $2, $3)`, depID, time.Now(), signedID); err != nil {
		t.Fatal(err)
	}
	completeRefresh(t, apiKey, deviceID, depID, map[string]any{
		"status":                   "verified",
		"verified":                 true,
		"signed_bundle_identifier": "com.example.other.TEAM",
		"profile_expiry_at":        time.Now().UTC().Add(96 * time.Hour).Format(time.RFC3339),
		"signed_artifact_id":       signedID.String(),
	})
	var state string
	var verifiedAt *time.Time
	if err := pool.QueryRow(ctx,
		`SELECT verification_state, verified_at FROM installation_records WHERE deployment_id = $1`,
		depID).Scan(&state, &verifiedAt); err != nil {
		t.Fatal(err)
	}
	if state != jobs.VerificationInstalledUnverified || verifiedAt != nil {
		t.Fatalf("bundle mismatch must stay unverified: state=%q verified_at=%v", state, verifiedAt)
	}
}

// TestSchedulerDispatchesTvosRefreshWithPlatformAndTarget is the
// regression test for the tvOS routing bug: a due tvOS deployment must
// produce a refresh job whose parameters carry platform=tvos plus the
// paired network target, so the device service cannot default it to the
// iOS installer.
func TestSchedulerDispatchesTvosRefreshWithPlatformAndTarget(t *testing.T) {
	truncate(t)
	ctx := t.Context()
	_, apiKey := enrolAgent(t, "tvos-sched")
	deviceID := reportDevicePlatform(t, apiKey, "TVOS-UDID-0001", "tvos")
	depID := newDeployment(t, deviceID, "tvos")
	var accountID, sourceID, signedID uuid.UUID
	if err := pool.QueryRow(ctx, `INSERT INTO apple_accounts (label) VALUES ('tvos-acct') RETURNING id`).Scan(&accountID); err != nil {
		t.Fatal(err)
	}
	if err := pool.QueryRow(ctx, `
		INSERT INTO artifacts (sha256, filename, version, bundle_identifier, platform, quarantine_state)
		VALUES ($1, 'TvApp.ipa', '1.0', 'com.example.tvapp', 'tvos', 'approved') RETURNING id`,
		uuid.NewString()).Scan(&sourceID); err != nil {
		t.Fatal(err)
	}
	expiry := time.Now().UTC().Add(time.Hour).Truncate(time.Second)
	if err := pool.QueryRow(ctx, `
		INSERT INTO signed_artifacts (source_artifact_id, device_id, account_id, signed_bundle_identifier, profile_expiry_at)
		VALUES ($1, $2, $3, 'com.example.tvapp.TEAM', $4) RETURNING id`,
		sourceID, deviceID, accountID, expiry).Scan(&signedID); err != nil {
		t.Fatal(err)
	}
	if _, err := pool.Exec(ctx, `
		INSERT INTO installation_records (deployment_id, provisioning_expiry_at, signed_artifact_id)
		VALUES ($1, $2, $3)`, depID, expiry, signedID); err != nil {
		t.Fatal(err)
	}
	if _, err := pool.Exec(ctx, `
		INSERT INTO tvos_pairing_targets (device_id, address, port, identifier)
		VALUES ($1, '100.64.1.50', 49152, 'pairing-id-42')`, deviceID); err != nil {
		t.Fatal(err)
	}
	sched := scheduler.NewService(pool, server.logger, server.jobs, server.audit, scheduler.DefaultLead)
	created, err := sched.Run(ctx)
	if err != nil {
		t.Fatal(err)
	}
	if created < 1 {
		t.Fatalf("scheduler created %d jobs for due tvOS deployment, want >= 1", created)
	}
	var paramsRaw []byte
	if err := pool.QueryRow(ctx, `
		SELECT parameters FROM jobs
		WHERE job_type = 'refresh' AND device_id = $1
		ORDER BY created_at DESC LIMIT 1`, deviceID).Scan(&paramsRaw); err != nil {
		t.Fatalf("no refresh job for tvOS device: %v", err)
	}
	var params map[string]any
	if err := json.Unmarshal(paramsRaw, &params); err != nil {
		t.Fatal(err)
	}
	if params["platform"] != "tvos" {
		t.Fatalf("refresh params platform = %v, want tvos (params: %s)", params["platform"], paramsRaw)
	}
	if params["device_ip"] != "100.64.1.50" || params["device_identifier"] != "pairing-id-42" {
		t.Fatalf("tvOS network target lost in dispatch: %v", params)
	}
	if port, ok := params["device_port"].(float64); !ok || int(port) != 49152 {
		t.Fatalf("tvOS device_port = %v, want 49152", params["device_port"])
	}
	if params["device_udid"] != "TVOS-UDID-0001" {
		t.Fatalf("refresh params device_udid = %v", params["device_udid"])
	}
}

func serverAgentID(t *testing.T, apiKey string) uuid.UUID {
	t.Helper()
	var id uuid.UUID
	if err := pool.QueryRow(t.Context(),
		`SELECT id FROM agents ORDER BY created_at DESC LIMIT 1`).Scan(&id); err != nil {
		t.Fatalf("resolve agent: %v", err)
	}
	return id
}
func TestVerifiedInstallSchedulesRefreshAndUsesApprovedUpdate(t *testing.T) {
	truncate(t)
	ctx := t.Context()
	deviceDo(t, "GET", "/api/v1/device/me", nil)
	agent := sentinelAgentID(t)
	if agent == nil {
		t.Fatal("missing device service")
	}
	const udid = "00008120-0000000000000991"
	deviceDo(t, "POST", "/api/v1/device/me/devices", map[string]any{
		"devices": []map[string]string{{"udid": udid, "platform": "ios", "pairing_status": "paired"}},
	})
	readID := func(query string, args ...any) uuid.UUID {
		t.Helper()
		var id uuid.UUID
		if err := pool.QueryRow(ctx, query, args...).Scan(&id); err != nil {
			t.Fatal(err)
		}
		return id
	}
	device := readID(`SELECT id FROM devices WHERE udid = $1`, udid)
	account := readID(`INSERT INTO apple_accounts (label) VALUES ('test-app-registrar') RETURNING id`)
	makeArtifact := func(version, state string) uuid.UUID {
		return readID(`
			INSERT INTO artifacts (sha256, filename, version, bundle_identifier, platform, quarantine_state)
			VALUES ($1, 'App.ipa', $2, 'com.example.AutomaticRefresh', 'ios', $3)
			RETURNING id`, uuid.NewString(), version, state)
	}
	expiry := time.Now().UTC().Add(36 * time.Hour).Truncate(time.Second)
	makeSigned := func(source uuid.UUID, expiry time.Time) uuid.UUID {
		return readID(`
			INSERT INTO signed_artifacts (source_artifact_id, device_id, account_id, signed_bundle_identifier, profile_expiry_at)
			VALUES ($1, $2, $3, 'com.example.AutomaticRefresh.TEAM', $4) RETURNING id`,
			source, device, account, expiry)
	}
	source := makeArtifact("1.0", "approved")
	signed := makeSigned(source, expiry)
	newSource := makeArtifact("2.0", "approved")
	makeArtifact("3.0-beta", "approved")
	makeArtifact("4.0", "quarantined")
	makeResult := func(data any) json.RawMessage {
		t.Helper()
		result, err := json.Marshal(data)
		if err != nil {
			t.Fatal(err)
		}
		return result
	}
	install, err := server.jobs.Create(ctx, "test", jobs.CreateRequest{
		JobType: jobs.JobTypeInstall, DeviceID: &device, IdempotencyKey: "test-initial-install",
		Parameters: makeResult(map[string]any{"artifact_id": signed}),
	})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := server.jobs.ClaimSpecific(ctx, *agent, install.ID); err != nil {
		t.Fatal(err)
	}
	if _, err := server.jobs.Update(ctx, *agent, install.ID, jobs.UpdateRequest{
		State:  jobs.StateCompleted,
		Result: makeResult(map[string]any{"verified": true, "profile_expiry_at": expiry}),
	}); err != nil {
		t.Fatal(err)
	}
	deployment := readID(`SELECT deployment_id FROM installation_records WHERE signed_artifact_id = $1`, signed)
	if _, _, _, ok := server.resolveUpdateArtifact(ctx, deployment, source); ok {
		t.Fatal("updates enabled without consent")
	}
	res, _ := doJSON(t, "PATCH", "/api/v1/admin/deployments/"+deployment.String()+"/auto-update", adminKey, map[string]bool{"enabled": true})
	if res.StatusCode != http.StatusOK {
		t.Fatalf("enable update policy: %d", res.StatusCode)
	}
	sched := scheduler.NewService(pool, server.logger, server.jobs, server.audit, scheduler.DefaultLead)
	if _, err := pool.Exec(ctx, `UPDATE devices SET last_connected_at = now() - interval '4 minutes' WHERE id = $1`, device); err != nil {
		t.Fatal(err)
	}
	if n, err := sched.Run(ctx); err != nil || n != 0 {
		t.Fatalf("offline device: %d, %v", n, err)
	}
	if _, err := pool.Exec(ctx, `UPDATE devices SET last_connected_at = now() WHERE id = $1`, device); err != nil {
		t.Fatal(err)
	}
	if n, err := sched.Run(ctx); err != nil || n != 1 {
		t.Fatalf("schedule near expiry: %d, %v", n, err)
	}
	refreshID := readID(`SELECT id FROM jobs WHERE job_type = 'refresh' AND device_id = $1`, device)
	if _, err := server.jobs.ClaimSpecific(ctx, *agent, refreshID); err != nil {
		t.Fatal(err)
	}
	res, selection := deviceDo(t, "POST", "/api/v1/device/refresh/"+refreshID.String()+"/sign", nil)
	if res.StatusCode != http.StatusOK || selection["source_artifact_id"] != newSource.String() {
		t.Fatalf("update selection: %d %v", res.StatusCode, selection)
	}
	fallbackRes, fallback := deviceDo(t, "POST", "/api/v1/device/refresh/"+refreshID.String()+"/sign", map[string]bool{"fallback": true})
	if fallbackRes.StatusCode != http.StatusOK || fallback["source_artifact_id"] != source.String() {
		t.Fatalf("original version fallback: %d %v", fallbackRes.StatusCode, fallback)
	}

	newExpiry := expiry.Add(5 * 24 * time.Hour)
	newSigned := makeSigned(newSource, newExpiry)
	if _, err := server.jobs.Update(ctx, *agent, refreshID, jobs.UpdateRequest{State: jobs.StateCompleted,
		Result: makeResult(map[string]any{"verified": true, "profile_expiry_at": newExpiry, "signed_artifact_id": newSigned}),
	}); err != nil {
		t.Fatal(err)
	}
	var version string
	var rollback uuid.UUID
	var due time.Time
	if err := pool.QueryRow(ctx, `
		SELECT ir.installed_version, dep.rollback_artifact_id, dep.next_refresh_due_at
		FROM deployments dep JOIN installation_records ir ON ir.deployment_id = dep.id
		WHERE dep.id = $1`, deployment).Scan(&version, &rollback, &due); err != nil {
		t.Fatal(err)
	}
	if version != "2.0" || rollback != source || !due.Equal(newExpiry.Add(-scheduler.DefaultLead)) {
		t.Fatalf("install retained wrong metadata: version=%s rollback=%s due=%s", version, rollback, due)
	}
}
