package api

import (
	"bytes"
	"io"
	"net/http"
	"testing"

	"github.com/google/uuid"
)

func TestCatalogGitHubSourceOptIn(t *testing.T) {
	truncate(t)
	ctx := t.Context()
	_, key := enrolAgent(t, "catalog GitHub fixture")
	device := reportDevice(t, key, "00008120-0000000000000993")
	const bundle = "com.example.CatalogApp"
	const downloadURL = "https://github.com/SideStore/SideStore/releases/download/v1.2.3/SideStore-v1.2.3-iOS.ipa"
	ipa := testIPAVersion(t, bundle, "iPhoneOS", "1.2.3")
	transport := http.DefaultTransport
	http.DefaultTransport = roundTripFunc(func(req *http.Request) (*http.Response, error) {
		if req.URL.String() == downloadURL {
			return &http.Response{StatusCode: http.StatusOK, Body: io.NopCloser(bytes.NewReader(ipa))}, nil
		}
		return transport.RoundTrip(req)
	})
	t.Cleanup(func() { http.DefaultTransport = transport })
	res, body := doJSON(t, "POST", "/api/v1/admin/store/install", adminKey, map[string]any{
		"name": "SideStore", "download_url": downloadURL, "device_id": device, "mode": "native",
	})
	if res.StatusCode != http.StatusCreated || body["quarantine_state"] != "quarantined" {
		t.Fatalf("catalog import: %d %v", res.StatusCode, body)
	}
	artifact := uuid.MustParse(body["artifact_id"].(string))
	res, body = doJSON(t, "PATCH", "/api/v1/artifacts/"+artifact.String(), adminKey, map[string]string{"state": "approved"})
	if res.StatusCode != http.StatusOK {
		t.Fatalf("approve catalog import: %d %v", res.StatusCode, body)
	}
	deployment := newDeployment(t, device, "catalog")
	otherDevice := reportDevice(t, key, "00008120-0000000000000994")
	other := newDeployment(t, otherDevice, "catalog-other")
	for dep, dev := range map[uuid.UUID]uuid.UUID{deployment: device, other: otherDevice} {
		if _, err := pool.Exec(ctx, `
			WITH account AS (
				INSERT INTO apple_accounts (label) VALUES ($3) RETURNING id
			), signed AS (
				INSERT INTO signed_artifacts (source_artifact_id, device_id, account_id, signed_bundle_identifier, profile_expiry_at)
				SELECT $1, $2, id, 'com.example.CatalogApp.TEAM', now() + interval '7 days' FROM account
				RETURNING id
			)
			INSERT INTO installation_records (deployment_id, signed_artifact_id, provisioning_expiry_at, verified_at)
			SELECT $4, id, now() + interval '7 days', now() FROM signed`, artifact, dev, dev.String(), dep); err != nil {
			t.Fatal(err)
		}
	}
	const repo, pattern = "sidestore/sidestore", "SideStore-*-iOS.ipa"
	var suggestedRepo, suggestedPattern string
	if err := pool.QueryRow(ctx, `SELECT repository, asset_pattern FROM catalog_github_update_suggestions WHERE deployment_id = $1`,
		deployment).Scan(&suggestedRepo, &suggestedPattern); err != nil || suggestedRepo != repo || suggestedPattern != pattern {
		t.Fatalf("catalog suggestion: %q %q, %v", suggestedRepo, suggestedPattern, err)
	}
	var configured bool
	if err := pool.QueryRow(ctx, `SELECT EXISTS (SELECT 1 FROM github_update_sources)`).Scan(&configured); err != nil || configured {
		t.Fatalf("source configured before opt-in: %t, %v", configured, err)
	}
	request := map[string]any{"enabled": true, "catalog_source": map[string]string{"repository": repo, "asset_pattern": pattern}}
	res, body = doJSON(t, "PATCH", "/api/v1/admin/deployments/"+other.String()+"/auto-update", adminKey, request)
	if res.StatusCode != http.StatusConflict {
		t.Fatalf("accepted catalog source for a different device: %d %v", res.StatusCode, body)
	}
	res, body = doJSON(t, "PATCH", "/api/v1/admin/deployments/"+deployment.String()+"/auto-update", adminKey, request)
	if res.StatusCode != http.StatusOK {
		t.Fatalf("catalog opt-in: %d %v", res.StatusCode, body)
	}
	var enabled bool
	if err := pool.QueryRow(ctx, `
		SELECT g.repository, g.asset_pattern, dep.refresh_policy->'auto_update' = 'true'::jsonb
		FROM github_update_sources g JOIN deployments dep ON dep.id = g.deployment_id
		WHERE dep.id = $1`, deployment).Scan(&suggestedRepo, &suggestedPattern, &enabled); err != nil ||
		!enabled || suggestedRepo != repo || suggestedPattern != pattern {
		t.Fatalf("opt-in saved %q %q enabled %t, %v", suggestedRepo, suggestedPattern, enabled, err)
	}
	res, body = doJSON(t, "PUT", "/api/v1/admin/deployments/"+deployment.String()+"/github-source", adminKey,
		map[string]string{"repository": repo, "asset_pattern": "SideStore.ipa"})
	if res.StatusCode != http.StatusOK {
		t.Fatalf("override suggested source: %d %v", res.StatusCode, body)
	}
	res, body = doJSON(t, "PATCH", "/api/v1/admin/deployments/"+deployment.String()+"/auto-update", adminKey, request)
	if res.StatusCode != http.StatusConflict {
		t.Fatalf("stale suggestion replaced manual source: %d %v", res.StatusCode, body)
	}
}

func TestCatalogGitHubOrigin(t *testing.T) {
	for _, tc := range []struct {
		url, pattern string
	}{
		{"https://github.com/SideStore/SideStore/releases/download/v1.2.3/SideStore.ipa", "SideStore.ipa"},
		{"https://github.com/SideStore/SideStore/releases/download/v1.2.3/SideStore-1.2.3-debug.ipa", "SideStore-*-debug.ipa"},
		{"https://github.com/SideStore/SideStore/releases/download/v1.2.3/SideStore-11.2.3.ipa", "SideStore-11.2.3.ipa"},
		{"https://github.com/SideStore/SideStore/releases/download/v2/SideStore-v2.ipa", "SideStore-*.ipa"},
		{"https://github.com/SomeFork/SideStore/releases/download/v1.2.3/SideStore.ipa", "SideStore.ipa"},
		{"https://github.com.example/SideStore/SideStore/releases/download/v1.2.3/SideStore.ipa", ""},
		{"https://github.com/SideStore/SideStore/releases/download/%2e%2e%2fother/SideStore.ipa", ""},
		{"https://github.com/SideStore/SideStore/releases/download/v1.2.3/SideStore%2A.ipa", ""},
	} {
		_, got := catalogGitHubOrigin(tc.url)
		if got != tc.pattern {
			t.Errorf("%s: pattern %q, want %q", tc.url, got, tc.pattern)
		}
	}
}
