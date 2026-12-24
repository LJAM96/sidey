package api

import (
	"bufio"
	"context"
	"encoding/json"
	"fmt"
	"net"
	"net/http"
	"os"
	"strings"
	"time"

	"github.com/google/uuid"
	"sidey/internal/audit"
)

// The Apple TV PIN exchange runs on the host as root: the pairing record must
// be written by the same account that opens the tvOS tunnel for installs.
// The control-plane container reaches it over a private Unix socket in
// /run/sidey, the same mount used by the device service socket.

const defaultTvosPairingSocket = "/run/sidey/tvos-pairing.sock"

// tvosPaired is what the host learned by connecting with the new pairing.
type tvosPaired struct {
	Name       string `json:"name"`
	Udid       string `json:"udid"`
	Model      string `json:"model"`
	OsVersion  string `json:"os_version"`
	Address    string `json:"address"`
	Port       int    `json:"port"`
	Identifier string `json:"identifier"`
}

func tvosPairingSocketPath() string {
	if path := strings.TrimSpace(os.Getenv("SIDEY_TVOS_PAIRING_SOCKET")); path != "" {
		return path
	}
	return defaultTvosPairingSocket
}

func callTvosPairing(ctx context.Context, request map[string]any) (map[string]any, error) {
	data, err := json.Marshal(request)
	if err != nil {
		return nil, err
	}
	dialer := net.Dialer{Timeout: 3 * time.Second}
	conn, err := dialer.DialContext(ctx, "unix", tvosPairingSocketPath())
	if err != nil {
		return nil, fmt.Errorf("the Apple TV pairing service is unavailable: %w", err)
	}
	defer conn.Close()
	_ = conn.SetDeadline(time.Now().Add(120 * time.Second))
	if _, err := conn.Write(append(data, '\n')); err != nil {
		return nil, err
	}
	line, err := bufio.NewReader(conn).ReadBytes('\n')
	if err != nil {
		return nil, fmt.Errorf("the Apple TV pairing service closed the connection: %w", err)
	}
	var response map[string]any
	if err := json.Unmarshal(line, &response); err != nil {
		return nil, err
	}
	if ok, _ := response["ok"].(bool); !ok {
		message, _ := response["error"].(string)
		if message == "" {
			message = "Apple TV pairing failed"
		}
		return nil, fmt.Errorf("%s", message)
	}
	return response, nil
}

func (s *Server) handleTvosPairingDiscover(w http.ResponseWriter, r *http.Request) {
	response, err := callTvosPairing(r.Context(), map[string]any{"op": "discover"})
	if err != nil {
		writeJSON(w, http.StatusBadGateway, map[string]any{"error": err.Error()})
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{"devices": response["devices"]})
}

// handleTvosPairingStart contacts the Apple TV, which then shows a PIN. The
// answer names the session that handleTvosPairing finishes. A TV that still
// trusts this host needs no PIN and is saved straight away.
func (s *Server) handleTvosPairingStart(w http.ResponseWriter, r *http.Request) {
	var req struct {
		Address string `json:"address"`
		Port    int    `json:"port"`
	}
	if err := decodeJSON(r, &req); err != nil {
		writeJSON(w, http.StatusBadRequest, map[string]any{"error": err.Error()})
		return
	}
	req.Address = strings.TrimSpace(req.Address)
	if req.Address == "" {
		writeJSON(w, http.StatusBadRequest, map[string]any{"error": "address is required"})
		return
	}
	if req.Port < 0 || req.Port > 65535 {
		writeJSON(w, http.StatusBadRequest, map[string]any{"error": "port must be between 1 and 65535"})
		return
	}
	s.advanceTvosPairing(w, r, map[string]any{"op": "start", "address": req.Address, "port": req.Port})
}

// handleTvosPairing finishes a started pairing with the PIN from the TV.
func (s *Server) handleTvosPairing(w http.ResponseWriter, r *http.Request) {
	var req struct {
		Session string `json:"session"`
		Pin     string `json:"pin"`
	}
	if err := decodeJSON(r, &req); err != nil {
		writeJSON(w, http.StatusBadRequest, map[string]any{"error": err.Error()})
		return
	}
	req.Pin = strings.TrimSpace(req.Pin)
	if len(req.Pin) != 6 || strings.Trim(req.Pin, "0123456789") != "" {
		writeJSON(w, http.StatusBadRequest, map[string]any{"error": "pin must be 6 digits"})
		return
	}
	if req.Session == "" {
		writeJSON(w, http.StatusBadRequest, map[string]any{"error": "start pairing first"})
		return
	}
	s.advanceTvosPairing(w, r, map[string]any{"op": "finish", "session": req.Session, "pin": req.Pin})
}

func (s *Server) advanceTvosPairing(w http.ResponseWriter, r *http.Request, request map[string]any) {
	result, err := callTvosPairing(r.Context(), request)
	if err != nil {
		writeJSON(w, http.StatusBadGateway, map[string]any{"error": err.Error()})
		return
	}
	if needsPin, _ := result["needs_pin"].(bool); needsPin {
		writeJSON(w, http.StatusOK, map[string]any{"status": "pin_required", "session": result["session"]})
		return
	}
	var tv tvosPaired
	raw, err := json.Marshal(result["device"])
	if err == nil {
		err = json.Unmarshal(raw, &tv)
	}
	if err != nil || tv.Udid == "" || tv.Identifier == "" || tv.Address == "" {
		writeJSON(w, http.StatusBadGateway, map[string]any{"error": "the Apple TV did not report its identity"})
		return
	}
	deviceID, err := s.savePairedTvos(r.Context(), tv)
	if err != nil {
		s.logger.Error("could not save paired Apple TV", "error", err)
		s.writeError(w, http.StatusInternalServerError, "saving paired device failed")
		return
	}
	s.audit.Record(r.Context(), "admin", "tvos.paired", audit.WithData(map[string]any{
		"device_id": deviceID, "udid": tv.Udid, "address": tv.Address,
	}))
	writeJSON(w, http.StatusCreated, map[string]any{
		"id": deviceID.String(), "udid": tv.Udid, "device_name": tv.Name,
		"model": tv.Model, "os_version": tv.OsVersion, "status": "paired",
	})
}

// savePairedTvos records the TV and how to reach it. It belongs to the device
// service on this host, which holds the pairing: the scheduler only renews
// apps on devices that have one.
func (s *Server) savePairedTvos(ctx context.Context, tv tvosPaired) (uuid.UUID, error) {
	tx, err := s.pool.Begin(ctx)
	if err != nil {
		return uuid.Nil, err
	}
	defer tx.Rollback(ctx)
	var deviceID uuid.UUID
	err = tx.QueryRow(ctx, `
		INSERT INTO devices (udid, platform, device_name, model, os_version, pairing_status, last_connected_at, agent_id)
		VALUES ($1, 'tvos', $2, $3, $4, 'paired', now(),
			(SELECT id FROM agents WHERE role = $5 ORDER BY last_heartbeat_at DESC NULLS LAST LIMIT 1))
		ON CONFLICT (udid) DO UPDATE SET
			platform = 'tvos',
			device_name = EXCLUDED.device_name,
			model = EXCLUDED.model,
			os_version = EXCLUDED.os_version,
			agent_id = COALESCE(EXCLUDED.agent_id, devices.agent_id),
			pairing_status = 'paired',
			last_connected_at = now()
		RETURNING id`, tv.Udid, tv.Name, tv.Model, tv.OsVersion, deviceServiceRole).Scan(&deviceID)
	if err != nil {
		return uuid.Nil, err
	}
	if _, err = tx.Exec(ctx, `
		INSERT INTO tvos_pairing_targets (device_id, address, port, identifier, paired_at)
		VALUES ($1, $2, $3, $4, now())
		ON CONFLICT (device_id) DO UPDATE SET
			address = EXCLUDED.address, port = EXCLUDED.port,
			identifier = EXCLUDED.identifier, paired_at = now()`,
		deviceID, tv.Address, tv.Port, tv.Identifier); err != nil {
		return uuid.Nil, err
	}
	return deviceID, tx.Commit(ctx)
}

// addTvosTargetParams copies the network target recorded during dashboard
// pairing into job parameters so the device service can reach the Apple TV
// without operator-only environment variables.
func (s *Server) addTvosTargetParams(ctx context.Context, deviceID uuid.UUID, params map[string]any) {
	var address, identifier string
	var port int
	err := s.pool.QueryRow(ctx, `
		SELECT address, port, identifier FROM tvos_pairing_targets WHERE device_id = $1`, deviceID).
		Scan(&address, &port, &identifier)
	if err != nil {
		return
	}
	params["device_ip"] = address
	params["device_port"] = port
	params["device_identifier"] = identifier
}
