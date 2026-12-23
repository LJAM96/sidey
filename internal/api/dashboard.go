package api

import (
	"net/http"
	"strings"

	"github.com/google/uuid"
)

type table struct {
	Columns []string  `json:"columns"`
	Rows    []jsonRow `json:"rows"`
}

type jsonRow map[string]any

func (s *Server) queryTable(w http.ResponseWriter, r *http.Request, sql string, args ...any) {
	rows, err := s.pool.Query(r.Context(), sql, args...)
	if err != nil {
		s.writeError(w, http.StatusInternalServerError, "query failed")
		return
	}
	defer rows.Close()
	fields := rows.FieldDescriptions()
	columns := make([]string, len(fields))
	for i, f := range fields {
		columns[i] = string(f.Name)
	}
	table := table{Columns: columns, Rows: []jsonRow{}}
	for rows.Next() {
		values, err := rows.Values()
		if err != nil {
			s.writeError(w, http.StatusInternalServerError, "row decode failed")
			return
		}
		row := make(jsonRow, len(columns))
		for i, v := range values {
			if u, ok := v.(uuid.UUID); ok {
				v = u.String()
			} else if b, ok := v.([16]byte); ok {
				v = uuid.UUID(b).String()
			} else if b, ok := v.([16]uint8); ok {
				v = uuid.UUID(b).String()
			} else if b, ok := v.([]byte); ok {
				if len(b) == 16 && (columns[i] == "id" || strings.HasSuffix(columns[i], "_id")) {
					v = uuid.UUID(b).String()
				} else {
					v = string(b)
				}
			}
			row[columns[i]] = v
		}
		table.Rows = append(table.Rows, row)
	}
	if rows.Err() != nil {
		s.writeError(w, http.StatusInternalServerError, "row iteration failed")
		return
	}
	writeJSON(w, http.StatusOK, table)
}

func (s *Server) handleListAgents(w http.ResponseWriter, r *http.Request) {
	s.queryTable(w, r, `
		SELECT id, name, role, architecture, operating_system, software_version,
		       tailnet_identity, connection_state, last_heartbeat_at,
		       capabilities, enrolled_at
		FROM agents ORDER BY created_at`)
}

func (s *Server) handleListDevices(w http.ResponseWriter, r *http.Request) {
	s.queryTable(w, r, `
		SELECT d.id, d.udid, d.platform, d.device_name, d.model, d.os_version,
		       a.name AS agent_name, d.pairing_status,
		       d.developer_mode_enabled, d.last_connected_at,
		       d.last_inventory_scan_at
		FROM devices d LEFT JOIN agents a ON a.id = d.agent_id
		ORDER BY d.created_at`)
}

func (s *Server) handleListJobs(w http.ResponseWriter, r *http.Request) {
	s.queryTable(w, r, `
		SELECT id, job_type, device_id, application_id, state, attempt,
		       progress, parameters, claimed_by, lease_expires_at,
		       error_category, error_details, retry_at, result, created_at,
		       started_at, completed_at
		FROM jobs ORDER BY created_at DESC LIMIT 200`)
}

func (s *Server) handleListApplications(w http.ResponseWriter, r *http.Request) {
	s.queryTable(w, r, `
		SELECT id, name, publisher, description, icon_ref,
		       default_update_policy, trust_classification, created_at
		FROM applications ORDER BY created_at`)
}

// handleListArtifacts lists the IPA repository with metadata and quarantine
// state, newest first.
func (s *Server) handleListArtifacts(w http.ResponseWriter, r *http.Request) {
	s.queryTable(w, r, `
		SELECT id, sha256, filename, version, build_number, bundle_identifier,
		       platform, min_os_version, source, quarantine_state, imported_at
		FROM artifacts ORDER BY imported_at DESC LIMIT 200`)
}

func (s *Server) handleListDeployments(w http.ResponseWriter, r *http.Request) {
	s.queryTable(w, r, `
		SELECT dep.id, dep.device_id, dep.channel_id, dep.target, dep.desired_version,
		       dep.update_policy, dep.current_state, dep.rollback_artifact_id, dep.updated_at,
		       COALESCE(art.bundle_identifier, '') AS current_bundle,
		       COALESCE(art.version, '') AS current_version
		FROM deployments dep
		LEFT JOIN installation_records ir ON ir.deployment_id = dep.id
		LEFT JOIN signed_artifacts sa ON sa.id = ir.signed_artifact_id
		LEFT JOIN artifacts art ON art.id = sa.source_artifact_id
		ORDER BY dep.updated_at DESC LIMIT 200`)
}

// handleListRefresh exposes the refresh calendar: each deployment's current
// profile expiry, when the next refresh is due, and the outcome of the last
// one, alongside the state of its most recent refresh job.
func (s *Server) handleListRefresh(w http.ResponseWriter, r *http.Request) {
	s.queryTable(w, r, `
		SELECT d.device_name, d.udid, COALESCE(d.platform, 'ios') AS platform, a.name AS agent_name,
		       dep.id AS deployment_id,
		       COALESCE(dep.refresh_policy->'auto_update' = 'true'::jsonb, false) AS auto_update,
		       COALESCE(github.repository, '') AS github_repository,
		       COALESCE(github.asset_pattern, '') AS github_asset_pattern,
		       COALESCE(suggestion.repository, '') AS catalog_github_repository,
		       COALESCE(suggestion.asset_pattern, '') AS catalog_github_asset_pattern,
		       github.last_checked_at AS github_last_checked_at,
		       COALESCE(github.last_error, '') AS github_last_error,
		       ir.provisioning_expiry_at AS profile_expiry_at,
		       ir.verified_at, COALESCE(ir.verification_state, 'unknown') AS verification_state,
		       dep.next_refresh_due_at,
		       dep.last_refresh_at, dep.last_refresh_result, dep.last_refresh_error,
		       j.state AS refresh_job_state, j.attempt, j.error_category,
		       j.error_details AS job_error, j.updated_at AS job_updated_at,
		       COALESCE(installed.source_artifact_id::text, '') AS artifact_id,
		       COALESCE(app.filename, '') AS app_name,
		       COALESCE(app.bundle_identifier, '') AS bundle_identifier,
		       COALESCE(sign_child.state, '') AS sign_state,
		       COALESCE(install_child.state, '') AS install_state,
		       COALESCE(install_child.error_category, '') AS install_error_category,
		       COALESCE(install_child.error_details, '') AS install_error,
		       COALESCE(acc.label, '') AS apple_id
		FROM deployments dep
		JOIN devices d ON d.id = dep.device_id
		JOIN installation_records ir ON ir.deployment_id = dep.id
		LEFT JOIN agents a ON a.id = d.agent_id
		LEFT JOIN github_update_sources github ON github.deployment_id = dep.id
		LEFT JOIN catalog_github_update_suggestions suggestion ON suggestion.deployment_id = dep.id
		LEFT JOIN LATERAL (
			SELECT j.id, j.state, j.attempt, j.error_category, j.error_details, j.updated_at
			FROM jobs j
			WHERE j.device_id = dep.device_id AND j.job_type = 'refresh'
			  AND j.parameters->>'deployment_id' = dep.id::text
			ORDER BY j.created_at DESC LIMIT 1
		) j ON true
		LEFT JOIN signed_artifacts installed ON installed.id = ir.signed_artifact_id
		LEFT JOIN artifacts app ON app.id = installed.source_artifact_id
		LEFT JOIN LATERAL (
			SELECT j2.state
			FROM jobs j2
			WHERE j2.parent_job_id = j.id AND j2.job_type = 'sign'
			ORDER BY j2.created_at DESC LIMIT 1
		) sign_child ON true
		LEFT JOIN LATERAL (
			SELECT j3.state, j3.error_category, j3.error_details
			FROM jobs j3
			WHERE j3.parent_job_id = j.id AND j3.job_type = 'install'
			ORDER BY j3.created_at DESC LIMIT 1
		) install_child ON true
		LEFT JOIN LATERAL (
			SELECT acc.label
			FROM installation_records ir2
			JOIN signed_artifacts sa2 ON sa2.id = ir2.signed_artifact_id
			JOIN apple_accounts acc ON acc.id = sa2.account_id
			WHERE ir2.deployment_id = dep.id
		) acc ON true
		ORDER BY COALESCE(ir.provisioning_expiry_at, dep.next_refresh_due_at)`)
}
