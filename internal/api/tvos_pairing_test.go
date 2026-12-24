package api

import (
	"bufio"
	"encoding/json"
	"net"
	"net/http"
	"os"
	"path/filepath"
	"testing"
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
