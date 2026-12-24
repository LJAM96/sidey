package api

import (
	"bufio"
	"encoding/json"
	"net"
	"net/http"
	"os"
	"path/filepath"
	"testing"

	"github.com/google/uuid"
)

// fakeTvosHost answers one request per connection, like tvos-pair.py.
func fakeTvosHost(t *testing.T, answer func(map[string]any) map[string]any) {
	t.Helper()
	dir, err := os.MkdirTemp("/tmp", "sidey") // socket paths must stay short
	if err != nil {
		t.Fatal(err)
	}
	path := filepath.Join(dir, "tv.sock")
	listener, err := net.Listen("unix", path)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { listener.Close(); os.RemoveAll(dir) })
	t.Setenv("SIDEY_TVOS_PAIRING_SOCKET", path)
	go func() {
		for {
			conn, err := listener.Accept()
			if err != nil {
				return
			}
			line, _ := bufio.NewReader(conn).ReadBytes('\n')
			var request map[string]any
			_ = json.Unmarshal(line, &request)
			_ = json.NewEncoder(conn).Encode(answer(request))
			conn.Close()
		}
	}()
}

func TestTvosPairingStartsThenTakesThePin(t *testing.T) {
	truncate(t)
	agentID, _ := enrolAgent(t, "device-host")
	if _, err := pool.Exec(t.Context(), `UPDATE agents SET role = 'device_service' WHERE id = $1`, agentID); err != nil {
		t.Fatal(err)
	}
	fakeTvosHost(t, func(request map[string]any) map[string]any {
		if request["op"] == "start" {
			return map[string]any{"ok": true, "needs_pin": true, "session": "s1"}
		}
		if request["session"] != "s1" || request["pin"] != "123456" {
			return map[string]any{"ok": false, "error": "wrong request"}
		}
		return map[string]any{"ok": true, "needs_pin": false, "device": map[string]any{
			"name": "Bedroom", "udid": "00008020-TV", "model": "AppleTV11,1", "os_version": "26.2",
			"address": "100.64.0.9", "port": 49152, "identifier": "tvos-100-64-0-9",
		}}
	})

	res, body := doJSON(t, "POST", "/api/v1/admin/tvos/pairing/start", adminKey, map[string]any{"address": "100.64.0.9"})
	if res.StatusCode != http.StatusOK || body["status"] != "pin_required" || body["session"] != "s1" {
		t.Fatalf("start: %d %v", res.StatusCode, body)
	}
	res, body = doJSON(t, "POST", "/api/v1/admin/tvos/pairing", adminKey, map[string]any{"session": "s1", "pin": "123456"})
	if res.StatusCode != http.StatusCreated || body["device_name"] != "Bedroom" {
		t.Fatalf("finish: %d %v", res.StatusCode, body)
	}

	// Without an owning agent the scheduler would never renew its apps.
	var owner, address, identifier string
	if err := pool.QueryRow(t.Context(), `
		SELECT d.agent_id::text, t.address, t.identifier
		FROM devices d JOIN tvos_pairing_targets t ON t.device_id = d.id
		WHERE d.udid = '00008020-TV' AND d.platform = 'tvos'`).Scan(&owner, &address, &identifier); err != nil {
		t.Fatal(err)
	}
	if owner != agentID.String() || address != "100.64.0.9" || identifier != "tvos-100-64-0-9" {
		t.Fatalf("saved %s %s %s", owner, address, identifier)
	}
}

// TestManualRefreshReachesTheAppleTV: without the platform and address the
// device service would send an Apple TV renewal to the iPhone installer.
func TestManualRefreshReachesTheAppleTV(t *testing.T) {
	truncate(t)
	ctx := t.Context()
	var deviceID, artifactID, accountID, signedID uuid.UUID
	for _, step := range []struct {
		into  *uuid.UUID
		query string
		args  func() []any
	}{
		{&deviceID, `INSERT INTO devices (udid, platform, device_name) VALUES ('TV-1', 'tvos', 'Bedroom') RETURNING id`, func() []any { return nil }},
		{&artifactID, `INSERT INTO artifacts (sha256, filename) VALUES ('src', 'app.ipa') RETURNING id`, func() []any { return nil }},
		{&accountID, `INSERT INTO apple_accounts (label) VALUES ('tv@example.com') RETURNING id`, func() []any { return nil }},
		{&signedID, `INSERT INTO signed_artifacts (source_artifact_id, account_id, device_id, signed_ipa_sha256) VALUES ($1, $2, $3, 'signed') RETURNING id`, func() []any { return []any{artifactID, accountID, deviceID} }},
	} {
		if err := pool.QueryRow(ctx, step.query, step.args()...).Scan(step.into); err != nil {
			t.Fatalf("%s: %v", step.query, err)
		}
	}
	deploymentID := newDeployment(t, deviceID, "tv")
	if _, err := pool.Exec(ctx, `
		INSERT INTO installation_records (deployment_id, signed_artifact_id, provisioning_expiry_at)
		VALUES ($1, $2, now() + interval '7 days')`, deploymentID, signedID); err != nil {
		t.Fatal(err)
	}
	if _, err := pool.Exec(ctx, `
		INSERT INTO tvos_pairing_targets (device_id, address, port, identifier, paired_at)
		VALUES ($1, '100.64.0.9', 49152, 'tvos-100-64-0-9', now())`, deviceID); err != nil {
		t.Fatal(err)
	}

	res, body := doJSON(t, "POST", "/api/v1/admin/refresh", adminKey, map[string]any{"deployment_id": deploymentID, "reason": "manual"})
	if res.StatusCode != http.StatusCreated {
		t.Fatalf("refresh: %d %v", res.StatusCode, body)
	}
	var platform, address, identifier string
	if err := pool.QueryRow(ctx, `
		SELECT parameters->>'platform', parameters->>'device_ip', parameters->>'device_identifier'
		FROM jobs WHERE job_type = 'refresh'`).Scan(&platform, &address, &identifier); err != nil {
		t.Fatal(err)
	}
	if platform != "tvos" || address != "100.64.0.9" || identifier != "tvos-100-64-0-9" {
		t.Fatalf("job targets %q %q %q", platform, address, identifier)
	}
}
