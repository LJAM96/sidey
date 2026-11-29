package api

import (
	"context"
	"net"
	"net/http"
	"strings"
	"sync"
	"time"

	"github.com/google/uuid"
	"sidey/internal/auth"
)

// clientIP is used for rate limits. Behind a proxy the limit is shared by
// its clients. Enrollment authority comes from the pairing code.
func clientIP(r *http.Request) net.IP {
	host, _, err := net.SplitHostPort(r.RemoteAddr)
	if err != nil {
		host = r.RemoteAddr
	}
	host = strings.Trim(host, "[]")
	if i := strings.IndexByte(host, '%'); i >= 0 {
		host = host[:i]
	}
	return net.ParseIP(host)
}

// ipLimiter is a fixed-window per-IP rate limiter for the public enroll
// endpoint: max events per window per source IP, lazily evicted.
type ipLimiter struct {
	mu     sync.Mutex
	max    int
	window time.Duration
	hits   map[string][]time.Time
}

func newIPLimiter(max int, window time.Duration) *ipLimiter {
	return &ipLimiter{max: max, window: window, hits: make(map[string][]time.Time)}
}

// allow reports whether ip may proceed, recording the attempt.
func (l *ipLimiter) allow(ip string) bool {
	now := time.Now()
	l.mu.Lock()
	defer l.mu.Unlock()
	cutoff := now.Add(-l.window)
	kept := l.hits[ip][:0]
	for _, t := range l.hits[ip] {
		if t.After(cutoff) {
			kept = append(kept, t)
		}
	}
	if len(kept) >= l.max {
		l.hits[ip] = kept
		return false
	}
	l.hits[ip] = append(kept, now)
	// Opportunistic eviction so idle IPs do not accumulate.
	if len(l.hits) > 4096 {
		for k, v := range l.hits {
			if len(v) == 0 || v[len(v)-1].Before(cutoff) {
				delete(l.hits, k)
			}
		}
	}
	return true
}

// serverIdentityRow reads the single stable identity row.
func (s *Server) serverIdentityRow(ctx context.Context) (uuid.UUID, string, error) {
	var (
		id   uuid.UUID
		name string
	)
	if err := s.pool.QueryRow(ctx,
		`SELECT id, name FROM server_identity LIMIT 1`).Scan(&id, &name); err != nil {
		return uuid.Nil, "", err
	}
	return id, name, nil
}

// handleServerIdentity is public and unauthenticated: companions need the
// stable ID before they hold any credential (that is the point).
func (s *Server) handleServerIdentity(w http.ResponseWriter, r *http.Request) {
	id, name, err := s.serverIdentityRow(r.Context())
	if err != nil {
		s.writeError(w, http.StatusInternalServerError, "identity unavailable")
		return
	}
	w.Header().Set("Cache-Control", "no-store")
	writeJSON(w, http.StatusOK, map[string]any{
		"id": id.String(), "name": name, "version": 1,
	})
}

// mintDeviceTokenRow mints a scoped device token using the same scheme as
// dashboard issuance (bcrypt hash behind a sha256 key id). The plaintext
// secret is returned for single delivery to the caller and never logged.
func (s *Server) mintDeviceTokenRow(ctx context.Context, name string, scopes []string, deviceID *uuid.UUID, expires *time.Time) (id uuid.UUID, secret string, created string, err error) {
	secret, err = auth.GenerateSecret()
	if err != nil {
		return uuid.Nil, "", "", err
	}
	hash, err := auth.HashSecret(secret)
	if err != nil {
		return uuid.Nil, "", "", err
	}
	var ts time.Time
	if err := s.pool.QueryRow(ctx, `
		INSERT INTO device_api_tokens (name, key_id, token_hash, scopes, device_id, expires_at)
		VALUES ($1, $2, $3, $4, $5, $6)
		RETURNING id, created_at`,
		name, auth.KeyID(secret), hash, scopes, deviceID, expires).
		Scan(&id, &ts); err != nil {
		return uuid.Nil, "", "", err
	}
	return id, secret, ts.UTC().Format(time.RFC3339), nil
}
