package api

// The Svelte dashboard (web/v2, built from web-src/) is embedded in
// the Go binary alongside the legacy dashboard until feature parity.
// These tests pin the serving contract: /v2/ serves the new app
// shell and its assets, and / keeps serving the legacy dashboard.

import (
	"io"
	"net/http"
	"regexp"
	"strings"
	"testing"
)

func TestLegacyDashboardStillServedAtRoot(t *testing.T) {
	res, err := http.Get(httpServer.URL + "/")
	if err != nil {
		t.Fatal(err)
	}
	defer res.Body.Close()
	body, _ := io.ReadAll(res.Body)
	if res.StatusCode != http.StatusOK {
		t.Fatalf("GET / = %d", res.StatusCode)
	}
	if !strings.Contains(string(body), "My Devices") {
		t.Error("legacy dashboard marker missing at / (regression: root must stay legacy until parity)")
	}
}

func TestWebV2SvelteAppServed(t *testing.T) {
	res, err := http.Get(httpServer.URL + "/v2/")
	if err != nil {
		t.Fatal(err)
	}
	defer res.Body.Close()
	body, _ := io.ReadAll(res.Body)
	if res.StatusCode != http.StatusOK {
		t.Fatalf("GET /v2/ = %d", res.StatusCode)
	}
	html := string(body)
	if !strings.Contains(html, "Sidey") || !strings.Contains(html, `id="app"`) {
		t.Errorf("/v2/ does not look like the Svelte app shell:\n%.300s", html)
	}
	// The referenced JS bundle must also be embedded and served.
	m := regexp.MustCompile(`src="([^"]+\.js)"`).FindStringSubmatch(html)
	if m == nil {
		t.Fatalf("no script asset referenced in /v2/ index:\n%.300s", html)
	}
	asset := m[1]
	if !strings.HasPrefix(asset, "/") {
		asset = "/v2/" + strings.TrimPrefix(asset, "./")
	}
	ares, err := http.Get(httpServer.URL + asset)
	if err != nil {
		t.Fatal(err)
	}
	defer ares.Body.Close()
	if ares.StatusCode != http.StatusOK {
		t.Fatalf("GET %s = %d (built asset missing from embed?)", asset, ares.StatusCode)
	}
}
