package api

import (
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"
)

const testClientID = "Iv23liTestClientID00"

// fakeGitHubLogin answers GitHub's sign-in endpoints from a queue.
func fakeGitHubLogin(t *testing.T, installs int, answers ...any) *[]url.Values {
	t.Helper()
	t.Setenv("SIDEY_GITHUB_TOKEN_FILE", filepath.Join(t.TempDir(), "token.json"))
	calls := &[]url.Values{}
	var mu sync.Mutex
	original := http.DefaultTransport
	http.DefaultTransport = roundTripFunc(func(req *http.Request) (*http.Response, error) {
		if strings.HasPrefix(req.URL.Host, "127.0.0.1") {
			return original.RoundTrip(req)
		}
		mu.Lock()
		defer mu.Unlock()
		var body any
		switch req.URL.Host + req.URL.Path {
		case "github.com/login/device/code", "github.com/login/oauth/access_token":
			raw, _ := io.ReadAll(req.Body)
			form, _ := url.ParseQuery(string(raw))
			*calls = append(*calls, form)
			if len(answers) == 0 {
				t.Errorf("unexpected call %s %v", req.URL, form)
				return nil, errors.New("unexpected")
			}
			body, answers = answers[0], answers[1:]
			if err, ok := body.(error); ok {
				return nil, err
			}
		case "api.github.com/user":
			body = map[string]string{"login": "me"}
		case "api.github.com/user/installations":
			body = map[string]int{"total_count": installs}
		default:
			t.Errorf("unexpected request to %s", req.URL)
		}
		data, _ := json.Marshal(body)
		return &http.Response{StatusCode: 200, Header: http.Header{}, Body: io.NopCloser(strings.NewReader(string(data))), Request: req}, nil
	})
	t.Cleanup(func() {
		http.DefaultTransport = original
		githubSignIn.Lock()
		githubSignIn.deviceCode = ""
		githubSignIn.Unlock()
		if len(answers) != 0 {
			t.Errorf("%d answers unused", len(answers))
		}
	})
	return calls
}

func allowPoll() {
	githubSignIn.Lock()
	githubSignIn.nextPoll = time.Time{}
	githubSignIn.Unlock()
}

type m = map[string]any

var testDeviceCode = m{"device_code": "device-secret", "user_code": "WDJB-MJHT", "expires_in": 900, "interval": 5}

func TestConnectGitHub(t *testing.T) {
	calls := fakeGitHubLogin(t, 0, testDeviceCode, m{"error": "authorization_pending"}, m{"error": "slow_down", "interval": 12},
		m{"access_token": "ghu_access", "refresh_token": "ghr_refresh", "expires_in": 28800})
	const connect, poll = "/api/v1/admin/github-app/connect", "/api/v1/admin/github-app/poll"
	for _, path := range []string{connect, poll} {
		if res, _ := doJSON(t, "POST", path, "", m{}); res.StatusCode != http.StatusUnauthorized {
			t.Fatalf("%s without a login: %d", path, res.StatusCode)
		}
	}
	if res, _ := doJSON(t, "POST", connect, adminKey, m{}); res.StatusCode != http.StatusBadRequest {
		t.Fatalf("connect without a client ID: %d", res.StatusCode)
	}
	res, body := doJSON(t, "POST", connect, adminKey, m{"client_id": testClientID})
	if res.StatusCode != 200 || body["user_code"] != "WDJB-MJHT" || strings.Contains(fmt.Sprint(body), "device-secret") {
		t.Fatalf("connect: %d %v", res.StatusCode, body)
	}
	// Too early: must not reach GitHub.
	if _, body = doJSON(t, "POST", poll, adminKey, m{}); body["pending"] != true || len(*calls) != 1 {
		t.Fatalf("early poll: %v, %d calls", body, len(*calls))
	}
	for _, interval := range []float64{5, 12} {
		allowPoll()
		if _, body = doJSON(t, "POST", poll, adminKey, m{}); body["pending"] != true || body["interval"] != interval {
			t.Fatalf("poll: %v", body)
		}
	}
	allowPoll()
	res, body = doJSON(t, "POST", poll, adminKey, m{})
	if res.StatusCode != 200 || body["login"] != "me" || body["needs_install"] != true || strings.Contains(fmt.Sprint(body), "ghu_") {
		t.Fatalf("approved: %d %v", res.StatusCode, body)
	}
	_, body = doJSON(t, "GET", "/api/v1/admin/github-token", adminKey, nil)
	if text := fmt.Sprint(body); body["configured"] != true || body["client_id"] != testClientID || strings.Contains(text, "ghu_") || strings.Contains(text, "ghr_") {
		t.Fatalf("status: %v", body)
	}
	if info, err := os.Stat(githubTokenPath()); err != nil || info.Mode().Perm() != 0o600 {
		t.Fatalf("token file: %v %v", info, err)
	}
	if got := server.githubToken(t.Context()); got != "ghu_access" {
		t.Fatalf("token %q", got)
	}
	// Disconnecting keeps the client ID for next time.
	_, body = doJSON(t, "DELETE", "/api/v1/admin/github-token", adminKey, nil)
	if body["configured"] != false || body["client_id"] != testClientID || server.githubToken(t.Context()) != "" {
		t.Fatalf("disconnect: %v", body)
	}
}

func TestConnectGitHubRefusals(t *testing.T) {
	for want, answer := range map[string]m{
		"declined":           {"error": "access_denied"},
		"expired":            {"error": "expired_token"},
		"OAuth app":          {"access_token": "gho_wrong"},
		"Enable Device Flow": {"error": "device_flow_disabled"},
	} {
		t.Run(want, func(t *testing.T) {
			fakeGitHubLogin(t, 1, testDeviceCode, answer)
			doJSON(t, "POST", "/api/v1/admin/github-app/connect", adminKey, m{"client_id": testClientID})
			allowPoll()
			res, body := doJSON(t, "POST", "/api/v1/admin/github-app/poll", adminKey, m{})
			if res.StatusCode != http.StatusUnprocessableEntity || !strings.Contains(fmt.Sprint(body["error"]), want) {
				t.Fatalf("%d %v", res.StatusCode, body)
			}
			if loadGitHubCredential().Token != "" {
				t.Fatal("credential saved")
			}
		})
	}
}

func saveTestSignIn(t *testing.T, expiresIn time.Duration) {
	t.Helper()
	if err := saveGitHubCredential(githubCredential{Token: "ghu_old", Login: "me", ClientID: testClientID, RefreshToken: "ghr_old",
		ExpiresAt: time.Now().Add(expiresIn).UTC().Format(time.RFC3339)}); err != nil {
		t.Fatal(err)
	}
}

func TestGitHubSignInRenewsOnce(t *testing.T) {
	calls := fakeGitHubLogin(t, 1, m{"access_token": "ghu_new", "refresh_token": "ghr_new", "expires_in": 28800})
	saveTestSignIn(t, time.Minute)
	var wg sync.WaitGroup
	for range 8 {
		wg.Add(1)
		go func() {
			defer wg.Done()
			if got := server.githubToken(t.Context()); got != "ghu_new" {
				t.Errorf("token %q", got)
			}
		}()
	}
	wg.Wait()
	if c := loadGitHubCredential(); c.RefreshToken != "ghr_new" || c.Login != "me" || len(*calls) != 1 || (*calls)[0].Get("refresh_token") != "ghr_old" {
		t.Fatalf("saved %+v after %d calls", c, len(*calls))
	}
}

func TestGitHubSignInRenewalFailures(t *testing.T) {
	fakeGitHubLogin(t, 1, errors.New("offline"), errors.New("offline"), m{"error": "bad_refresh_token"})
	saveTestSignIn(t, time.Minute)
	if got := server.githubToken(t.Context()); got != "ghu_old" {
		t.Fatalf("a token that still works was dropped: %q", got)
	}
	saveTestSignIn(t, -time.Minute)
	if got := server.githubToken(t.Context()); got != "" || loadGitHubCredential().RefreshToken != "ghr_old" {
		t.Fatalf("offline: %q, sign-in must be kept for a retry", got)
	}
	if got := server.githubToken(t.Context()); got != "" {
		t.Fatalf("ended sign-in returned %q", got)
	}
	if status := githubStatus(loadGitHubCredential()); status["reconnect"] != true || status["configured"] != false {
		t.Fatalf("status %v", status)
	}
}
