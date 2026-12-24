package main

import (
	"errors"
	"log"
	"net"
	"net/http"
	"net/url"
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"strings"
	"time"
)

func configuredProviders(primary, fallback string) ([]string, error) {
	var providers []string
	seen := make(map[string]bool)
	for i, raw := range append([]string{primary}, strings.Split(fallback, ",")...) {
		addr := strings.TrimRight(strings.TrimSpace(raw), "/")
		if addr == "" && i != 0 {
			continue
		}
		u, err := url.Parse(addr)
		if err != nil || u.Hostname() == "" || u.User != nil || u.RawQuery != "" || u.Fragment != "" {
			return nil, errors.New("invalid anisette provider URL")
		}
		ip := net.ParseIP(u.Hostname())
		loopback := u.Hostname() == "localhost" || (ip != nil && ip.IsLoopback())
		if u.Scheme != "https" && !(i == 0 && u.Scheme == "http" && loopback) {
			return nil, errors.New("anisette providers must use HTTPS, except a loopback primary")
		}
		if !seen[addr] {
			providers = append(providers, addr)
			seen[addr] = true
		}
	}
	if len(providers) > 4 {
		return nil, errors.New("configure at most four anisette providers")
	}
	return providers, nil
}

const providerFile = "anisette_provider"

// chooseProvider picks the anisette provider for a job. Apple sees each
// provider as a different computer and asks for a verification code the first
// time, so once one has signed in, unattended work stays with it: during an
// outage the job waits and retries instead of failing on a code nobody is there
// to enter. App ID jobs are started by a person, who can answer, so they may
// move to another provider.
func chooseProvider(cfg config, jobType string) (string, error) {
	providers := cfg.providers
	if raw, err := os.ReadFile(filepath.Join(cfg.agentStateDir, providerFile)); err == nil {
		if trusted := strings.TrimSpace(string(raw)); slices.Contains(providers, trusted) {
			if jobType != "appids" {
				return trusted, nil
			}
			providers = append([]string{trusted}, slices.DeleteFunc(slices.Clone(providers),
				func(p string) bool { return p == trusted })...)
		}
	}
	return availableProvider(providers, 15*time.Second)
}

// rememberProvider records that Apple accepted a sign-in through this job's
// provider.
func rememberProvider(cfg config) {
	path := filepath.Join(cfg.agentStateDir, providerFile)
	if err := os.WriteFile(path, []byte(cfg.anisetteURL+"\n"), 0o600); err != nil {
		log.Printf("could not record the anisette provider: %v", err)
	}
}

// availableProvider returns the first provider that answers. Public providers
// are sometimes slow without being down, so each gets a generous timeout.
func availableProvider(providers []string, timeout time.Duration) (string, error) {
	if len(providers) == 1 {
		return providers[0], nil
	}
	client := &http.Client{
		Timeout:       timeout,
		CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse },
	}
	for _, provider := range providers {
		resp, err := client.Get(provider + "/v3/client_info")
		if err != nil {
			log.Printf("anisette provider %s unavailable: %v", provider, err)
			continue
		}
		resp.Body.Close()
		if resp.StatusCode == http.StatusOK {
			return provider, nil
		}
		log.Printf("anisette provider %s unavailable: HTTP %d", provider, resp.StatusCode)
	}
	return "", errors.New("anisette providers unavailable")
}

// Apple's error for "possible environment mismatch": it no longer accepts the
// simulated Mac that Sidey signs in from. Retrying with the same one keeps
// failing; a new one works, but Apple then asks for a verification code.
const identityRefusedCode = "-29004"

const identityRefusedFile = "anisette_identity_refused"

func noteIdentityRefused(cfg config, details string) {
	if !strings.Contains(details, identityRefusedCode) {
		return
	}
	if err := os.WriteFile(filepath.Join(cfg.agentStateDir, identityRefusedFile), nil, 0o600); err != nil {
		log.Printf("could not record the refused anisette identity: %v", err)
	}
}

// replaceRefusedIdentity forgets the simulated Mac if Apple refused it, so the
// next sign-in creates a new one. Signing certificates are kept. Unattended
// jobs must not call this: nobody would be there to enter the code.
func replaceRefusedIdentity(cfg config) error {
	flag := filepath.Join(cfg.agentStateDir, identityRefusedFile)
	if _, err := os.Stat(flag); err != nil {
		return nil
	}
	states, err := filepath.Glob(filepath.Join(cfg.agentStateDir, "state", "ani_state*"))
	if err != nil {
		return err
	}
	for _, state := range states {
		if err := os.Remove(state); err != nil {
			return err
		}
	}
	log.Print("Apple refused the previous anisette identity; signing in as a new one")
	return os.Remove(flag)
}

func publicSigningFailure(category, details string) (string, string) {
	details = strings.ToLower(details)
	switch {
	case strings.Contains(details, identityRefusedCode):
		return "auth", "Apple no longer accepts the simulated Mac that Sidey signs in from (error -29004). In Settings, connect the account again; Apple will send a new code."
	case category == "apple_unavailable",
		strings.Contains(details, "grand") && (strings.Contains(details, "503") || strings.Contains(details, "429")):
		return "apple_unavailable", "Apple sign-in is temporarily unavailable. Sidey will retry with backoff."
	case category == "anisette", category == "other" && strings.Contains(details, "anisette"):
		return "network", "Could not obtain Apple sign-in metadata. Check the configured anisette provider."
	case category == "auth":
		return category, "Apple sign-in requires attention. Check the account and respond to the verification prompt on the next attempt."
	case category == "certificate":
		return category, "Apple certificate setup failed. Check the selected team and its certificates."
	case category == "provisioning":
		return category, "Apple could not issue a provisioning profile. Check device registration, signing team, and App ID capacity."
	case category == "entitlement":
		return category, "The app requires entitlements that could not be provisioned for this team."
	case category == "codesign":
		return category, "Could not sign this IPA. Check its app bundle and embedded extensions."
	case category == "timeout" || category == "network":
		return category, "The signing operation could not complete. Check the worker and network connectivity."
	default:
		return "other", "The signing tool failed before it could return a result."
	}
}

var (
	emailPattern = regexp.MustCompile(`[^\s"'<>]+@[^\s"'<>]+`)
	tokenPattern = regexp.MustCompile(`[A-Za-z0-9+/=_-]{24,}`)
	codePattern  = regexp.MustCompile(`\b\d{6}\b`)
	phonePattern = regexp.MustCompile(`\+?\d[\d ()-]{7,}\d`)
)

// redactFailure keeps enough of a tool error to diagnose it from the worker
// log while dropping account names, tokens, phone numbers and 2FA codes.
func redactFailure(details string) string {
	details = strings.Join(strings.Fields(details), " ")
	details = emailPattern.ReplaceAllString(details, "[account]")
	details = tokenPattern.ReplaceAllString(details, "[redacted]")
	details = phonePattern.ReplaceAllString(details, "[number]")
	details = codePattern.ReplaceAllString(details, "[code]")
	if runes := []rune(details); len(runes) > 1200 {
		details = string(runes[:1200]) + "…"
	}
	return details
}

// clientProfile resolves the configured Apple client identity. Profiles that
// Apple has since started rejecting map to the current one, so a stale .env
// does not leave sign-in broken after an upgrade. Empty means invalid.
func clientProfile(configured string) string {
	switch configured {
	case "", "current":
		return "current"
	case "iloader-2.4.2", "october":
		log.Printf("anisette client profile %q is retired; using current", configured)
		return "current"
	case "provider", "custom":
		return configured
	default:
		return ""
	}
}
