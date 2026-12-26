package api

import (
	"context"
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"net/url"
	"os"
	"path/filepath"
	"regexp"
	"strings"
	"sync"
	"time"

	"sidey/internal/audit"
)

// "Connect GitHub" signs in to a GitHub App the operator registered, using
// GitHub's device flow: Sidey shows a short code, the operator enters it on
// github.com, and Sidey asks GitHub for the result. GitHub never has to reach
// Sidey, and the flow needs only the app's public client ID, not a secret.

const githubDevicePage = "https://github.com/login/device"

// Renew a little early so that a download does not outlive its token.
const githubRenewBefore = 10 * time.Minute

var githubClientIDPattern = regexp.MustCompile(`^[A-Za-z0-9._-]{10,64}$`)

// githubCredentialMu covers every change to the saved credential. A refresh
// token works once, so two renewals at the same time would lose the sign-in.
var githubCredentialMu sync.Mutex

// githubSignIn is the sign-in waiting for approval; a new one replaces it.
var githubSignIn struct {
	sync.Mutex
	clientID, deviceCode string
	interval             time.Duration
	nextPoll, expires    time.Time
}

func githubAppPath() string {
	return filepath.Join(filepath.Dir(githubTokenPath()), "github-app.json")
}

func loadGitHubClientID() string {
	var app struct {
		ClientID string `json:"client_id"`
	}
	if data, err := os.ReadFile(githubAppPath()); err == nil {
		_ = json.Unmarshal(data, &app)
	}
	return app.ClientID
}

func saveGitHubCredential(c githubCredential) error {
	data, err := json.Marshal(c)
	if err != nil {
		return err
	}
	return writePrivateFile(githubTokenPath(), data)
}

// githubStatus is what the dashboard may know. It never includes a token.
func githubStatus(c githubCredential) map[string]any {
	status := map[string]any{
		"configured": c.Token != "", "login": c.Login, "app": c.ClientID != "",
		"reconnect": c.Token == "" && c.ClientID != "", "client_id": loadGitHubClientID(),
	}
	if c.RefreshToken == "" { // otherwise Sidey renews it
		status["expires_at"] = c.ExpiresAt
	}
	return status
}

type githubGrant struct {
	AccessToken  string `json:"access_token"`
	ExpiresIn    int    `json:"expires_in"`
	RefreshToken string `json:"refresh_token"`
	Interval     int    `json:"interval"`
	Error        string `json:"error"`
}

func (g githubGrant) apply(c *githubCredential) {
	c.Token, c.RefreshToken, c.ExpiresAt = g.AccessToken, g.RefreshToken, ""
	if g.ExpiresIn > 0 {
		c.ExpiresAt = time.Now().Add(time.Duration(g.ExpiresIn) * time.Second).UTC().Format(time.RFC3339)
	}
}

// githubLogin posts to GitHub's sign-in endpoints. The work is not cancelled
// with the request that started it: GitHub hands out each token only once.
func githubLogin(ctx context.Context, path string, form url.Values, into any) error {
	ctx, cancel := context.WithTimeout(context.WithoutCancel(ctx), 15*time.Second)
	defer cancel()
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, "https://github.com/login/"+path, strings.NewReader(form.Encode()))
	if err != nil {
		return err
	}
	req.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	req.Header.Set("Accept", "application/json")
	req.Header.Set("User-Agent", "Sidey-ControlPlane/1.0")
	client := &http.Client{CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse }}
	res, err := client.Do(req)
	if err != nil {
		return errors.New("could not reach GitHub")
	}
	defer res.Body.Close()
	if json.NewDecoder(io.LimitReader(res.Body, 1<<20)).Decode(into) != nil {
		return errors.New("GitHub sent an unexpected answer")
	}
	return nil
}

// githubToken returns the token for reading GitHub, renewing it when needed.
func (s *Server) githubToken(ctx context.Context) string {
	githubCredentialMu.Lock()
	defer githubCredentialMu.Unlock()
	c := loadGitHubCredential()
	expires, err := time.Parse(time.RFC3339, c.ExpiresAt)
	if c.RefreshToken == "" || (err == nil && time.Until(expires) > githubRenewBefore) {
		return c.Token
	}
	var grant githubGrant
	err = githubLogin(ctx, "oauth/access_token", url.Values{
		"client_id": {c.ClientID}, "grant_type": {"refresh_token"}, "refresh_token": {c.RefreshToken},
	}, &grant)
	switch {
	case err == nil && grant.AccessToken != "":
		grant.apply(&c)
	case err == nil && grant.Error == "bad_refresh_token":
		s.logger.Warn("GitHub sign-in ended; connect GitHub again")
		c.Token, c.RefreshToken, c.ExpiresAt = "", "", ""
	default:
		s.logger.Warn("could not renew the GitHub sign-in; will retry", "error", err, "github_error", grant.Error)
		if time.Now().Before(expires) {
			return c.Token
		}
		return ""
	}
	if err := saveGitHubCredential(c); err != nil {
		s.logger.Error("could not save the renewed GitHub sign-in", "error", err)
	}
	return c.Token
}

func githubSignInError(code string) string {
	switch code {
	case "device_flow_disabled":
		return "turn on Enable Device Flow in your GitHub App's settings, then try again"
	case "incorrect_client_credentials", "Not Found":
		return "GitHub does not know this client ID; copy the Client ID from your GitHub App's settings, not the App ID"
	case "access_denied":
		return "the request was declined on GitHub"
	case "expired_token", "incorrect_device_code", "bad_verification_code":
		return "the code expired; connect again for a new one"
	}
	return "GitHub refused the sign-in; try again"
}

func (s *Server) handleGitHubConnect(w http.ResponseWriter, r *http.Request) {
	var req struct {
		ClientID string `json:"client_id"`
	}
	if err := decodeJSON(r, &req); err != nil {
		s.writeError(w, http.StatusBadRequest, "invalid request")
		return
	}
	clientID := strings.TrimSpace(req.ClientID)
	if clientID == "" {
		clientID = loadGitHubClientID()
	}
	if !githubClientIDPattern.MatchString(clientID) {
		s.writeError(w, http.StatusBadRequest, "enter the Client ID from your GitHub App's settings")
		return
	}
	var code struct {
		DeviceCode string `json:"device_code"`
		UserCode   string `json:"user_code"`
		ExpiresIn  int    `json:"expires_in"`
		Interval   int    `json:"interval"`
		Error      string `json:"error"`
	}
	if err := githubLogin(r.Context(), "device/code", url.Values{"client_id": {clientID}}, &code); err != nil {
		s.writeError(w, http.StatusBadGateway, err.Error())
		return
	}
	if code.DeviceCode == "" || code.UserCode == "" {
		s.writeError(w, http.StatusUnprocessableEntity, githubSignInError(code.Error))
		return
	}
	app, err := json.Marshal(map[string]string{"client_id": clientID})
	if err == nil {
		err = writePrivateFile(githubAppPath(), app)
	}
	if err != nil {
		s.logger.Error("could not save the GitHub client ID", "error", err)
		s.writeError(w, http.StatusInternalServerError, "could not save the client ID")
		return
	}
	interval := time.Duration(max(code.Interval, 5)) * time.Second
	githubSignIn.Lock()
	githubSignIn.clientID, githubSignIn.deviceCode, githubSignIn.interval = clientID, code.DeviceCode, interval
	githubSignIn.nextPoll = time.Now().Add(interval)
	githubSignIn.expires = time.Now().Add(time.Duration(code.ExpiresIn) * time.Second)
	githubSignIn.Unlock()
	writeJSON(w, http.StatusOK, map[string]any{"user_code": code.UserCode, "verification_uri": githubDevicePage, "interval": int(interval.Seconds())})
}

// handleGitHubConnectPoll asks GitHub once whether the code was approved.
func (s *Server) handleGitHubConnectPoll(w http.ResponseWriter, r *http.Request) {
	githubSignIn.Lock()
	defer githubSignIn.Unlock()
	flow := &githubSignIn
	pending := func() {
		writeJSON(w, http.StatusOK, map[string]any{"pending": true, "interval": int(flow.interval.Seconds())})
	}
	fail := func(code string) {
		flow.deviceCode = ""
		s.writeError(w, http.StatusUnprocessableEntity, githubSignInError(code))
	}
	if flow.deviceCode == "" || time.Now().After(flow.expires) {
		fail("expired_token")
		return
	}
	if time.Now().Before(flow.nextPoll) { // GitHub penalises asking too often
		pending()
		return
	}
	var grant githubGrant
	err := githubLogin(r.Context(), "oauth/access_token", url.Values{
		"client_id": {flow.clientID}, "device_code": {flow.deviceCode},
		"grant_type": {"urn:ietf:params:oauth:grant-type:device_code"},
	}, &grant)
	if grant.Error == "slow_down" {
		flow.interval = max(flow.interval+5*time.Second, time.Duration(grant.Interval)*time.Second)
	}
	flow.nextPoll = time.Now().Add(flow.interval)
	if err != nil || grant.Error == "slow_down" || grant.Error == "authorization_pending" {
		pending()
		return
	}
	if grant.AccessToken == "" {
		fail(grant.Error)
		return
	}
	flow.deviceCode = ""
	if strings.HasPrefix(grant.AccessToken, "gho_") {
		s.writeError(w, http.StatusUnprocessableEntity, "that Client ID belongs to an OAuth app; register a GitHub App instead")
		return
	}

	c := githubCredential{ClientID: flow.clientID}
	grant.apply(&c)
	client := &http.Client{Timeout: 15 * time.Second}
	ctx := context.WithoutCancel(r.Context())
	var user struct {
		Login string `json:"login"`
	}
	_, _ = githubGetJSON(ctx, client, c.Token, "/user", &user)
	c.Login = user.Login
	// Approving the app is not enough: it reads only where it is installed.
	var installs struct {
		Total *int `json:"total_count"`
	}
	_, _ = githubGetJSON(ctx, client, c.Token, "/user/installations", &installs)

	githubCredentialMu.Lock()
	err = saveGitHubCredential(c)
	githubCredentialMu.Unlock()
	if err != nil {
		s.logger.Error("could not save the GitHub sign-in", "error", err)
		s.writeError(w, http.StatusInternalServerError, "could not save the GitHub sign-in")
		return
	}
	s.audit.Record(r.Context(), "admin", "github_app.connected", audit.WithData(map[string]any{"login": c.Login}))
	clearStoreCache()
	status := githubStatus(c)
	status["needs_install"] = installs.Total != nil && *installs.Total == 0
	writeJSON(w, http.StatusOK, status)
}
