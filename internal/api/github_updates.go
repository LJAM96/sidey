package api

import (
	"context"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"os"
	"path"
	"regexp"
	"strings"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"
	"sidey/internal/artifacts"
	"sidey/internal/audit"
)

var githubRepoPattern = regexp.MustCompile(`^[A-Za-z0-9][A-Za-z0-9-]{0,38}/[A-Za-z0-9_.-]{1,100}$`)
var githubAssetPattern = regexp.MustCompile(`^[A-Za-z0-9_. *?-]{1,180}[.]ipa$`)
var stableIPAVersion = regexp.MustCompile(`^[0-9]{1,9}([.][0-9]{1,9}){0,3}$`)

type githubUpdateSource struct {
	deployment uuid.UUID
	repository string
	pattern    string
	bundle     string
	platform   string
	version    string
	lastAsset  int64
}

type githubReleaseAsset struct {
	ID     int64  `json:"id"`
	Name   string `json:"name"`
	State  string `json:"state"`
	Size   int64  `json:"size"`
	Digest string `json:"digest"`
	URL    string `json:"browser_download_url"`
}

type githubRelease struct {
	Draft      bool                 `json:"draft"`
	Prerelease bool                 `json:"prerelease"`
	Assets     []githubReleaseAsset `json:"assets"`
}

func (s *Server) handleSetGitHubUpdateSource(w http.ResponseWriter, r *http.Request) {
	id, err := uuid.Parse(r.PathValue("id"))
	if err != nil {
		s.writeError(w, http.StatusBadRequest, "invalid deployment id")
		return
	}
	if r.Method == http.MethodDelete {
		if _, err := s.pool.Exec(r.Context(), `DELETE FROM github_update_sources WHERE deployment_id = $1`, id); err != nil {
			s.writeError(w, http.StatusInternalServerError, "could not remove GitHub source")
			return
		}
		s.audit.Record(r.Context(), "admin", "deployment.github_source.removed")
		writeJSON(w, http.StatusOK, map[string]string{"status": "removed"})
		return
	}
	var req struct {
		Repository   string `json:"repository"`
		AssetPattern string `json:"asset_pattern"`
	}
	if err := decodeJSON(r, &req); err != nil {
		s.writeError(w, http.StatusBadRequest, err.Error())
		return
	}
	repo, repoOK := githubRepository(req.Repository)
	repo = strings.ToLower(repo)
	pattern := strings.TrimSpace(req.AssetPattern)
	if !repoOK || !githubAssetPattern.MatchString(strings.ToLower(pattern)) {
		s.writeError(w, http.StatusBadRequest, "enter a GitHub owner/repository and an IPA filename or pattern")
		return
	}
	tag, err := s.pool.Exec(r.Context(), `
		INSERT INTO github_update_sources (deployment_id, repository, asset_pattern)
		SELECT dep.id, $2, $3 FROM deployments dep
		JOIN installation_records ir ON ir.deployment_id = dep.id
		JOIN signed_artifacts sa ON sa.id = ir.signed_artifact_id
		WHERE dep.id = $1 AND dep.target = 'direct'
		ON CONFLICT (deployment_id) DO UPDATE SET repository = EXCLUDED.repository,
			asset_pattern = EXCLUDED.asset_pattern, artifact_id = NULL,
			last_asset_id = NULL, last_checked_at = NULL, last_error = ''`, id, repo, pattern)
	if err != nil {
		s.writeError(w, http.StatusInternalServerError, "could not save GitHub source")
		return
	}
	if tag.RowsAffected() == 0 {
		s.writeError(w, http.StatusNotFound, "a verified direct installation is required")
		return
	}
	s.audit.Record(r.Context(), "admin", "deployment.github_source.saved", audit.WithData(map[string]any{
		"deployment_id": id.String(), "repository": repo, "asset_pattern": pattern,
	}))
	writeJSON(w, http.StatusOK, map[string]string{"repository": repo, "asset_pattern": pattern})
}

func githubUpdateClient() *http.Client {
	return &http.Client{
		Timeout: 2 * time.Minute,
		CheckRedirect: func(req *http.Request, via []*http.Request) error {
			if len(via) >= 5 || req.URL.Scheme != "https" || req.URL.User != nil || req.URL.Port() != "" {
				return errors.New("invalid GitHub redirect")
			}
			// Downloads redirect to a signed link that needs no token.
			req.Header.Del("Authorization")
			switch req.URL.Hostname() {
			case "release-assets.githubusercontent.com", "objects.githubusercontent.com":
				if via[0].URL.Host == "github.com" || via[0].URL.Host == "api.github.com" {
					return nil
				}
			}
			return errors.New("unexpected GitHub redirect")
		},
	}
}

// SyncGitHubUpdates imports new IPAs for opted-in deployments and brings
// their next refresh forward. The regular scheduler decides when to install.
func (s *Server) SyncGitHubUpdates(ctx context.Context) error {
	return s.syncGitHubUpdates(ctx, githubUpdateClient())
}

func (s *Server) syncGitHubUpdates(ctx context.Context, client *http.Client) error {
	rows, err := s.pool.Query(ctx, `
		SELECT g.deployment_id, g.repository, g.asset_pattern, COALESCE(g.last_asset_id, 0),
		       a.bundle_identifier, COALESCE(a.platform, ''), COALESCE(a.version, '')
		FROM github_update_sources g
		JOIN deployments dep ON dep.id = g.deployment_id
		JOIN installation_records ir ON ir.deployment_id = dep.id
		JOIN signed_artifacts sa ON sa.id = ir.signed_artifact_id
		JOIN artifacts a ON a.id = sa.source_artifact_id
		WHERE dep.target = 'direct' AND dep.refresh_policy->'auto_update' = 'true'::jsonb
		ORDER BY g.last_checked_at NULLS FIRST, g.deployment_id`)
	if err != nil {
		return err
	}
	var sources []githubUpdateSource
	for rows.Next() {
		var source githubUpdateSource
		if err := rows.Scan(&source.deployment, &source.repository, &source.pattern, &source.lastAsset,
			&source.bundle, &source.platform, &source.version); err != nil {
			rows.Close()
			return err
		}
		sources = append(sources, source)
	}
	rows.Close()
	if err := rows.Err(); err != nil {
		return err
	}

	type listing struct {
		release githubRelease
		err     error
	}
	token := s.githubToken(ctx)
	releases := make(map[string]listing)
	for _, source := range sources {
		if ctx.Err() != nil {
			return ctx.Err()
		}
		entry, ok := releases[source.repository]
		if !ok {
			entry.release, entry.err = loadGitHubRelease(ctx, client, token, source.repository)
			releases[source.repository] = entry
		}
		if entry.err != nil {
			s.noteGitHubCheck(ctx, source, 0, entry.err.Error())
			continue
		}
		asset, err := selectGitHubAsset(entry.release, source)
		if err != nil {
			s.noteGitHubCheck(ctx, source, 0, err.Error())
			continue
		}
		if asset.ID == source.lastAsset {
			s.touchGitHubCheck(ctx, source)
			continue
		}
		if err := s.importGitHubAsset(ctx, client, token, source, asset); err != nil {
			s.noteGitHubCheck(ctx, source, 0, err.Error())
		}
	}
	return nil
}

func loadGitHubRelease(ctx context.Context, client *http.Client, token, repo string) (githubRelease, error) {
	var release githubRelease
	status, err := githubGetJSON(ctx, client, token, "/repos/"+repo+"/releases/latest", &release)
	if err != nil {
		return release, errors.New("could not read the latest release from GitHub")
	}
	if status != http.StatusOK {
		return release, githubAccessError(status, repo, token != "")
	}
	return release, nil
}

func selectGitHubAsset(release githubRelease, source githubUpdateSource) (githubReleaseAsset, error) {
	var selected githubReleaseAsset
	if release.Prerelease || release.Draft {
		return selected, errors.New("GitHub release is a draft or prerelease")
	}
	for _, asset := range release.Assets {
		match, _ := path.Match(source.pattern, asset.Name)
		if !match || asset.ID <= 0 || asset.State != "uploaded" || !strings.HasSuffix(strings.ToLower(asset.Name), ".ipa") {
			continue
		}
		if selected.ID != 0 {
			return githubReleaseAsset{}, errors.New("more than one IPA matches the configured pattern")
		}
		selected = asset
	}
	if selected.ID == 0 {
		return selected, errors.New("the latest stable release has no matching IPA")
	}
	u, err := url.Parse(selected.URL)
	prefix := "/" + source.repository + "/releases/download/"
	if err != nil || u.Scheme != "https" || u.Host != "github.com" || u.User != nil || u.RawQuery != "" || u.Fragment != "" ||
		!strings.HasPrefix(strings.ToLower(u.Path), prefix) || path.Base(u.Path) != selected.Name {
		return githubReleaseAsset{}, errors.New("unexpected GitHub asset URL")
	}
	return selected, nil
}

func (s *Server) importGitHubAsset(ctx context.Context, client *http.Client, token string, source githubUpdateSource, asset githubReleaseAsset) error {
	if asset.Size <= 0 || asset.Size > s.maxArtifactBytes {
		s.noteGitHubCheck(ctx, source, asset.ID, "GitHub IPA exceeds the allowed size or is empty")
		return nil
	}
	res, err := openGitHubAsset(ctx, client, token, source.repository, asset.ID, asset.URL)
	if err != nil {
		return errors.New("could not download GitHub IPA")
	}
	defer res.Body.Close()
	if res.StatusCode != http.StatusOK {
		return fmt.Errorf("GitHub IPA download returned HTTP %d", res.StatusCode)
	}
	sum, temp, err := s.artifacts.SaveToTemp(io.LimitReader(res.Body, asset.Size+1))
	if err != nil {
		return errors.New("could not store GitHub IPA download")
	}
	defer s.artifacts.DiscardTemp(temp)
	if info, err := os.Stat(temp); err != nil || info.Size() != asset.Size {
		return errors.New("downloaded IPA size does not match the GitHub asset")
	}
	if asset.Digest != "" && !strings.EqualFold(asset.Digest, "sha256:"+sum) {
		return errors.New("downloaded IPA digest does not match the GitHub asset")
	}

	meta, err := artifacts.Inspect(temp)
	if err != nil || meta.BundleIdentifier != source.bundle || meta.Platform == "" || meta.Platform != source.platform {
		s.noteGitHubCheck(ctx, source, asset.ID, "GitHub IPA bundle or platform does not match the installed app")
		return nil
	}
	if !stableIPAVersion.MatchString(meta.Version) || compareVersions(meta.Version, source.version) <= 0 {
		s.noteGitHubCheck(ctx, source, asset.ID, "GitHub IPA is not a newer stable version")
		return nil
	}
	origin := "github-auto"
	if githubRepoPrivate(ctx, client, token, source.repository) {
		origin = "github-auto-private"
	}
	return s.stageGitHubUpdate(ctx, source, asset, meta, sum, temp, origin)
}

func (s *Server) stageGitHubUpdate(ctx context.Context, source githubUpdateSource, asset githubReleaseAsset, meta *artifacts.Metadata, sum, temp, origin string) error {
	tx, err := s.pool.Begin(ctx)
	if err != nil {
		return errors.New("could not start GitHub update transaction")
	}
	defer tx.Rollback(ctx)
	if _, err := tx.Exec(ctx, `SELECT pg_advisory_xact_lock(hashtext($1))`, sum); err != nil {
		return errors.New("could not lock GitHub IPA")
	}
	var enabled bool
	err = tx.QueryRow(ctx, `
		SELECT COALESCE(dep.refresh_policy->'auto_update' = 'true'::jsonb, false)
		FROM github_update_sources g JOIN deployments dep ON dep.id = g.deployment_id
		WHERE g.deployment_id = $1 AND g.repository = $2 AND g.asset_pattern = $3
		  AND g.last_asset_id IS DISTINCT FROM $4
		FOR UPDATE OF g, dep`, source.deployment, source.repository, source.pattern, asset.ID).Scan(&enabled)
	if errors.Is(err, pgx.ErrNoRows) || (err == nil && !enabled) {
		return nil
	}
	if err != nil {
		return errors.New("could not confirm GitHub update policy")
	}
	if _, err := s.artifacts.Publish(sum, temp); err != nil {
		return errors.New("could not publish GitHub IPA")
	}
	var id uuid.UUID
	var state string
	// Turning on auto-update for this repository is the approval. It also
	// covers a copy the operator downloaded earlier that still awaits review,
	// but never one they rejected. Such a copy becomes an auto-update import,
	// so other deployments still have to opt in to the repository themselves.
	err = tx.QueryRow(ctx, `
		INSERT INTO artifacts (sha256, filename, bundle_identifier, version, build_number, platform, quarantine_state, source)
		VALUES ($1, $2, $3, $4, $5, $6, 'approved', $7)
		ON CONFLICT (sha256) DO UPDATE SET
			source = CASE artifacts.quarantine_state WHEN 'quarantined' THEN EXCLUDED.source ELSE artifacts.source END,
			quarantine_state = CASE artifacts.quarantine_state WHEN 'quarantined' THEN 'approved' ELSE artifacts.quarantine_state END
		RETURNING id, quarantine_state`,
		sum, asset.Name, meta.BundleIdentifier, meta.Version, meta.BuildNumber, meta.Platform, origin).Scan(&id, &state)
	if err != nil {
		return errors.New("could not register GitHub IPA")
	}
	message := ""
	if state != "approved" {
		message = "This IPA was rejected in the library, so it will not be installed."
	}
	if _, err := tx.Exec(ctx, `
		UPDATE github_update_sources SET artifact_id = $2, last_asset_id = $3, last_checked_at = now(), last_error = $4
		WHERE deployment_id = $1`, source.deployment, id, asset.ID, message); err != nil {
		return errors.New("could not associate GitHub IPA with deployment")
	}
	if state == "approved" {
		// A refresh that is already running may have chosen the old version,
		// so ask for another one after it. Otherwise one that is due suffices.
		if _, err := tx.Exec(ctx, `
			UPDATE deployments SET next_refresh_due_at = CASE WHEN EXISTS (
				SELECT 1 FROM jobs WHERE job_type = 'refresh' AND state IN ('claimed', 'in_progress')
				  AND parameters->>'deployment_id' = deployments.id::text
			) THEN now() ELSE LEAST(next_refresh_due_at, now()) END
			WHERE id = $1 AND last_refresh_result IS DISTINCT FROM 'attention'`, source.deployment); err != nil {
			return errors.New("could not schedule GitHub update")
		}
	}
	if err := tx.Commit(ctx); err != nil {
		return errors.New("could not save GitHub update")
	}
	s.audit.Record(ctx, "github-update", "deployment.github_ipa.detected", audit.WithData(map[string]any{
		"deployment_id": source.deployment, "repository": source.repository, "asset_id": asset.ID, "version": meta.Version,
	}))
	return nil
}

func (s *Server) noteGitHubCheck(ctx context.Context, source githubUpdateSource, assetID int64, message string) {
	_, err := s.pool.Exec(ctx, `
		UPDATE github_update_sources SET last_checked_at = now(), last_error = $4,
			last_asset_id = COALESCE(NULLIF($5::bigint, 0), last_asset_id)
		WHERE deployment_id = $1 AND repository = $2 AND asset_pattern = $3`,
		source.deployment, source.repository, source.pattern, message, assetID)
	if err != nil {
		s.logger.Warn("could not record GitHub update check", "error", err)
	}
}

func (s *Server) touchGitHubCheck(ctx context.Context, source githubUpdateSource) {
	_, _ = s.pool.Exec(ctx, `
		UPDATE github_update_sources SET last_checked_at = now()
		WHERE deployment_id = $1 AND repository = $2 AND asset_pattern = $3`,
		source.deployment, source.repository, source.pattern)
}
