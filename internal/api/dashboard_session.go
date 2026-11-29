package api

import (
	"crypto/hmac"
	"crypto/sha256"
	"encoding/hex"
	"net/http"
	"strconv"
	"strings"
	"time"

	"sidey/internal/auth"
)

const dashboardSessionCookie = "__Host-sidey-session"
const dashboardSessionLifetime = 8 * time.Hour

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
	if !ok || s.adminKey == "" || !auth.ConstantTimeEqual(key, s.adminKey) {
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
	writeDashboardCookie(w, payload+"."+s.sessionSignature(payload), int(dashboardSessionLifetime.Seconds()))
	w.WriteHeader(http.StatusNoContent)
}

func (s *Server) handleDashboardLogout(w http.ResponseWriter, _ *http.Request) {
	writeDashboardCookie(w, "", -1)
	w.WriteHeader(http.StatusNoContent)
}
