CREATE TABLE github_update_sources (
    deployment_id uuid PRIMARY KEY REFERENCES deployments(id) ON DELETE CASCADE,
    repository text NOT NULL,
    asset_pattern text NOT NULL,
    artifact_id uuid REFERENCES artifacts(id) ON DELETE SET NULL,
    last_asset_id bigint,
    last_checked_at timestamptz,
    last_error text NOT NULL DEFAULT ''
);
