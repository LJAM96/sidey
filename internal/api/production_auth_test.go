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
