package api

import (
	"net/http"

	"github.com/google/uuid"
	"sidey/internal/audit"
)

func (s *Server) handleSetDeploymentAutoUpdate(w http.ResponseWriter, r *http.Request) {
	id, err := uuid.Parse(r.PathValue("id"))
	var req struct {
		Enabled       *bool `json:"enabled"`
		CatalogSource *struct {
			Repository   string `json:"repository"`
			AssetPattern string `json:"asset_pattern"`
		} `json:"catalog_source"`
	}
	if err != nil || decodeJSON(r, &req) != nil || req.Enabled == nil {
		s.writeError(w, http.StatusBadRequest, "a deployment id and enabled flag are required")
		return
	}
	var repository, pattern string
	if req.CatalogSource != nil {
		repository, pattern = req.CatalogSource.Repository, req.CatalogSource.AssetPattern
		if !*req.Enabled || repository == "" || pattern == "" {
			s.writeError(w, http.StatusBadRequest, "an enabled update policy and complete catalog source are required")
			return
		}
	}
	var updated bool
	err = s.pool.QueryRow(r.Context(), `
		WITH suggestion AS (
			SELECT deployment_id, repository, asset_pattern
			FROM catalog_github_update_suggestions
			WHERE deployment_id = $1 AND repository = $3 AND asset_pattern = $4
		), policy AS (
			UPDATE deployments dep
			SET refresh_policy = jsonb_set(COALESCE(dep.refresh_policy, '{}'::jsonb), '{auto_update}', to_jsonb($2::boolean)),
			    updated_at = now()
			WHERE dep.id = $1 AND ($3 = '' OR EXISTS (
				SELECT 1 FROM suggestion WHERE NOT EXISTS (
					SELECT 1 FROM github_update_sources g WHERE g.deployment_id = dep.id
					AND (g.repository, g.asset_pattern) <> ($3, $4)
				)
			))
			RETURNING dep.id
		), source AS (
			INSERT INTO github_update_sources (deployment_id, repository, asset_pattern)
			SELECT deployment_id, repository, asset_pattern FROM suggestion JOIN policy ON policy.id = deployment_id
			ON CONFLICT (deployment_id) DO NOTHING
		)
		SELECT EXISTS (SELECT 1 FROM policy)`, id, *req.Enabled, repository, pattern).Scan(&updated)
	if err != nil {
		s.writeError(w, http.StatusInternalServerError, "could not change auto-update")
		return
	}
	if !updated {
		if req.CatalogSource != nil {
			s.writeError(w, http.StatusConflict, "the suggested catalog source is no longer available")
			return
		}
		s.writeError(w, http.StatusNotFound, "deployment not found")
		return
	}
	s.audit.Record(r.Context(), "admin", "deployment.auto_update.changed", audit.WithData(map[string]any{
		"deployment_id": id.String(), "enabled": *req.Enabled,
	}))
	writeJSON(w, http.StatusOK, map[string]bool{"enabled": *req.Enabled})
}
