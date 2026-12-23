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

type tvosPairRequest struct {
	Name       string `json:"name"`
	Udid       string `json:"udid"`
	Model      string `json:"model"`
	OsVersion  string `json:"os_version"`
	Address    string `json:"address"`
	Port       int    `json:"port"`
	Identifier string `json:"identifier"`
	Pin        string `json:"pin"`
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

func (s *Server) handleTvosPairing(w http.ResponseWriter, r *http.Request) {
	var req tvosPairRequest
	if err := decodeJSON(r, &req); err != nil {
		writeJSON(w, http.StatusBadRequest, map[string]any{"error": err.Error()})
		return
	}
	req.Name = strings.TrimSpace(req.Name)
	req.Udid = strings.TrimSpace(req.Udid)
	req.Model = strings.TrimSpace(req.Model)
	req.OsVersion = strings.TrimSpace(req.OsVersion)
	req.Address = strings.TrimSpace(req.Address)
	req.Identifier = strings.TrimSpace(req.Identifier)
	req.Pin = strings.TrimSpace(req.Pin)
	if req.Address == "" {
		writeJSON(w, http.StatusBadRequest, map[string]any{"error": "address is required"})
		return
	}
	if req.Port < 1 || req.Port > 65535 {
		writeJSON(w, http.StatusBadRequest, map[string]any{"error": "port must be between 1 and 65535"})
		return
	}
	if len(req.Pin) != 6 || strings.Trim(req.Pin, "0123456789") != "" {
		writeJSON(w, http.StatusBadRequest, map[string]any{"error": "pin must be 6 digits"})
		return
	}

	result, err := callTvosPairing(r.Context(), map[string]any{
		"op":         "pair",
		"address":    req.Address,
		"port":       req.Port,
		"identifier": req.Identifier,
		"pin":        req.Pin,
		"name":       req.Name,
	})
	if err != nil {
		writeJSON(w, http.StatusBadGateway, map[string]any{"error": err.Error()})
		return
	}
	identifier, _ := result["identifier"].(string)
	if identifier == "" {
		identifier = req.Identifier
	}
	udid := req.Udid
	if udid == "" {
		udid = identifier
	}
	if udid == "" {
		writeJSON(w, http.StatusBadGateway, map[string]any{"error": "the device did not report an identifier"})
		return
	}
	if req.Name == "" {
		req.Name = "Apple TV"
	}

	var deviceID uuid.UUID
	err = s.pool.QueryRow(r.Context(), `
		INSERT INTO devices (udid, platform, device_name, model, os_version, pairing_status, last_connected_at)
		VALUES ($1, 'tvos', $2, $3, $4, 'paired', now())
		ON CONFLICT (udid) DO UPDATE SET
			platform = 'tvos',
			device_name = EXCLUDED.device_name,
			model = CASE WHEN EXCLUDED.model <> '' THEN EXCLUDED.model ELSE devices.model END,
			os_version = CASE WHEN EXCLUDED.os_version <> '' THEN EXCLUDED.os_version ELSE devices.os_version END,
			pairing_status = 'paired',
			last_connected_at = now()
		RETURNING id`, udid, req.Name, req.Model, req.OsVersion).Scan(&deviceID)
	if err != nil {
		s.writeError(w, http.StatusInternalServerError, "saving paired device failed")
		return
	}
	_, err = s.pool.Exec(r.Context(), `
		INSERT INTO tvos_pairing_targets (device_id, address, port, identifier, paired_at)
		VALUES ($1, $2, $3, $4, now())
		ON CONFLICT (device_id) DO UPDATE SET
			address = EXCLUDED.address, port = EXCLUDED.port,
			identifier = EXCLUDED.identifier, paired_at = now()`,
		deviceID, req.Address, req.Port, identifier)
	if err != nil {
		s.writeError(w, http.StatusInternalServerError, "saving Apple TV target failed")
		return
	}

	s.audit.Record(r.Context(), "admin", "tvos.paired", audit.WithData(map[string]any{
		"device_id": deviceID,
		"udid":      udid,
		"identifier": identifier,
		"address":   req.Address,
	}))

	writeJSON(w, http.StatusCreated, map[string]any{
		"id":          deviceID.String(),
		"udid":        udid,
		"identifier":  identifier,
		"device_name": req.Name,
		"address":     req.Address,
		"port":        req.Port,
		"status":      "paired",
	})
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
