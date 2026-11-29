package api

import (
	"errors"
	"net/http"
	"strings"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"
	"sidey/internal/audit"
	"sidey/internal/auth"
)

const pairingCodeLifetime = 5 * time.Minute

func (s *Server) handleCreatePairingCode(w http.ResponseWriter, r *http.Request) {
	var req struct {
		Name   string   `json:"name"`
		Scopes []string `json:"scopes"`
	}
	if err := decodeJSON(r, &req); err != nil {
		s.writeError(w, http.StatusBadRequest, err.Error())
		return
	}
	req.Name = strings.TrimSpace(req.Name)
	if req.Name == "" || len(req.Name) > 128 || len(req.Scopes) != 1 || !validTokenScopes[req.Scopes[0]] {
		s.writeError(w, http.StatusBadRequest, "a name and one valid scope are required")
		return
	}
	code, err := auth.GenerateSecret()
	if err != nil {
		s.writeError(w, http.StatusInternalServerError, "could not create pairing code")
		return
	}
	_, err = s.pool.Exec(r.Context(), `
		WITH expired AS (DELETE FROM companion_pairing_codes WHERE expires_at <= now())
		INSERT INTO companion_pairing_codes (code_hash, name, scopes, expires_at)
		VALUES ($1, $2, $3, now() + $4::interval)`,
		auth.KeyID(code), req.Name, req.Scopes, pairingCodeLifetime.String())
	if err != nil {
		s.writeError(w, http.StatusInternalServerError, "could not save pairing code")
		return
	}
	w.Header().Set("Cache-Control", "no-store")
	writeJSON(w, http.StatusCreated, map[string]any{"code": code, "expires_in": int(pairingCodeLifetime.Seconds())})
}

func (s *Server) handleEnrollDevice(w http.ResponseWriter, r *http.Request) {
	r.Body = http.MaxBytesReader(w, r.Body, 4096)
	var req struct {
		Code string `json:"code"`
	}
	if err := decodeJSON(r, &req); err != nil {
		s.writeError(w, http.StatusBadRequest, err.Error())
		return
	}
	req.Code = strings.TrimSpace(req.Code)
	if len(req.Code) != 43 {
		s.writeError(w, http.StatusForbidden, "a valid dashboard pairing code is required")
		return
	}
	if !s.enrollLimit.allow(clientIP(r).String()) {
		s.writeError(w, http.StatusTooManyRequests, "too many pairing attempts")
		return
	}
	ctx := r.Context()
	codeHash := auth.KeyID(req.Code)
	var eligible bool
	err := s.pool.QueryRow(ctx, `SELECT EXISTS (
		SELECT 1 FROM companion_pairing_codes WHERE code_hash=$1 AND expires_at > now()
	)`, codeHash).Scan(&eligible)
	if err != nil {
		s.writeError(w, http.StatusInternalServerError, "pairing unavailable")
		return
	}
	if !eligible {
		s.writeError(w, http.StatusForbidden, "pairing code expired or already used")
		return
	}
	secret, err := auth.GenerateSecret()
	if err != nil {
		s.writeError(w, http.StatusInternalServerError, "could not create companion token")
		return
	}
	hash, err := auth.HashSecret(secret)
	if err != nil {
		s.writeError(w, http.StatusInternalServerError, "could not secure companion token")
		return
	}
	var id, serverID uuid.UUID
	var serverName string
	err = s.pool.QueryRow(ctx, `
		WITH redeemed AS (
			DELETE FROM companion_pairing_codes WHERE code_hash=$1 AND expires_at > now()
			RETURNING name, scopes
		), minted AS (
			INSERT INTO device_api_tokens (name, key_id, token_hash, scopes)
			SELECT name, $2, $3, scopes FROM redeemed RETURNING id
		)
		SELECT minted.id, identity.id, identity.name
		FROM minted CROSS JOIN server_identity identity`, codeHash, auth.KeyID(secret), hash).
		Scan(&id, &serverID, &serverName)
	if errors.Is(err, pgx.ErrNoRows) {
		s.writeError(w, http.StatusForbidden, "pairing code expired or already used")
		return
	}
	if err != nil {
		s.writeError(w, http.StatusInternalServerError, "pairing unavailable")
		return
	}
	s.audit.Record(ctx, "enroll", "device_token.enrolled", audit.WithData(map[string]any{"token_id": id.String()}))
	w.Header().Set("Cache-Control", "no-store")
	writeJSON(w, http.StatusCreated, map[string]any{"token": secret, "server_id": serverID, "server_name": serverName})
}
