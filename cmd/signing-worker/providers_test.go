package main

import (
	"io"
	"net/http"
	"net/http/httptest"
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
