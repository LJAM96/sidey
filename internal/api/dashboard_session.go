package api

import (
	"context"
	"crypto/hmac"
	"crypto/sha256"
	"encoding/base64"
	"encoding/hex"
	"net/http"
	"net/url"
	"strconv"
	"strings"
	"time"

	"sidey/internal/auth"
)

const dashboardSessionCookie = "__Host-sidey-session"
const dashboardSessionLifetime = 8 * time.Hour
const tailscaleSessionPrefix = "tailnet:"

type tailscaleDashboardKey struct{}

// TailscaleHandler is for a private Unix socket reachable by Tailscale Serve.
// Serve strips client-supplied identity headers before adding its own.
func (s *Server) TailscaleHandler(login string) http.Handler {
	handler := s.Handler()
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		hosts := r.Header.Values("X-Forwarded-Host")
		protos := r.Header.Values("X-Forwarded-Proto")
		if len(hosts) == 1 && hosts[0] != "" && len(protos) == 1 && protos[0] == "https" {
			ctx := r.Context()
			values := r.Header.Values("Tailscale-User-Login")
			if login != "" && len(values) == 1 && values[0] == login {
				ctx = context.WithValue(ctx, tailscaleDashboardKey{}, login)
			}
			r = r.WithContext(ctx)
			// Serve's Unix backend uses localhost as Host and forwards the
			// original HTTPS authority separately.
			r.Host = hosts[0]
		}
		handler.ServeHTTP(w, r)
	})
}

func tailscaleDashboardLogin(r *http.Request) string {
	login, _ := r.Context().Value(tailscaleDashboardKey{}).(string)
	return login
}

func sameHTTPSOrigin(r *http.Request) bool {
	origin, err := url.Parse(r.Header.Get("Origin"))
	return err == nil && origin.Scheme == "https" && origin.User == nil &&
		origin.Path == "" && origin.RawQuery == "" && origin.Fragment == "" &&
		strings.EqualFold(origin.Host, r.Host)
}

func (s *Server) sessionSignature(payload string) string {
	mac := hmac.New(sha256.New, []byte(s.adminKey))
	mac.Write([]byte("sidey dashboard session v1\x00"))
	mac.Write([]byte(payload))
	return hex.EncodeToString(mac.Sum(nil))
}

func (s *Server) validDashboardSession(r *http.Request) bool {
	if s.adminKey == "" {
		return false
	}
	cookie, err := r.Cookie(dashboardSessionCookie)
	if err != nil {
		return false
	}
	payload, signature, ok := strings.Cut(cookie.Value, ".")
	if !ok || !auth.ConstantTimeEqual(signature, s.sessionSignature(payload)) {
		return false
	}
	if value, tailscale := strings.CutPrefix(payload, tailscaleSessionPrefix); tailscale {
		identity, rest, ok := strings.Cut(value, ":")
		login := tailscaleDashboardLogin(r)
		if !ok || login == "" || identity != base64.RawURLEncoding.EncodeToString([]byte(login)) {
			return false
		}
		payload = rest
	}
	expiry, _, _ := strings.Cut(payload, "-")
	unix, err := strconv.ParseInt(expiry, 10, 64)
	return err == nil && time.Now().Before(time.Unix(unix, 0))
}

func writeDashboardCookie(w http.ResponseWriter, value string, maxAge int) {
	http.SetCookie(w, &http.Cookie{
		Name: dashboardSessionCookie, Value: value, Path: "/", MaxAge: maxAge,
		Secure: true, HttpOnly: true, SameSite: http.SameSiteStrictMode,
	})
}

func (s *Server) handleDashboardLogin(w http.ResponseWriter, r *http.Request) {
	w.Header().Set("Cache-Control", "no-store")
	key, ok := bearerToken(r)
	tailscaleLogin := tailscaleDashboardLogin(r)
	usingTailscale := r.Header.Get("Authorization") == "" && tailscaleLogin != "" && sameHTTPSOrigin(r)
	if s.adminKey == "" || (!usingTailscale && (!ok || !auth.ConstantTimeEqual(key, s.adminKey))) {
		if !s.loginLimit.allow(clientIP(r).String()) {
			s.writeError(w, http.StatusTooManyRequests, "too many sign-in attempts")
			return
		}
		s.writeError(w, http.StatusUnauthorized, "invalid administrator key")
		return
	}
	nonce, err := auth.GenerateSecret()
	if err != nil {
		s.writeError(w, http.StatusInternalServerError, "could not start session")
		return
	}
	payload := strconv.FormatInt(time.Now().Add(dashboardSessionLifetime).Unix(), 10) + "-" + nonce
	if usingTailscale {
		payload = tailscaleSessionPrefix + base64.RawURLEncoding.EncodeToString([]byte(tailscaleLogin)) + ":" + payload
	}
	writeDashboardCookie(w, payload+"."+s.sessionSignature(payload), int(dashboardSessionLifetime.Seconds()))
	w.WriteHeader(http.StatusNoContent)
}

func (s *Server) handleDashboardLogout(w http.ResponseWriter, _ *http.Request) {
	writeDashboardCookie(w, "", -1)
	w.WriteHeader(http.StatusNoContent)
}
