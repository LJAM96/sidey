package main

import (
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"testing"
	"time"
)

func TestConfiguredProvidersPreserveOrder(t *testing.T) {
	urls, err := configuredProviders("http://127.0.0.1:6970/", "https://example.test/, https://example.test,")
	want := []string{"http://127.0.0.1:6970", "https://example.test"}
	if err != nil || !reflect.DeepEqual(urls, want) {
		t.Fatalf("got %v, %v", urls, err)
	}
}

func TestConfiguredProvidersRejectInsecureRemote(t *testing.T) {
	for _, url := range []string{"http://example.test", "https://user:pass@example.test", "https://example.test/?secret=1"} {
		if _, err := configuredProviders("http://localhost:6970", url); err == nil {
			t.Fatalf("accepted invalid fallback %q", url)
		}
	}
}

func TestRetiredClientProfilesUpgrade(t *testing.T) {
	for in, want := range map[string]string{
		"": "current", "iloader-2.4.2": "current", "october": "current",
		"provider": "provider", "custom": "custom", "bogus": "",
	} {
		if got := clientProfile(in); got != want {
			t.Errorf("clientProfile(%q) = %q, want %q", in, got, want)
		}
	}
}

func TestSigningFailuresNameTheRightCause(t *testing.T) {
	for _, tc := range []struct{ category, details, want string }{
		{"apple_unavailable", "Received error response from grandslam 503", "apple_unavailable"},
		{"anisette", "Failed to provision", "network"},
		{"auth", "wrong password", "auth"},
		{"other", "Auth error -29004: possible environment mismatch", "auth"},
		{"provisioning", "Not enough available app IDs", "provisioning"},
		{"certificate", "limit reached; anisette ok", "certificate"},
	} {
		if got, _ := publicSigningFailure(tc.category, tc.details); got != tc.want {
			t.Errorf("%s/%s = %s, want %s", tc.category, tc.details, got, tc.want)
		}
	}
}

func TestRedactFailureDropsPersonalData(t *testing.T) {
	got := redactFailure("login failed for me@example.com code 123456 phone +44 7700 900123 token QUJDREVGR0hJSktMTU5PUFFSU1RVVg== status 503 error -29003")
	for _, secret := range []string{"me@example.com", "123456", "7700", "QUJDREVG"} {
		if strings.Contains(got, secret) {
			t.Errorf("leaked %q in %q", secret, got)
		}
	}
	for _, keep := range []string{"503", "-29003"} {
		if !strings.Contains(got, keep) {
			t.Errorf("dropped %q from %q", keep, got)
		}
	}
}

// A sign-in can outlast the job lease while the user finds their code.
func TestLeaseIsRenewedWhileWaiting(t *testing.T) {
	renewed := make(chan string, 100)
	server := httptest.NewServer(http.HandlerFunc(func(_ http.ResponseWriter, r *http.Request) {
		body, _ := io.ReadAll(r.Body)
		renewed <- r.URL.Path + " " + string(body)
	}))
	defer server.Close()
	stop := keepLease(config{controlPlane: server.URL}, "key", "job-1", 10*time.Millisecond)
	select {
	case got := <-renewed:
		if got != `/api/v1/jobs/job-1/status {"state":"in_progress"}` {
			t.Fatalf("unexpected renewal %q", got)
		}
	case <-time.After(5 * time.Second):
		t.Fatal("lease was never renewed")
	}
	stop()
	for len(renewed) > 0 {
		<-renewed
	}
	time.Sleep(50 * time.Millisecond)
	if len(renewed) != 0 {
		t.Fatal("lease renewed after the job finished")
	}
}

// Switching provider makes Apple ask for a code, which only a person can enter.
func TestUnattendedJobsKeepTheTrustedProvider(t *testing.T) {
	down := httptest.NewServer(http.NotFoundHandler())
	defer down.Close()
	up := httptest.NewServer(http.HandlerFunc(func(http.ResponseWriter, *http.Request) {}))
	defer up.Close()
	cfg := config{agentStateDir: t.TempDir(), providers: []string{down.URL, up.URL}}
	check := func(jobType, want string) {
		t.Helper()
		if got, err := chooseProvider(cfg, jobType); err != nil || got != want {
			t.Fatalf("%s: got %q, %v; want %q", jobType, got, err, want)
		}
	}
	check("sign", up.URL) // nothing trusted yet: first that answers
	cfg.anisetteURL = down.URL
	rememberProvider(cfg)
	check("sign", down.URL)
	check("appids", up.URL)
	if err := os.WriteFile(filepath.Join(cfg.agentStateDir, providerFile), []byte("https://removed.example"), 0o600); err != nil {
		t.Fatal(err)
	}
	check("sign", up.URL) // no longer configured
}

func TestRefusedIdentityIsReplacedOnlyWhenAppleRefused(t *testing.T) {
	cfg := config{agentStateDir: t.TempDir()}
	identity := filepath.Join(cfg.agentStateDir, "state", "ani_state_abc")
	certificate := filepath.Join(cfg.agentStateDir, "state", "team", "key")
	for _, path := range []string{identity, certificate} {
		if err := os.MkdirAll(filepath.Dir(path), 0o700); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(path, []byte("x"), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	exists := func(path string) bool { _, err := os.Stat(path); return err == nil }

	noteIdentityRefused(cfg, "Auth error -22406: wrong password")
	if err := replaceRefusedIdentity(cfg); err != nil || !exists(identity) {
		t.Fatalf("identity dropped for an unrelated error: %v", err)
	}
	noteIdentityRefused(cfg, "Auth error -29004: possible environment mismatch")
	if !exists(identity) {
		t.Fatal("identity dropped before a person reconnected")
	}
	if err := replaceRefusedIdentity(cfg); err != nil || exists(identity) || !exists(certificate) {
		t.Fatalf("identity kept or certificate lost: %v", err)
	}
	if exists(filepath.Join(cfg.agentStateDir, identityRefusedFile)) {
		t.Fatal("the next sign-in would discard the new identity")
	}
}
