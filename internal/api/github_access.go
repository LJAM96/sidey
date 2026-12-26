package api

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"os"
	"path/filepath"
	"regexp"
	"strings"
	"time"

	"sidey/internal/audit"
)

// controlPlaneStateDir survives container and host restarts. /run/sidey does
// not: it is memory-backed.
const controlPlaneStateDir = "/var/lib/sidey/signing-worker/control-plane"

const githubAPI = "https://api.github.com"

var githubTokenPattern = regexp.MustCompile(`^(github_pat_|gh[pousr]_)[A-Za-z0-9_]{20,250}$`)

// githubCredential lets Sidey read private repositories. The token is written
// to a private file, sent only to GitHub's API and never returned by Sidey.
type githubCredential struct {
	Token     string `json:"token"`
	Login     string `json:"login"`
	ExpiresAt string `json:"expires_at,omitempty"`
	// Set when the token came from Connect GitHub rather than being pasted.
	ClientID     string `json:"client_id,omitempty"`
	RefreshToken string `json:"refresh_token,omitempty"`
}

func githubTokenPath() string {
	if p := os.Getenv("SIDEY_GITHUB_TOKEN_FILE"); p != "" {
		return p
	}
	return filepath.Join(controlPlaneStateDir, "github-token.json")
}

func loadGitHubCredential() githubCredential {
	var c githubCredential
	if data, err := os.ReadFile(githubTokenPath()); err == nil {
		_ = json.Unmarshal(data, &c)
	}
	return c
}

func writePrivateFile(path string, data []byte) error {
	if err := os.MkdirAll(filepath.Dir(path), 0o700); err != nil {
		return err
	}
	temp, err := os.CreateTemp(filepath.Dir(path), ".tmp-*") // created 0600
	if err != nil {
		return err
	}
	defer os.Remove(temp.Name())
	_, err = temp.Write(data)
	if closeErr := temp.Close(); err == nil {
		err = closeErr
	}
	if err != nil {
		return err
	}
	return os.Rename(temp.Name(), path)
}

// githubRepository reads owner/repository from a name or any link into it,
// such as its releases page.
func githubRepository(raw string) (string, bool) {
	raw = strings.TrimSpace(raw)
	if i := strings.Index(raw, "://"); i >= 0 {
		raw = raw[i+3:]
	}
	if i := strings.IndexAny(raw, "?#"); i >= 0 {
		raw = raw[:i]
	}
	raw = strings.TrimPrefix(strings.TrimPrefix(raw, "www."), "github.com/")
	parts := strings.Split(strings.Trim(raw, "/"), "/")
	if len(parts) < 2 {
		return "", false
	}
	name := strings.TrimSuffix(parts[1], ".git")
	repo := parts[0] + "/" + name
	return repo, githubRepoPattern.MatchString(repo) && name != "." && name != ".."
}

// githubGet calls the GitHub API. A token GitHub refuses must not hide public
// repositories, so the call is then repeated without it.
func githubGet(ctx context.Context, client *http.Client, token, path, accept string) (*http.Response, error) {
	for {
		req, err := http.NewRequestWithContext(ctx, http.MethodGet, githubAPI+path, nil)
		if err != nil {
			return nil, err
		}
		req.Header.Set("Accept", accept)
		req.Header.Set("User-Agent", "Sidey-ControlPlane/1.0")
		if token != "" {
			req.Header.Set("Authorization", "Bearer "+token)
		}
		res, err := client.Do(req)
		if err != nil {
			return nil, err
		}
		if token != "" && (res.StatusCode == http.StatusUnauthorized || res.StatusCode == http.StatusForbidden) {
			res.Body.Close()
			token = ""
			continue
		}
		return res, nil
	}
}

const githubJSON = "application/vnd.github+json"

func githubGetJSON(ctx context.Context, client *http.Client, token, path string, into any) (int, error) {
	res, err := githubGet(ctx, client, token, path, githubJSON)
	if err != nil {
		return 0, err
	}
	defer res.Body.Close()
	if res.StatusCode != http.StatusOK {
		return res.StatusCode, nil
	}
	return res.StatusCode, json.NewDecoder(io.LimitReader(res.Body, 8<<20)).Decode(into)
}

// githubAccessError explains why a repository could not be read. GitHub
// answers 404 for private repositories the caller may not see.
func githubAccessError(status int, repo string, hasToken bool) error {
	switch {
	case status == http.StatusNotFound && hasToken:
		return fmt.Errorf("GitHub can't find %s, or Sidey's GitHub access does not include it", repo)
	case status == http.StatusNotFound:
		return fmt.Errorf("GitHub can't find %s; if it is private, connect GitHub or add a token in the App Store panel", repo)
	case status == http.StatusForbidden || status == http.StatusTooManyRequests:
		return errors.New("GitHub is limiting requests; try again later")
	}
	return fmt.Errorf("GitHub release lookup returned HTTP %d", status)
}

// githubRepoPrivate reports whether a repository is private. When unsure it
// says yes, because the answer decides what Sidey publishes without a login.
func githubRepoPrivate(ctx context.Context, client *http.Client, token, repo string) bool {
	if token == "" {
		return false
	}
	var info struct {
		Private *bool `json:"private"`
	}
	status, err := githubGetJSON(ctx, client, token, "/repos/"+repo, &info)
	return err != nil || status != http.StatusOK || info.Private == nil || *info.Private
}

// openGitHubAsset downloads a release file. Private files are only available
// through the API; without a token the ordinary public link is used.
func openGitHubAsset(ctx context.Context, client *http.Client, token, repo string, id int64, link string) (*http.Response, error) {
	if token != "" && id > 0 {
		res, err := githubGet(ctx, client, token, fmt.Sprintf("/repos/%s/releases/assets/%d", repo, id), "application/octet-stream")
		if err == nil && res.StatusCode == http.StatusOK {
			return res, nil
		}
		if err == nil {
			res.Body.Close()
		}
	}
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, link, nil)
	if err != nil {
		return nil, err
	}
	req.Header.Set("User-Agent", "Sidey-Store-Downloader/1.0")
	return client.Do(req)
}

// githubAssetID finds the release file behind a public-style download link.
func githubAssetID(ctx context.Context, client *http.Client, token, repo, link string) int64 {
	u, err := url.Parse(link)
	if err != nil {
		return 0
	}
	parts := strings.Split(strings.TrimPrefix(u.EscapedPath(), "/"), "/") // owner/repo/releases/download/tag/file
	if len(parts) != 6 {
		return 0
	}
	name, err := url.PathUnescape(parts[5])
	if err != nil {
		return 0
	}
	var release githubRelease
	if _, err := githubGetJSON(ctx, client, token, "/repos/"+repo+"/releases/tags/"+parts[4], &release); err != nil {
		return 0
	}
	for _, asset := range release.Assets {
		if asset.Name == name {
			return asset.ID
		}
	}
	return 0
}

// githubTokenForSource returns the token only for repositories the operator
// added, so an install request cannot name any other repository it can read.
func (s *Server) githubTokenForSource(ctx context.Context, repo string) string {
	for _, source := range s.loadStoreSources() {
		if source.Type != "github" || source.IsDefault {
			continue
		}
		if name, ok := githubRepository(source.URL); ok && strings.EqualFold(name, repo) {
			return s.githubToken(ctx)
		}
	}
	return ""
}

func (s *Server) handleGitHubToken(w http.ResponseWriter, r *http.Request) {
	switch r.Method {
	case http.MethodGet:
		writeJSON(w, http.StatusOK, githubStatus(loadGitHubCredential()))
		return
	case http.MethodDelete:
		githubCredentialMu.Lock()
		err := os.Remove(githubTokenPath())
		githubCredentialMu.Unlock()
		if err != nil && !errors.Is(err, os.ErrNotExist) {
			s.writeError(w, http.StatusInternalServerError, "could not remove the GitHub token")
			return
		}
		s.audit.Record(r.Context(), "admin", "github_token.removed")
		clearStoreCache()
		writeJSON(w, http.StatusOK, githubStatus(githubCredential{}))
		return
	}
	var req struct {
		Token string `json:"token"`
	}
	if err := decodeJSON(r, &req); err != nil {
		s.writeError(w, http.StatusBadRequest, "invalid request")
		return
	}
	c := githubCredential{Token: strings.TrimSpace(req.Token)}
	if !githubTokenPattern.MatchString(c.Token) {
		s.writeError(w, http.StatusBadRequest, "that is not a GitHub token; it should start with github_pat_")
		return
	}
	// Asked directly: githubGet would fall back to an anonymous request.
	check, err := http.NewRequestWithContext(r.Context(), http.MethodGet, githubAPI+"/user", nil)
	if err != nil {
		s.writeError(w, http.StatusInternalServerError, "could not check the GitHub token")
		return
	}
	check.Header.Set("Accept", githubJSON)
	check.Header.Set("User-Agent", "Sidey-ControlPlane/1.0")
	check.Header.Set("Authorization", "Bearer "+c.Token)
	res, err := (&http.Client{Timeout: 15 * time.Second}).Do(check)
	if err != nil {
		s.writeError(w, http.StatusBadGateway, "could not reach GitHub to check the token")
		return
	}
	defer res.Body.Close()
	var user struct {
		Login string `json:"login"`
	}
	if res.StatusCode != http.StatusOK || json.NewDecoder(io.LimitReader(res.Body, 1<<20)).Decode(&user) != nil {
		s.writeError(w, http.StatusUnprocessableEntity, "GitHub did not accept this token; it may have expired or been copied incompletely")
		return
	}
	c.Login = user.Login
	if at, err := time.Parse("2006-01-02 15:04:05 MST", res.Header.Get("github-authentication-token-expiration")); err == nil {
		c.ExpiresAt = at.UTC().Format(time.RFC3339)
	}
	githubCredentialMu.Lock()
	err = saveGitHubCredential(c)
	githubCredentialMu.Unlock()
	if err != nil {
		s.logger.Error("could not save GitHub token", "error", err)
		s.writeError(w, http.StatusInternalServerError, "could not save the GitHub token")
		return
	}
	s.audit.Record(r.Context(), "admin", "github_token.saved", audit.WithData(map[string]any{"login": c.Login}))
	clearStoreCache()
	writeJSON(w, http.StatusOK, githubStatus(c))
}
