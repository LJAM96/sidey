package api

import (
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/google/uuid"
)

func TestDashboardRequiresExplicitSignIn(t *testing.T) {
	request := httptest.NewRequest(http.MethodGet, "/", nil)
	page := httptest.NewRecorder()
	server.Handler().ServeHTTP(page, request)
	if cookie := page.Header().Get("Set-Cookie"); cookie != "" {
		t.Fatal("unauthenticated page request issued a session")
	}

	login := httptest.NewRequest(http.MethodPost, "/api/v1/dashboard/session", nil)
	login.Header.Set("Authorization", "Bearer "+adminKey)
	response := httptest.NewRecorder()
	server.Handler().ServeHTTP(response, login)
	cookies := response.Result().Cookies()
	if response.Code != http.StatusNoContent || len(cookies) != 1 {
		t.Fatalf("login failed: %d", response.Code)
	}
	cookie := cookies[0]
	if cookie.Value == adminKey || !cookie.Secure || !cookie.HttpOnly || cookie.SameSite != http.SameSiteStrictMode {
		t.Fatal("dashboard session cookie does not protect the administrator key")
	}
	request.AddCookie(cookie)
	if !server.checkAdmin(request) {
		t.Fatal("signed session did not authorize the dashboard")
	}

	forged := httptest.NewRequest(http.MethodGet, "/", nil)
	forged.AddCookie(&http.Cookie{Name: cookie.Name, Value: cookie.Value + "a"})
	forged.AddCookie(&http.Cookie{Name: "sidey_session", Value: adminKey})
	if server.checkAdmin(forged) {
		t.Fatal("invalid or retired session authorized the dashboard")
	}
}

func TestTailscaleDashboardSignIn(t *testing.T) {
	const login = "luke@example.com"
	const origin = "https://sidey.example:8443"
	standard := NewServer(nil, nil, nil, nil, nil, adminKey)
	trusted := standard.TailscaleHandler(login)
	post := func(handler http.Handler, user, requestOrigin string, duplicate bool) *httptest.ResponseRecorder {
		t.Helper()
		req := httptest.NewRequest(http.MethodPost, origin+"/api/v1/dashboard/session", nil)
		req.Host = "localhost"
		req.Header.Set("X-Forwarded-Host", "sidey.example:8443")
		req.Header.Set("X-Forwarded-Proto", "https")
		req.Header.Set("Tailscale-User-Login", user)
		if duplicate {
			req.Header.Add("Tailscale-User-Login", "other@example.com")
		}
		req.Header.Set("Origin", requestOrigin)
		res := httptest.NewRecorder()
		handler.ServeHTTP(res, req)
		return res
	}
	for _, tc := range []struct {
		name      string
		handler   http.Handler
		user      string
		origin    string
		duplicate bool
	}{
		{"ordinary listener", standard.Handler(), login, origin, false},
		{"other user", trusted, "other@example.com", origin, false},
		{"missing identity", trusted, "", origin, false},
		{"duplicate identity", trusted, login, origin, true},
		{"cross origin", trusted, login, "https://other.example", false},
		{"missing origin", trusted, login, "", false},
	} {
		res := post(tc.handler, tc.user, tc.origin, tc.duplicate)
		if res.Code != http.StatusUnauthorized || len(res.Result().Cookies()) != 0 {
			t.Errorf("%s issued a session: %d", tc.name, res.Code)
		}
	}

	res := post(trusted, login, origin, false)
	cookies := res.Result().Cookies()
	if res.Code != http.StatusNoContent || len(cookies) != 1 {
		t.Fatalf("Tailscale sign-in: %d %s", res.Code, res.Body)
	}
	admin := standard.admin(func(w http.ResponseWriter, _ *http.Request) { w.WriteHeader(http.StatusNoContent) })
	for _, tc := range []struct {
		handler http.Handler
		user    string
		want    int
	}{
		{trusted, login, http.StatusOK},
		{trusted, "other@example.com", http.StatusUnauthorized},
		{standard.Handler(), login, http.StatusUnauthorized},
	} {
		req := httptest.NewRequest(http.MethodGet, origin+"/api/v1/config", nil)
		req.Host = "localhost"
		req.Header.Set("X-Forwarded-Host", "sidey.example:8443")
		req.Header.Set("X-Forwarded-Proto", "https")
		req.Header.Set("Tailscale-User-Login", tc.user)
		req.AddCookie(cookies[0])
		config := httptest.NewRecorder()
		tc.handler.ServeHTTP(config, req)
		if config.Code != http.StatusOK {
			t.Fatalf("config: %d", config.Code)
		}
		// Config reports whether that listener and user may use the session.
		signedIn := strings.Contains(config.Body.String(), `"signed_in":true`)
		if signedIn != (tc.want == http.StatusOK) {
			t.Errorf("unexpected session on %q: %s", tc.user, config.Body)
		}
	}
	req := httptest.NewRequest(http.MethodGet, origin+"/", nil)
	req.Header.Set("Tailscale-User-Login", login)
	req.AddCookie(cookies[0])
	res = httptest.NewRecorder()
	admin.ServeHTTP(res, req)
	if res.Code != http.StatusUnauthorized {
		t.Fatal("Tailscale session worked without a trusted listener")
	}
}

func TestSigningPromptCanBeAnsweredOnce(t *testing.T) {
	root := t.TempDir()
	t.Setenv("SIDEY_SIGNING_PROMPT_DIR", root)
	job, id := uuid.NewString(), uuid.NewString()
	dir := filepath.Join(root, job, id)
	if err := os.MkdirAll(dir, 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(dir, "prompt.json"), []byte(`{"method":"sms"}`), 0o600); err != nil {
		t.Fatal(err)
	}
	submit := func(jobID string) int {
		request := httptest.NewRequest(http.MethodPost, "/", strings.NewReader(
			`{"job_id":"`+jobID+`","prompt_id":"`+id+`","two_factor_code":"123456"}`))
		response := httptest.NewRecorder()
		server.handleSubmit2FACode(response, request)
		return response.Code
	}
	if code := submit(uuid.NewString()); code != http.StatusConflict {
		t.Fatalf("response crossed job scope: %d", code)
	}
	if code := submit(job); code != http.StatusNoContent {
		t.Fatalf("first response failed: %d", code)
	}
	if code := submit(job); code != http.StatusConflict {
		t.Fatalf("second response was accepted: %d", code)
	}
}
