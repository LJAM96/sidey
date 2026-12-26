package api

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

const testGitHubToken = "github_pat_0123456789abcdefghijklmnop"

// privateGitHub answers like GitHub does for a private repository: 404
// without the token, and downloads only through the API.
func privateGitHub(t *testing.T, ipa []byte) *[]string {
	t.Helper()
	dir := t.TempDir()
	t.Setenv("SIDEY_GITHUB_TOKEN_FILE", filepath.Join(dir, "token.json"))
	t.Setenv("SIDEY_STORE_SOURCES_FILE", filepath.Join(dir, "sources.json"))
	clearStoreCache()
	t.Cleanup(clearStoreCache)
	leaks := &[]string{}
	asset := func(id int, name string) map[string]any {
		return map[string]any{"id": id, "name": name, "state": "uploaded", "size": len(ipa),
			"browser_download_url": "https://github.com/me/secret/releases/download/v2.0.0/" + name}
	}
	release := map[string]any{"tag_name": "v2.0.0", "published_at": "2026-12-24T00:00:00Z",
		"assets": []any{asset(1, "App-iOS-2.0.0.ipa"), asset(2, "App-tvOS-2.0.0.ipa")}}
	original := http.DefaultTransport
	http.DefaultTransport = roundTripFunc(func(req *http.Request) (*http.Response, error) {
		if strings.HasPrefix(req.URL.Host, "127.0.0.1") {
			return original.RoundTrip(req)
		}
		reply := func(status int, body any, header http.Header) (*http.Response, error) {
			data, ok := body.([]byte)
			if !ok {
				data, _ = json.Marshal(body)
			}
			if header == nil {
				header = http.Header{}
			}
			return &http.Response{StatusCode: status, Header: header, Body: io.NopCloser(bytes.NewReader(data)), Request: req}, nil
		}
		auth := req.Header.Get("Authorization")
		if auth != "" && req.URL.Host != "api.github.com" {
			*leaks = append(*leaks, req.URL.Host)
		}
		if req.URL.Host == "release-assets.githubusercontent.com" {
			return reply(200, ipa, nil)
		}
		if req.URL.Host != "api.github.com" || auth != "Bearer "+testGitHubToken {
			if auth != "" {
				return reply(401, nil, nil)
			}
			return reply(404, nil, nil)
		}
		switch req.URL.Path {
		case "/user":
			return reply(200, map[string]string{"login": "me"}, http.Header{"Github-Authentication-Token-Expiration": {"2027-03-01 00:00:00 UTC"}})
		case "/repos/me/secret":
			return reply(200, map[string]bool{"private": true}, nil)
		case "/repos/me/secret/releases":
			return reply(200, []any{release}, nil)
		case "/repos/me/secret/releases/latest", "/repos/me/secret/releases/tags/v2.0.0":
			return reply(200, release, nil)
		case "/repos/me/secret/releases/assets/2":
			return reply(302, nil, http.Header{"Location": {"https://release-assets.githubusercontent.com/signed"}})
		}
		return reply(404, nil, nil)
	})
	t.Cleanup(func() { http.DefaultTransport = original })
	return leaks
}

func TestPrivateGitHubSource(t *testing.T) {
	truncate(t)
	ipa := testIPAVersion(t, "com.example.Secret", "AppleTVOS", "2.0.0")
	leaks := privateGitHub(t, ipa)
	_, key := enrolAgent(t, "private github")
	device := reportDevice(t, key, "00008020-0000000000000001")

	add := map[string]string{"url": "https://github.com/me/secret/releases"}
	res, body := doJSON(t, "POST", "/api/v1/admin/store/sources", adminKey, add)
	if res.StatusCode != http.StatusUnprocessableEntity || !strings.Contains(fmt.Sprint(body), "token") {
		t.Fatalf("unreadable source accepted: %d %v", res.StatusCode, body)
	}

	if res, body = doJSON(t, "PUT", "/api/v1/admin/github-token", adminKey, map[string]string{"token": testGitHubToken + "x"}); res.StatusCode != http.StatusUnprocessableEntity {
		t.Fatalf("rejected token saved: %d %v", res.StatusCode, body)
	}
	res, body = doJSON(t, "PUT", "/api/v1/admin/github-token", adminKey, map[string]string{"token": testGitHubToken})
	if res.StatusCode != http.StatusOK || body["login"] != "me" || body["expires_at"] != "2027-03-01T00:00:00Z" {
		t.Fatalf("save token: %d %v", res.StatusCode, body)
	}
	if info, err := os.Stat(githubTokenPath()); err != nil || info.Mode().Perm() != 0o600 {
		t.Fatalf("token file: %v %v", info, err)
	}
	if _, body = doJSON(t, "GET", "/api/v1/admin/github-token", adminKey, nil); strings.Contains(fmt.Sprint(body), "github_pat_") {
		t.Fatal("token returned by the API")
	}
	for range 2 {
		if res, body = doJSON(t, "POST", "/api/v1/admin/store/sources", adminKey, add); res.StatusCode != http.StatusCreated || body["url"] != "me/secret" {
			t.Fatalf("add source: %d %v", res.StatusCode, body)
		}
	}
	sources := loadCustomSourcesFile()
	if len(sources) != 1 {
		t.Fatalf("adding twice kept %d entries", len(sources))
	}

	apps := fetchGitHubApps(t.Context(), &http.Client{}, sources[0], testGitHubToken)
	if len(apps) != 2 || apps[0].Platform != "" || apps[1].Platform != "tvos" || !apps[1].Private {
		t.Fatalf("apps: %+v", apps)
	}

	install := map[string]any{"name": "Secret", "download_url": apps[1].DownloadURL, "device_id": device, "mode": "native"}
	res, body = doJSON(t, "POST", "/api/v1/admin/store/install", adminKey, install)
	if res.StatusCode != http.StatusCreated {
		t.Fatalf("install: %d %v", res.StatusCode, body)
	}
	if _, err := pool.Exec(t.Context(), `UPDATE artifacts SET quarantine_state = 'approved'`); err != nil {
		t.Fatal(err)
	}
	if len(*leaks) != 0 {
		t.Fatalf("token sent to %v", *leaks)
	}

	// The list that needs no login must not mention the private app.
	globalStoreCache.Lock()
	globalStoreCache.apps, globalStoreCache.updatedAt = apps, server.now()
	globalStoreCache.Unlock()
	var public bytes.Buffer
	open, err := http.Get(httpServer.URL + "/api/v1/store/source.json")
	if err != nil {
		t.Fatal(err)
	}
	defer open.Body.Close()
	_, _ = io.Copy(&public, open.Body)
	if open.StatusCode != http.StatusOK || strings.Contains(strings.ToLower(public.String()), "secret") {
		t.Fatalf("public list: %d %s", open.StatusCode, public.String())
	}
}

func TestGitHubTokenIsOnlyUsedForAddedRepositories(t *testing.T) {
	privateGitHub(t, nil)
	if err := writePrivateFile(githubTokenPath(), []byte(`{"token":"`+testGitHubToken+`"}`)); err != nil {
		t.Fatal(err)
	}
	if err := server.saveCustomSources([]StoreSource{{ID: "a", Type: "github", URL: "me/secret/releases"}}); err != nil {
		t.Fatal(err)
	}
	if server.githubTokenForSource(t.Context(), "Me/Secret") == "" || server.githubTokenForSource(t.Context(), "me/other") != "" {
		t.Fatal("token offered for the wrong repository")
	}
}

func TestGitHubUpdateReadsPrivateRelease(t *testing.T) {
	ipa := []byte("ipa")
	leaks := privateGitHub(t, ipa)
	ctx, client := context.Background(), githubUpdateClient()
	if _, err := loadGitHubRelease(ctx, client, "", "me/secret"); err == nil || !strings.Contains(err.Error(), "token") {
		t.Fatalf("without a token: %v", err)
	}
	release, err := loadGitHubRelease(ctx, client, testGitHubToken, "me/secret")
	if err != nil {
		t.Fatal(err)
	}
	asset, err := selectGitHubAsset(release, githubUpdateSource{repository: "me/secret", pattern: "App-tvOS-*.ipa"})
	if err != nil {
		t.Fatal(err)
	}
	res, err := openGitHubAsset(ctx, client, testGitHubToken, "me/secret", asset.ID, asset.URL)
	if err != nil {
		t.Fatal(err)
	}
	defer res.Body.Close()
	if data, _ := io.ReadAll(res.Body); !bytes.Equal(data, ipa) || len(*leaks) != 0 {
		t.Fatalf("download %q, token sent to %v", data, *leaks)
	}
}

func TestGitHubRepositoryNames(t *testing.T) {
	for raw, want := range map[string]string{
		"me/app": "me/app", "https://github.com/Me/App/releases": "Me/App", "github.com/me/app.git": "me/app",
		"https://www.github.com/me/app/releases/tag/v1?x=1#y": "me/app",
	} {
		if got, ok := githubRepository(raw); !ok || got != want {
			t.Errorf("%s: %q %t", raw, got, ok)
		}
	}
	for _, raw := range []string{"", "me", "me/..", "https://evil.example/me/app"} {
		if got, ok := githubRepository(raw); ok {
			t.Errorf("accepted %s as %s", raw, got)
		}
	}
}
