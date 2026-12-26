package api

import (
	"bytes"
	"crypto/sha256"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"testing"
	"time"

	"github.com/google/uuid"
	"sidey/internal/jobs"
	"sidey/internal/scheduler"
)

type roundTripFunc func(*http.Request) (*http.Response, error)

func (f roundTripFunc) RoundTrip(req *http.Request) (*http.Response, error) {
	return f(req)
}

func TestGitHubReleaseSchedulesOptedInDeployment(t *testing.T) {
	truncate(t)
	ctx := t.Context()
	_, key := enrolAgent(t, "github fixture")
	device := reportDevice(t, key, "00008120-0000000000000992")
	deployment := newDeployment(t, device, "github")
	other := newDeployment(t, device, "manual")
	const bundle = "com.example.GitHubApp"
	source, _ := newApprovedArtifactWithBundle(t, bundle)
	var signed uuid.UUID
	if err := pool.QueryRow(ctx, `
		WITH account AS (INSERT INTO apple_accounts (label) VALUES ('github-fixture') RETURNING id)
		INSERT INTO signed_artifacts (source_artifact_id, device_id, account_id, signed_bundle_identifier, profile_expiry_at)
		SELECT $1, $2, id, 'com.example.GitHubApp.TEAM', now() + interval '7 days' FROM account
		RETURNING id`, source, device).Scan(&signed); err != nil {
		t.Fatal(err)
	}
	for _, id := range []uuid.UUID{deployment, other} {
		if _, err := pool.Exec(ctx, `
			INSERT INTO installation_records (deployment_id, signed_artifact_id, provisioning_expiry_at)
			VALUES ($1, $2, now() + interval '7 days')`, id, signed); err != nil {
			t.Fatal(err)
		}
	}
	res, body := doJSON(t, "PUT", "/api/v1/admin/deployments/"+deployment.String()+"/github-source", adminKey,
		map[string]string{"repository": "https://github.com/Owner/Repo", "asset_pattern": "App-*.ipa"})
	if res.StatusCode != http.StatusOK {
		t.Fatalf("save source: %d %v", res.StatusCode, body)
	}

	ipa := testIPAVersion(t, bundle, "iPhoneOS", "2.0.0")
	assetID := int64(3_000_000_001)
	prerelease := true
	downloads := 0
	fetches := 0
	client := &http.Client{Transport: roundTripFunc(func(req *http.Request) (*http.Response, error) {
		var data []byte
		switch req.URL.String() {
		case "https://api.github.com/repos/owner/repo/releases/latest":
			fetches++
			data, _ = json.Marshal(githubRelease{Prerelease: prerelease, Assets: []githubReleaseAsset{{
				ID: assetID, Name: "App-2.0.0.ipa", Size: int64(len(ipa)), State: "uploaded",
				Digest: fmt.Sprintf("sha256:%x", sha256.Sum256(ipa)),
				URL:    "https://github.com/owner/repo/releases/download/v2/App-2.0.0.ipa",
			}}})
		case "https://github.com/owner/repo/releases/download/v2/App-2.0.0.ipa":
			downloads++
			data = ipa
		default:
			t.Fatalf("unexpected URL %s", req.URL)
		}
		return &http.Response{StatusCode: 200, Body: io.NopCloser(bytes.NewReader(data))}, nil
	})}
	poll := func() {
		t.Helper()
		if err := server.syncGitHubUpdates(ctx, client); err != nil {
			t.Fatal(err)
		}
	}
	poll()
	if fetches != 0 {
		t.Fatal("polled a source without auto-update consent")
	}
	for _, id := range []uuid.UUID{deployment, other} {
		res, _ := doJSON(t, "PATCH", "/api/v1/admin/deployments/"+id.String()+"/auto-update", adminKey, map[string]bool{"enabled": true})
		if res.StatusCode != http.StatusOK {
			t.Fatal("could not opt in")
		}
	}
	poll()
	if downloads != 0 {
		t.Fatal("downloaded prerelease")
	}
	prerelease = false
	poll()
	poll()
	if downloads != 1 {
		t.Fatalf("downloaded same asset %d times", downloads)
	}

	var staged uuid.UUID
	var due time.Time
	if err := pool.QueryRow(ctx, `
		SELECT g.artifact_id, dep.next_refresh_due_at FROM github_update_sources g
		JOIN deployments dep ON dep.id = g.deployment_id WHERE g.deployment_id = $1`, deployment).Scan(&staged, &due); err != nil {
		t.Fatal(err)
	}
	if due.After(time.Now()) {
		t.Fatal("new release did not bring the scheduled refresh forward")
	}
	if found, version, _, ok := server.resolveUpdateArtifact(ctx, deployment, source); !ok || found != staged || version != "2.0.0" {
		t.Fatal("configured deployment did not select GitHub IPA")
	}
	if _, _, _, ok := server.resolveUpdateArtifact(ctx, other, source); ok {
		t.Fatal("another deployment selected an IPA that it did not trust")
	}
	sched := scheduler.NewService(pool, server.logger, server.jobs, server.audit, scheduler.DefaultLead)
	if n, err := sched.Run(ctx); err != nil || n != 1 {
		t.Fatalf("release refresh scheduling: %d, %v", n, err)
	}

	// That refresh finishes, and another release arrives on the same day.
	if _, err := pool.Exec(ctx, `UPDATE jobs SET state = 'completed' WHERE job_type = 'refresh'`); err != nil {
		t.Fatal(err)
	}
	if _, err := pool.Exec(ctx, `UPDATE deployments SET next_refresh_due_at = now() + interval '5 days' WHERE id = $1`, deployment); err != nil {
		t.Fatal(err)
	}

	// A copy downloaded by hand must not hold up auto-update; a rejected one must.
	for _, tc := range []struct{ version, before, after string }{
		{"2.1.0", "quarantined", "approved"}, {"2.2.0", "rejected", "rejected"},
	} {
		assetID++
		ipa = testIPAVersion(t, bundle, "iPhoneOS", tc.version)
		var id uuid.UUID
		if err := pool.QueryRow(ctx, `
			INSERT INTO artifacts (sha256, filename, bundle_identifier, version, platform, quarantine_state, source)
			SELECT $1, 'manual.ipa', bundle_identifier, $2, platform, $3, 'store' FROM artifacts WHERE id = $4
			RETURNING id`, fmt.Sprintf("%x", sha256.Sum256(ipa)), tc.version, tc.before, staged).Scan(&id); err != nil {
			t.Fatal(err)
		}
		poll()
		var state, note string
		if err := pool.QueryRow(ctx, `
			SELECT a.quarantine_state, g.last_error FROM github_update_sources g
			JOIN artifacts a ON a.id = $2 WHERE g.deployment_id = $1`, deployment, id).Scan(&state, &note); err != nil {
			t.Fatal(err)
		}
		if state != tc.after || (note == "") != (tc.after == "approved") {
			t.Fatalf("%s copy became %s, note %q", tc.before, state, note)
		}
		found, _, _, ok := server.resolveUpdateArtifact(ctx, deployment, source)
		if (ok && found == id) != (tc.after == "approved") {
			t.Fatalf("%s copy: selected %t", tc.before, ok && found == id)
		}
		if _, _, _, ok := server.resolveUpdateArtifact(ctx, other, source); ok {
			t.Fatal("another deployment selected the approved copy")
		}
	}

	for range 2 { // repeated ticks must not add a second job
		if _, err := sched.Run(ctx); err != nil {
			t.Fatal(err)
		}
		var pending int
		if err := pool.QueryRow(ctx, `SELECT count(*) FROM jobs WHERE job_type = 'refresh' AND state = 'pending'`).Scan(&pending); err != nil {
			t.Fatal(err)
		}
		if pending != 1 {
			t.Fatalf("second release of the day has %d pending refreshes, want 1", pending)
		}
	}

	// A release that arrives during a refresh is installed by the next one,
	// and that one does not ask for yet another.
	agent := serverAgentID(t, key)
	start := func() uuid.UUID {
		t.Helper()
		claimed, err := server.jobs.Claim(ctx, agent, []uuid.UUID{device}, []string{"refresh"}, 1)
		if err != nil || len(claimed) != 1 {
			t.Fatalf("claim refresh: %d, %v", len(claimed), err)
		}
		if _, err := server.jobs.Update(ctx, agent, claimed[0].ID, jobs.UpdateRequest{State: jobs.StateInProgress}); err != nil {
			t.Fatal(err)
		}
		return claimed[0].ID
	}
	finish := func(id uuid.UUID, wantPending int) {
		t.Helper()
		result, _ := json.Marshal(map[string]any{"verified": true, "profile_expiry_at": time.Now().Add(7 * 24 * time.Hour).UTC().Format(time.RFC3339)})
		if _, err := server.jobs.Update(ctx, agent, id, jobs.UpdateRequest{State: jobs.StateCompleted, Result: result}); err != nil {
			t.Fatal(err)
		}
		if _, err := sched.Run(ctx); err != nil {
			t.Fatal(err)
		}
		var pending int
		if err := pool.QueryRow(ctx, `SELECT count(*) FROM jobs WHERE job_type = 'refresh' AND state = 'pending'`).Scan(&pending); err != nil {
			t.Fatal(err)
		}
		if pending != wantPending {
			t.Fatalf("%d refreshes pending after one finished, want %d", pending, wantPending)
		}
	}
	running := start()
	assetID++
	ipa = testIPAVersion(t, bundle, "iPhoneOS", "2.3.0")
	poll()
	finish(running, 1)
	finish(start(), 0)

	assetID++
	ipa = testIPAVersion(t, "com.example.WrongApp", "iPhoneOS", "3.0.0")
	poll()
	var errText string
	var seen int64
	if err := pool.QueryRow(ctx, `
		SELECT last_error, last_asset_id FROM github_update_sources WHERE deployment_id = $1`, deployment).Scan(&errText, &seen); err != nil {
		t.Fatal(err)
	}
	if errText == "" || seen != assetID {
		t.Fatal("wrong bundle was not rejected")
	}
	poll()
	if downloads != 5 {
		t.Fatal("redownloaded rejected bytes")
	}

	res, _ = doJSON(t, "DELETE", "/api/v1/admin/deployments/"+deployment.String()+"/github-source", adminKey, nil)
	if res.StatusCode != http.StatusOK {
		t.Fatal("could not remove source")
	}
	if _, _, _, ok := server.resolveUpdateArtifact(ctx, deployment, source); ok {
		t.Fatal("removed source still authorized GitHub IPA")
	}
}
