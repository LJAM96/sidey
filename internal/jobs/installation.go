package jobs

import (
	"context"
	"encoding/json"
	"errors"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"
)

// recordDirectInstall enrolls verified standalone signed installs in the
// scheduler. Refresh children are recorded when their parent completes.
func (s *Service) recordDirectInstall(ctx context.Context, tx pgx.Tx, job *Job) error {
	if job.JobType != JobTypeInstall || job.State != StateCompleted || job.ParentJobID != nil || job.DeviceID == nil {
		return nil
	}
	var params struct {
		ArtifactID uuid.UUID `json:"artifact_id"`
	}
	var result struct {
		Verified bool       `json:"verified"`
		Expiry   *time.Time `json:"profile_expiry_at"`
	}
	if json.Unmarshal(job.Parameters, &params) != nil || json.Unmarshal(job.Result, &result) != nil ||
		params.ArtifactID == uuid.Nil || !result.Verified {
		return nil
	}
	var bundle, name, platform string
	var expiry time.Time
	err := tx.QueryRow(ctx, `
		SELECT a.bundle_identifier, a.filename, d.platform, COALESCE($3::timestamptz, sa.profile_expiry_at)
		FROM signed_artifacts sa JOIN artifacts a ON a.id = sa.source_artifact_id
		JOIN devices d ON d.id = sa.device_id
		WHERE sa.id = $1 AND d.id = $2 AND a.bundle_identifier <> ''
		  AND COALESCE($3::timestamptz, sa.profile_expiry_at) IS NOT NULL`,
		params.ArtifactID, job.DeviceID, result.Expiry).Scan(&bundle, &name, &platform, &expiry)
	if errors.Is(err, pgx.ErrNoRows) {
		return nil
	}
	if err != nil {
		return err
	}
	if _, err := tx.Exec(ctx, `SELECT pg_advisory_xact_lock(hashtextextended($1, 0))`, platform+":"+bundle); err != nil {
		return err
	}
	var channel uuid.UUID
	err = tx.QueryRow(ctx, `
		SELECT id FROM application_channels
		WHERE platform = $1 AND expected_bundle_identifier = $2 AND release_channel = 'stable'
		ORDER BY created_at, id LIMIT 1`, platform, bundle).Scan(&channel)
	if errors.Is(err, pgx.ErrNoRows) {
		err = tx.QueryRow(ctx, `
			WITH app AS (INSERT INTO applications (name) VALUES ($1) RETURNING id)
			INSERT INTO application_channels (application_id, platform, expected_bundle_identifier)
			SELECT id, $2, $3 FROM app RETURNING id`, name, platform, bundle).Scan(&channel)
	}
	if err != nil {
		return err
	}
	_, err = tx.Exec(ctx, `
		WITH deployment AS (
			INSERT INTO deployments (device_id, channel_id, current_state, next_refresh_due_at)
			VALUES ($1, $2, 'installed', $3)
			ON CONFLICT (device_id, channel_id) DO UPDATE SET
				current_state = 'installed', next_refresh_due_at = EXCLUDED.next_refresh_due_at,
				last_refresh_result = NULL, last_refresh_error = NULL, updated_at = now()
			RETURNING id
		)
		INSERT INTO installation_records (deployment_id, installed_version, installed_build,
			installed_bundle_identifier, provisioning_expiry_at, verified_at, verification_state, signed_artifact_id, install_job_id)
		SELECT deployment.id, a.version, a.build_number, sa.signed_bundle_identifier, $4, now(), $7, sa.id, $6
		FROM deployment, signed_artifacts sa JOIN artifacts a ON a.id = sa.source_artifact_id
		WHERE sa.id = $5
		ON CONFLICT (deployment_id) DO UPDATE SET
			installed_version = EXCLUDED.installed_version, installed_build = EXCLUDED.installed_build,
			installed_bundle_identifier = EXCLUDED.installed_bundle_identifier,
			provisioning_expiry_at = EXCLUDED.provisioning_expiry_at, verified_at = EXCLUDED.verified_at,
			verification_state = EXCLUDED.verification_state,
			signed_artifact_id = EXCLUDED.signed_artifact_id, install_job_id = EXCLUDED.install_job_id`,
		job.DeviceID, channel, expiry.Add(-s.refreshLead), expiry, params.ArtifactID, job.ID, VerificationVerified)
	return err
}
