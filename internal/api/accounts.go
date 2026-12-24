package api

import (
	"context"
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"
	"sidey/internal/artifacts"
	"sidey/internal/audit"
	"sidey/internal/jobs"
)

type updateAppleCredentialsRequest struct {
	AppleID       string `json:"apple_id"`
	ApplePassword string `json:"apple_password"`
	TwoFactorCode string `json:"two_factor_code"`
}

// handleManageAppIDs creates an appids job (list or delete) for the signing
// worker, which lists/deletes the account's registered App IDs on Apple's
// developer portal using the decrypted session — fully GUI-driven.
func (s *Server) handleManageAppIDs(w http.ResponseWriter, r *http.Request) {
	var req struct {
		Action  string   `json:"action"`
		AppleID string   `json:"apple_id"`
		AppIDs  []string `json:"app_ids"`
	}
	if err := decodeJSON(r, &req); err != nil {
		writeJSON(w, http.StatusBadRequest, map[string]any{"error": err.Error()})
		return
	}
	req.Action = strings.TrimSpace(req.Action)
	req.AppleID = strings.TrimSpace(req.AppleID)
	if req.Action != "list" && req.Action != "delete" {
		writeJSON(w, http.StatusBadRequest, map[string]any{"error": `action must be "list" or "delete"`})
		return
	}
	if req.Action == "delete" && len(req.AppIDs) == 0 {
		writeJSON(w, http.StatusBadRequest, map[string]any{"error": "app_ids required for delete"})
		return
	}
	job, err := s.enqueueAppIDsJob(r.Context(), req.Action, req.AppleID, req.AppIDs)
	if err != nil {
		s.writeError(w, http.StatusInternalServerError, "failed to create appids job")
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{
		"job_id":   job.ID,
		"state":    job.State,
		"job_type": job.JobType,
	})
}

// enqueueAppIDsJob queues App ID work, sharing an identical job that is still
// queued or running so repeated clicks cause only one Apple sign-in.
func (s *Server) enqueueAppIDsJob(ctx context.Context, action, appleID string, appIDs []string) (*jobs.Job, error) {
	params, err := json.Marshal(map[string]any{"action": action, "apple_id": appleID, "app_ids": appIDs})
	if err != nil {
		return nil, err
	}
	key := "appids:" + action + ":" + appleID
	if action == "delete" {
		key += ":" + strings.Join(appIDs, "+")
	}
	if err := s.jobs.ReleaseFinished(ctx, key); err != nil {
		return nil, err
	}
	return s.jobs.Create(ctx, "admin", jobs.CreateRequest{
		JobType:        jobs.JobTypeAppIDs,
		Parameters:     params,
		IdempotencyKey: key,
	})
}

// recordAppleSignIn reflects a finished App ID job in the account's status.
// The job signs in to Apple, so its outcome is the sign-in's outcome. A failure
// only settles an account that was still connecting: one that has worked before
// is not disabled by a passing Apple or network problem.
func (s *Server) recordAppleSignIn(ctx context.Context, job *jobs.Job) error {
	var params struct {
		Action  string `json:"action"`
		AppleID string `json:"apple_id"`
	}
	if err := json.Unmarshal(job.Parameters, &params); err != nil || params.AppleID == "" {
		return err
	}
	if job.State != jobs.StateCompleted {
		_, err := s.pool.Exec(ctx, `
			UPDATE apple_accounts
			SET auth_state = 'sign_in_failed', failure_count = failure_count + 1, updated_at = now()
			WHERE label = $1 AND auth_state = 'authenticating'`, params.AppleID)
		return err
	}
	var result struct {
		AppIDs    []json.RawMessage `json:"app_ids"`
		Max       *int64            `json:"max_quantity"`
		Available *int64            `json:"available_quantity"`
	}
	if len(job.Result) > 0 {
		if err := json.Unmarshal(job.Result, &result); err != nil {
			return err
		}
	}
	var registered *int
	if params.Action == "list" {
		n := len(result.AppIDs)
		registered = &n
	}
	_, err := s.pool.Exec(ctx, `
		UPDATE apple_accounts
		SET auth_state = 'authenticated', failure_count = 0, last_auth_at = now(), updated_at = now(),
		    registered_app_id_count = COALESCE($2, registered_app_id_count),
		    app_id_max_quantity = COALESCE($3, app_id_max_quantity),
		    app_id_available_quantity = COALESCE($4, app_id_available_quantity)
		WHERE label = $1`, params.AppleID, registered, result.Max, result.Available)
	return err
}

// handleUpdateAppleCredentials saves Apple credentials for the signing worker
// and updates the apple_accounts state.
func (s *Server) handleUpdateAppleCredentials(w http.ResponseWriter, r *http.Request) {
	var req updateAppleCredentialsRequest
	if err := decodeJSON(r, &req); err != nil {
		writeJSON(w, http.StatusBadRequest, map[string]any{"error": err.Error()})
		return
	}
	req.AppleID = strings.TrimSpace(req.AppleID)

	if req.TwoFactorCode != "" {
		s.writeError(w, http.StatusBadRequest, "submit the code from an active Apple verification prompt")
		return
	}

	if req.AppleID == "" || strings.TrimSpace(req.ApplePassword) == "" {
		writeJSON(w, http.StatusBadRequest, map[string]any{"error": "apple_id and apple_password are required"})
		return
	}

	if err := updateCredentialFile(req.AppleID, req.ApplePassword); err != nil {
		s.logger.Error("could not update signing credentials", "error", err)
		s.writeError(w, http.StatusInternalServerError, "could not save signing credentials")
		return
	}

	// Update the inventory after the worker credential is available.
	var existingID uuid.UUID
	err := s.pool.QueryRow(r.Context(), `SELECT id FROM apple_accounts WHERE label = $1`, req.AppleID).Scan(&existingID)
	if err == nil {
		_, err = s.pool.Exec(r.Context(), `UPDATE apple_accounts SET auth_state = 'authenticating', updated_at = now() WHERE id = $1`, existingID)
	} else if errors.Is(err, pgx.ErrNoRows) {
		_, err = s.pool.Exec(r.Context(), `INSERT INTO apple_accounts (label, auth_state, updated_at) VALUES ($1, 'authenticating', now())`, req.AppleID)
	}
	if err != nil {
		s.writeError(w, http.StatusInternalServerError, "saving account record failed")
		return
	}

	s.audit.Record(r.Context(), "admin", "apple_account.updated", audit.WithData(map[string]any{
		"apple_id": req.AppleID,
	}))

	// Sign in now, while the user is here to answer Apple's prompt. Left to
	// the first signing job, the account would sit at "authenticating" with
	// nothing happening.
	job, err := s.enqueueAppIDsJob(r.Context(), "list", req.AppleID, nil)
	if err != nil {
		s.writeError(w, http.StatusInternalServerError, "credentials saved, but the sign-in could not be started")
		return
	}

	writeJSON(w, http.StatusOK, map[string]any{
		"status":   "ok",
		"apple_id": req.AppleID,
		"job_id":   job.ID,
		"message":  "credentials saved; signing in to Apple",
	})
}

// handleDeleteAppleAccount removes an Apple account and cleans up credentials.
func (s *Server) handleDeleteAppleAccount(w http.ResponseWriter, r *http.Request) {
	idStr := r.PathValue("id")
	id, err := uuid.Parse(idStr)
	if err != nil {
		writeJSON(w, http.StatusBadRequest, map[string]any{"error": "invalid account id"})
		return
	}

	var label string
	err = s.pool.QueryRow(r.Context(), `SELECT label FROM apple_accounts WHERE id = $1`, id).Scan(&label)
	if err != nil {
		writeJSON(w, http.StatusNotFound, map[string]any{"error": "account not found"})
		return
	}

	// Delete from DB
	_, err = s.pool.Exec(r.Context(), `DELETE FROM apple_accounts WHERE id = $1`, id)
	if err != nil {
		s.writeError(w, http.StatusInternalServerError, "delete account failed")
		return
	}

	if err := updateCredentialFile(label, ""); err != nil {
		s.logger.Error("could not remove signing credential", "error", err)
		s.writeError(w, http.StatusInternalServerError, "account removed but stored credentials require operator cleanup")
		return
	}

	s.audit.Record(r.Context(), "admin", "apple_account.deleted", audit.WithData(map[string]any{
		"account_id": id,
		"apple_id":   label,
	}))

	writeJSON(w, http.StatusOK, map[string]any{"status": "deleted", "id": id.String(), "apple_id": label})
}

var credentialFileLock sync.Mutex

func updateCredentialFile(appleID, password string) error {
	credentialFileLock.Lock()
	defer credentialFileLock.Unlock()
	dir := os.Getenv("SIDEY_SIGNER_CREDENTIAL_DIR")
	if dir == "" {
		dir = "/var/lib/sidey/signing-worker"
	}
	path := filepath.Join(dir, "accounts.json")
	accounts := make(map[string]string)
	data, err := os.ReadFile(path)
	if err == nil {
		if err := json.Unmarshal(data, &accounts); err != nil {
			return fmt.Errorf("invalid accounts file: %w", err)
		}
		if accounts == nil {
			return errors.New("accounts file must contain a JSON object")
		}
	} else if !errors.Is(err, os.ErrNotExist) {
		return err
	}
	if password == "" {
		if _, exists := accounts[appleID]; !exists {
			return nil
		}
		delete(accounts, appleID)
	} else {
		accounts[appleID] = password
	}
	file, err := os.CreateTemp(dir, ".accounts-*")
	if err != nil {
		return err
	}
	defer os.Remove(file.Name())
	writeErr := json.NewEncoder(file).Encode(accounts)
	if err := errors.Join(writeErr, file.Close()); err != nil {
		return err
	}
	return os.Rename(file.Name(), path)
}

type adminDeployRequest struct {
	ArtifactID  uuid.UUID `json:"artifact_id"`
	DeviceID    uuid.UUID `json:"device_id"`
	AutoApprove bool      `json:"auto_approve"`
	AppleID     string    `json:"apple_id"`
}

// handleAdminDeploy approves an artifact, routes to an available Apple account,
// and enqueues a sign job for the target device.
func (s *Server) handleAdminDeploy(w http.ResponseWriter, r *http.Request) {
	var req adminDeployRequest
	if err := decodeJSON(r, &req); err != nil {
		writeJSON(w, http.StatusBadRequest, map[string]any{"error": err.Error()})
		return
	}
	if req.ArtifactID == uuid.Nil || req.DeviceID == uuid.Nil {
		writeJSON(w, http.StatusBadRequest, map[string]any{"error": "artifact_id and device_id are required"})
		return
	}

	// 1. Auto-approve artifact
	_, err := s.pool.Exec(r.Context(), `
		UPDATE artifacts
		SET quarantine_state = 'approved'
		WHERE id = $1`, req.ArtifactID)
	if err != nil {
		s.writeError(w, http.StatusInternalServerError, "approving artifact failed")
		return
	}

	// 2. Verify target device exists
	var udid, deviceName, platform string
	err = s.pool.QueryRow(r.Context(), `
		SELECT udid, COALESCE(device_name, ''), platform
		FROM devices WHERE id = $1`, req.DeviceID).Scan(&udid, &deviceName, &platform)
	if err != nil {
		writeJSON(w, http.StatusBadRequest, map[string]any{"error": "device not found"})
		return
	}

	// 3. Select Apple Account (explicit or auto-balance by available slots).
	// A never-fully-authenticated account ('authenticating') must never win
	// over a proven one: its slot counts are guesses (3 - registered) and a
	// sign run against it stalls on 2FA/session setup (seen Sep 2026: an
	// auto-deploy picked the half-enrolled second account and hung the
	// signing worker until timeout).
	appleID := strings.TrimSpace(req.AppleID)
	if appleID == "" || appleID == "auto" {
		var chosenLabel string
		err := s.pool.QueryRow(r.Context(), `
			SELECT label FROM apple_accounts
			WHERE auth_state IN ('authenticated', 'authenticating')
			ORDER BY (auth_state = 'authenticated') DESC,
			         COALESCE(app_id_available_quantity, GREATEST(0, 3 - registered_app_id_count)) DESC, last_auth_at DESC
			LIMIT 1`).Scan(&chosenLabel)
		if err == nil && chosenLabel != "" {
			appleID = chosenLabel
		}
	}

	// 4. Enqueue sign job
	params := map[string]any{
		"artifact_id":  req.ArtifactID.String(),
		"udid":         udid,
		"device_name":  deviceName,
		"device_type":  platform,
		"machine_name": "isideload-minimal",
		"apple_id":     appleID,
		"source_url":   s.selfSourceURL(r),
	}
	s.addTvosTargetParams(r.Context(), req.DeviceID, params)
	var signJobID uuid.UUID
	err = s.pool.QueryRow(r.Context(), `
		INSERT INTO jobs (job_type, device_id, parameters, max_attempts, idempotency_key)
		VALUES ('sign', $1, $2, 5, $3)
		RETURNING id`, req.DeviceID, params, uuid.New().String()).Scan(&signJobID)
	if err != nil {
		s.writeError(w, http.StatusInternalServerError, "enqueuing sign job failed")
		return
	}

	s.audit.Record(r.Context(), "admin", "deploy.started", audit.WithData(map[string]any{
		"artifact_id": req.ArtifactID,
		"device_id":   req.DeviceID,
		"apple_id":    appleID,
		"sign_job_id": signJobID,
	}))

	writeJSON(w, http.StatusCreated, map[string]any{
		"status":      "ok",
		"mode":        "native",
		"artifact_id": req.ArtifactID,
		"device_id":   req.DeviceID,
		"apple_id":    appleID,
		"sign_job_id": signJobID,
	})
}

type manualRefreshRequest struct {
	DeploymentID uuid.UUID `json:"deployment_id"`
	Reason       string    `json:"reason"`
}

// handleManualRefresh creates a parent refresh job for a deployment,
// resolving source IPA and Apple account server-side through the
// installation record. The dashboard sends only the deployment id: it must
// never select the artifact (stale UI state once picked a signed derivative
// and corrupted the bundle lineage).
func (s *Server) handleManualRefresh(w http.ResponseWriter, r *http.Request) {
	var req manualRefreshRequest
	if err := decodeJSON(r, &req); err != nil {
		writeJSON(w, http.StatusBadRequest, map[string]any{"error": err.Error()})
		return
	}
	if req.DeploymentID == uuid.Nil {
		writeJSON(w, http.StatusBadRequest, map[string]any{"error": "deployment_id is required"})
		return
	}
	var (
		deviceID         uuid.UUID
		udid, deviceName string
		platform         string
		expiryAt         time.Time
		sourceID         uuid.UUID
		prevSignedID     uuid.UUID
		accountID        uuid.UUID
		appleID          string
	)
	err := s.pool.QueryRow(r.Context(), `
		SELECT dep.device_id, d.udid, COALESCE(d.device_name, ''), COALESCE(d.platform, 'ios'),
		       ir.provisioning_expiry_at,
		       sa.source_artifact_id, ir.signed_artifact_id,
		       acc.id, acc.label
		FROM deployments dep
		JOIN installation_records ir ON ir.deployment_id = dep.id
		JOIN devices d ON d.id = dep.device_id
		JOIN signed_artifacts sa ON sa.id = ir.signed_artifact_id
		JOIN apple_accounts acc ON acc.id = sa.account_id
		WHERE dep.id = $1`, req.DeploymentID).
		Scan(&deviceID, &udid, &deviceName, &platform, &expiryAt, &sourceID, &prevSignedID,
			&accountID, &appleID)
	if err != nil {
		writeJSON(w, http.StatusConflict, map[string]any{
			"error": "deployment is not linked to a signed artifact and Apple account (re-associate instead of guessing)",
		})
		return
	}
	fields := map[string]any{
		"deployment_id":               req.DeploymentID.String(),
		"source_artifact_id":          sourceID.String(),
		"previous_signed_artifact_id": prevSignedID.String(),
		"apple_account_id":            accountID.String(),
		"apple_id":                    appleID,
		"udid":                        udid,
		"device_udid":                 udid,
		"platform":                    platform,
		"device_name":                 deviceName,
		"expiry_at":                   expiryAt.UTC().Format(time.RFC3339),
		"artifact_id":                 sourceID.String(),
		"reason":                      req.Reason,
	}
	s.addTvosTargetParams(r.Context(), deviceID, fields)
	params, err := json.Marshal(fields)
	if err != nil {
		s.writeError(w, http.StatusInternalServerError, "parameter encoding failed")
		return
	}
	job, err := s.jobs.CreateRefresh(r.Context(), "admin", &deviceID, params,
		"manual:"+uuid.New().String(), 15, "manual_refresh")
	if err != nil {
		s.writeError(w, http.StatusInternalServerError, "refresh creation failed")
		return
	}
	s.audit.Record(r.Context(), "admin", "refresh.manual",
		audit.WithData(map[string]any{"deployment_id": req.DeploymentID, "job_id": job.ID}))
	writeJSON(w, http.StatusCreated, job)
}

type liveContainerInstallRequest struct {
	DeviceID uuid.UUID `json:"device_id"`
	AppleID  string    `json:"apple_id"`
}

// handleInstallLiveContainer creates/prepares the LiveContainer package and enqueues installation.
func (s *Server) handleInstallLiveContainer(w http.ResponseWriter, r *http.Request) {
	var req liveContainerInstallRequest
	if err := decodeJSON(r, &req); err != nil {
		writeJSON(w, http.StatusBadRequest, map[string]any{"error": err.Error()})
		return
	}
	if req.DeviceID == uuid.Nil {
		writeJSON(w, http.StatusBadRequest, map[string]any{"error": "device_id is required"})
		return
	}

	// 1. Verify target device exists
	var udid, deviceName, platform string
	err := s.pool.QueryRow(r.Context(), `
		SELECT udid, COALESCE(device_name, ''), platform
		FROM devices WHERE id = $1`, req.DeviceID).Scan(&udid, &deviceName, &platform)
	if err != nil {
		writeJSON(w, http.StatusBadRequest, map[string]any{"error": "device not found"})
		return
	}

	// 2. Resolve or download LiveContainer IPA
	var artifactID uuid.UUID
	var sha256Hex string
	err = s.pool.QueryRow(r.Context(), `
		SELECT id, sha256 FROM artifacts
		WHERE (bundle_identifier = 'com.kdt.livecontainer' OR filename ILIKE '%livecontainer%')
		  AND quarantine_state = 'approved' AND sha256 NOT LIKE 'livecontainer-%'
		ORDER BY imported_at DESC LIMIT 1`).Scan(&artifactID, &sha256Hex)

	if err != nil {
		// Download fresh LiveContainer.ipa from GitHub
		client := &http.Client{Timeout: 90 * time.Second}
		dlURL := "https://github.com/khanhduytran0/LiveContainer/releases/latest/download/LiveContainer.ipa"
		dlReq, dlErr := http.NewRequest("GET", dlURL, nil)
		if dlErr != nil {
			s.writeError(w, http.StatusInternalServerError, "failed to create LiveContainer download request")
			return
		}
		dlReq.Header.Set("User-Agent", "Sidey-ControlPlane/1.0")
		dlResp, dlRespErr := client.Do(dlReq)
		if dlRespErr != nil || dlResp.StatusCode != http.StatusOK {
			s.writeError(w, http.StatusBadGateway, "failed to download LiveContainer IPA from GitHub")
			return
		}
		defer dlResp.Body.Close()

		shaHex, tmp, saveErr := s.artifacts.SaveToTemp(dlResp.Body)
		if saveErr != nil {
			s.writeError(w, http.StatusInternalServerError, "saving LiveContainer download failed")
			return
		}
		defer s.artifacts.DiscardTemp(tmp)

		meta, metaErr := artifacts.Inspect(tmp)
		if metaErr != nil {
			meta = &artifacts.Metadata{
				BundleIdentifier: "com.kdt.livecontainer",
				Version:          "3.8.0",
				Platform:         "iPhoneOS",
			}
		}

		_, pubErr := s.artifacts.Publish(shaHex, tmp)
		if pubErr != nil {
			s.writeError(w, http.StatusInternalServerError, "publishing LiveContainer artifact failed")
			return
		}

		err = s.pool.QueryRow(r.Context(), `
			INSERT INTO artifacts (sha256, filename, bundle_identifier, version, platform, quarantine_state, source)
			VALUES ($1, 'LiveContainer.ipa', $2, $3, $4, 'approved', 'github')
			ON CONFLICT (sha256) DO UPDATE SET quarantine_state = 'approved'
			RETURNING id`,
			shaHex, meta.BundleIdentifier, meta.Version, meta.Platform).Scan(&artifactID)
		if err != nil {
			s.writeError(w, http.StatusInternalServerError, "saving LiveContainer artifact record failed")
			return
		}
	}

	// 3. Resolve Apple Account (prefer proven-authenticated, see above).
	appleID := strings.TrimSpace(req.AppleID)
	if appleID == "" || appleID == "auto" {
		var chosenLabel string
		err := s.pool.QueryRow(r.Context(), `
			SELECT label FROM apple_accounts
			WHERE auth_state IN ('authenticated', 'authenticating')
			ORDER BY (auth_state = 'authenticated') DESC,
			         COALESCE(app_id_available_quantity, GREATEST(0, 3 - registered_app_id_count)) DESC, last_auth_at DESC
			LIMIT 1`).Scan(&chosenLabel)
		if err == nil && chosenLabel != "" {
			appleID = chosenLabel
		}
	}

	params := map[string]any{
		"artifact_id":  artifactID.String(),
		"udid":         udid,
		"device_name":  deviceName,
		"device_type":  platform,
		"machine_name": "isideload-minimal",
		"apple_id":     appleID,
		"is_container": true,
		"source_url":   s.selfSourceURL(r),
	}
	s.addTvosTargetParams(r.Context(), req.DeviceID, params)
	var signJobID uuid.UUID
	err = s.pool.QueryRow(r.Context(), `
		INSERT INTO jobs (job_type, device_id, parameters, max_attempts, idempotency_key)
		VALUES ('sign', $1, $2, 5, $3)
		RETURNING id`, req.DeviceID, params, uuid.New().String()).Scan(&signJobID)
	if err != nil {
		s.writeError(w, http.StatusInternalServerError, "enqueuing LiveContainer install job failed")
		return
	}

	s.audit.Record(r.Context(), "admin", "livecontainer.install_queued", audit.WithData(map[string]any{
		"device_id":   req.DeviceID,
		"sign_job_id": signJobID,
	}))

	writeJSON(w, http.StatusCreated, map[string]any{
		"status":      "ok",
		"artifact_id": artifactID.String(),
		"device_id":   req.DeviceID.String(),
		"sign_job_id": signJobID.String(),
		"message":     "LiveContainer installation queued for device",
	})
}

type liveContainerPushRequest struct {
	ArtifactID uuid.UUID `json:"artifact_id"`
	DeviceID   uuid.UUID `json:"device_id"`
	BundleID   string    `json:"bundle_id"`
}

// handleLiveContainerPush pushes a guest IPA directly into LiveContainer on device.
func (s *Server) handleLiveContainerPush(w http.ResponseWriter, r *http.Request) {
	var req liveContainerPushRequest
	if err := decodeJSON(r, &req); err != nil {
		writeJSON(w, http.StatusBadRequest, map[string]any{"error": err.Error()})
		return
	}
	if req.ArtifactID == uuid.Nil || req.DeviceID == uuid.Nil {
		writeJSON(w, http.StatusBadRequest, map[string]any{"error": "artifact_id and device_id are required"})
		return
	}
	bundleID := strings.TrimSpace(req.BundleID)
	if bundleID == "" {
		bundleID = "com.kdt.livecontainer"
	}

	var udid, deviceName, platform string
	err := s.pool.QueryRow(r.Context(), `
		SELECT udid, COALESCE(device_name, ''), platform
		FROM devices WHERE id = $1`, req.DeviceID).Scan(&udid, &deviceName, &platform)
	if err != nil {
		writeJSON(w, http.StatusBadRequest, map[string]any{"error": "device not found"})
		return
	}

	_, _ = s.pool.Exec(r.Context(), `
		UPDATE artifacts SET quarantine_state = 'approved'
		WHERE id = $1`, req.ArtifactID)

	params := map[string]any{
		"artifact_id": req.ArtifactID.String(),
		"udid":        udid,
		"device_name": deviceName,
		"device_type": platform,
		"target":      "livecontainer",
		"bundle_id":   bundleID,
	}
	s.addTvosTargetParams(r.Context(), req.DeviceID, params)
	var jobID uuid.UUID
	err = s.pool.QueryRow(r.Context(), `
		INSERT INTO jobs (job_type, device_id, parameters, max_attempts, idempotency_key)
		VALUES ('livecontainer_push', $1, $2, 3, $3)
		RETURNING id`, req.DeviceID, params, uuid.New().String()).Scan(&jobID)
	if err != nil {
		s.writeError(w, http.StatusInternalServerError, "enqueuing LiveContainer push job failed")
		return
	}

	s.audit.Record(r.Context(), "admin", "livecontainer.push_queued", audit.WithData(map[string]any{
		"artifact_id": req.ArtifactID,
		"device_id":   req.DeviceID,
		"job_id":      jobID,
	}))

	writeJSON(w, http.StatusCreated, map[string]any{
		"status":      "ok",
		"mode":        "livecontainer",
		"artifact_id": req.ArtifactID.String(),
		"device_id":   req.DeviceID.String(),
		"job_id":      jobID.String(),
		"message":     "Guest IPA queued for wireless LiveContainer HouseArrest transfer",
	})
}

type liveContainerP12PushRequest struct {
	AppleAccountID uuid.UUID `json:"apple_account_id"`
	DeviceID       uuid.UUID `json:"device_id"`
	BundleID       string    `json:"bundle_id"`
}

// handleLiveContainerP12Push pushes the account's signing certificate p12 into
// LiveContainer's Documents on the device, so the certificate can be imported
// on the phone (LiveContainer Settings → Certificates) without a USB tether.
// The p12 password is the certificate machine_id, returned in the response.
func (s *Server) handleLiveContainerP12Push(w http.ResponseWriter, r *http.Request) {
	var req liveContainerP12PushRequest
	if err := decodeJSON(r, &req); err != nil {
		writeJSON(w, http.StatusBadRequest, map[string]any{"error": err.Error()})
		return
	}
	if req.AppleAccountID == uuid.Nil || req.DeviceID == uuid.Nil {
		writeJSON(w, http.StatusBadRequest, map[string]any{"error": "apple_account_id and device_id are required"})
		return
	}
	bundleID := strings.TrimSpace(req.BundleID)
	if bundleID == "" {
		bundleID = "com.kdt.livecontainer"
	}

	var label string
	err := s.pool.QueryRow(r.Context(),
		`SELECT label FROM apple_accounts WHERE id = $1`, req.AppleAccountID).Scan(&label)
	if errors.Is(err, pgx.ErrNoRows) {
		writeJSON(w, http.StatusNotFound, map[string]any{"error": "apple account not found"})
		return
	}
	if err != nil {
		s.writeError(w, http.StatusInternalServerError, "loading account failed")
		return
	}

	var udid, deviceName, platform string
	err = s.pool.QueryRow(r.Context(), `
		SELECT udid, COALESCE(device_name, ''), platform
		FROM devices WHERE id = $1`, req.DeviceID).Scan(&udid, &deviceName, &platform)
	if err != nil {
		writeJSON(w, http.StatusBadRequest, map[string]any{"error": "device not found"})
		return
	}

	waitCtx, cancel := context.WithTimeout(r.Context(), exportP12Timeout)
	defer cancel()
	p12, serial, machineID, err := s.awaitExportP12(waitCtx, label)
	if err != nil {
		writeJSON(w, http.StatusBadGateway, map[string]any{"error": err.Error()})
		return
	}
	filename := fmt.Sprintf("ALTCertificate-%s.p12", serial)

	params := map[string]any{
		"kind":        "p12",
		"filename":    filename,
		"p12_base64":  base64.StdEncoding.EncodeToString(p12),
		"udid":        udid,
		"device_name": deviceName,
		"device_type": platform,
		"target":      "livecontainer",
		"bundle_id":   bundleID,
	}
	s.addTvosTargetParams(r.Context(), req.DeviceID, params)
	var jobID uuid.UUID
	err = s.pool.QueryRow(r.Context(), `
		INSERT INTO jobs (job_type, device_id, parameters, max_attempts, idempotency_key)
		VALUES ('livecontainer_push', $1, $2, 3, $3)
		RETURNING id`, req.DeviceID, params, uuid.New().String()).Scan(&jobID)
	if err != nil {
		s.writeError(w, http.StatusInternalServerError, "enqueuing LiveContainer p12 push job failed")
		return
	}

	s.audit.Record(r.Context(), "admin", "livecontainer.p12_push_queued", audit.WithData(map[string]any{
		"apple_account_id": req.AppleAccountID,
		"device_id":        req.DeviceID,
		"job_id":           jobID,
	}))

	writeJSON(w, http.StatusCreated, map[string]any{
		"status":   "ok",
		"job_id":   jobID.String(),
		"filename": filename,
		"password": machineID,
		"serial":   serial,
		"message":  "Certificate p12 queued for wireless transfer to LiveContainer",
	})
}

type installedAppsRequest struct {
	DeviceID uuid.UUID `json:"device_id"`
	BundleID string    `json:"bundle_id"`
}

// handleInstalledApps enqueues an installed_apps inventory job for a device:
// the device service queries the installation proxy for system apps and lists
// the guest apps inside the LiveContainer container, then reports the
// inventory in the job result.
func (s *Server) handleInstalledApps(w http.ResponseWriter, r *http.Request) {
	var req installedAppsRequest
	if err := decodeJSON(r, &req); err != nil {
		writeJSON(w, http.StatusBadRequest, map[string]any{"error": err.Error()})
		return
	}
	if req.DeviceID == uuid.Nil {
		writeJSON(w, http.StatusBadRequest, map[string]any{"error": "device_id is required"})
		return
	}
	bundleID := strings.TrimSpace(req.BundleID)
	if bundleID == "" {
		bundleID = "com.kdt.livecontainer"
	}

	var udid, deviceName, platform string
	err := s.pool.QueryRow(r.Context(), `
		SELECT udid, COALESCE(device_name, ''), platform
		FROM devices WHERE id = $1`, req.DeviceID).Scan(&udid, &deviceName, &platform)
	if err != nil {
		writeJSON(w, http.StatusBadRequest, map[string]any{"error": "device not found"})
		return
	}

	params := map[string]any{
		"udid":        udid,
		"device_name": deviceName,
		"device_type": platform,
		"bundle_id":   bundleID,
	}
	s.addTvosTargetParams(r.Context(), req.DeviceID, params)
	var jobID uuid.UUID
	err = s.pool.QueryRow(r.Context(), `
		INSERT INTO jobs (job_type, device_id, parameters, max_attempts, idempotency_key)
		VALUES ('installed_apps', $1, $2, 2, $3)
		RETURNING id`, req.DeviceID, params, uuid.New().String()).Scan(&jobID)
	if err != nil {
		s.writeError(w, http.StatusInternalServerError, "enqueuing installed apps inventory job failed")
		return
	}

	s.audit.Record(r.Context(), "admin", "installed_apps.queued", audit.WithData(map[string]any{
		"device_id": req.DeviceID,
		"job_id":    jobID,
	}))

	writeJSON(w, http.StatusCreated, map[string]any{
		"status":  "ok",
		"job_id":  jobID.String(),
		"message": "Installed apps inventory queued",
	})
}
