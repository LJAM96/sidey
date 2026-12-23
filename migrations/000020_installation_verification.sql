-- 000020_installation_verification.sql
-- Explicit verification state for installation records.
--
-- Previously a completed refresh without a reported provisioning expiry
-- fell back to an assumed 7-day validity window and stamped verified_at,
-- silently converting an estimate into "verified". That could schedule
-- the next renewal too late while the dashboard showed a healthy app.
--
-- verification_state records what was actually confirmed:
--   verified             install + bundle identity + real profile expiry
--                        confirmed by the device service
--   installed_unverified the installer reported success but confirmation
--                        is incomplete (no real expiry, or a bundle
--                        mismatch); verified_at is NOT advanced
--   unknown              no completed install has been recorded
--
-- "Expired" and "attention required" are derived states (provisioning
-- expiry in the past; deployments.last_refresh_result = 'attention')
-- and are not stored here.

ALTER TABLE installation_records
    ADD COLUMN IF NOT EXISTS verification_state text NOT NULL DEFAULT 'unknown';

ALTER TABLE installation_records
    DROP CONSTRAINT IF EXISTS chk_installation_verification_state;

ALTER TABLE installation_records
    ADD CONSTRAINT chk_installation_verification_state
    CHECK (verification_state IN ('verified', 'installed_unverified', 'unknown'));

UPDATE installation_records
SET verification_state = 'verified'
WHERE verified_at IS NOT NULL AND provisioning_expiry_at IS NOT NULL
  AND verification_state = 'unknown';
