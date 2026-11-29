CREATE TABLE catalog_github_origins (
    artifact_id uuid NOT NULL REFERENCES artifacts(id) ON DELETE CASCADE,
    device_id uuid NOT NULL REFERENCES devices(id) ON DELETE CASCADE,
    repository text NOT NULL,
    asset_pattern text NOT NULL,
    PRIMARY KEY (artifact_id, device_id, repository, asset_pattern)
);

CREATE VIEW catalog_github_update_suggestions AS
SELECT dep.id AS deployment_id, min(origin.repository) AS repository,
       min(origin.asset_pattern) AS asset_pattern
FROM deployments dep
JOIN installation_records ir ON ir.deployment_id = dep.id
JOIN signed_artifacts sa ON sa.id = ir.signed_artifact_id AND sa.device_id = dep.device_id
JOIN catalog_github_origins origin ON origin.artifact_id = sa.source_artifact_id
    AND origin.device_id = dep.device_id
WHERE dep.target = 'direct' AND ir.verified_at IS NOT NULL
GROUP BY dep.id
HAVING count(*) = 1;
