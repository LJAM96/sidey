package main

import (
	"errors"
	"log"
	"net"
	"net/http"
	"net/url"
	"regexp"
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

func availableProvider(providers []string) (string, error) {
	if len(providers) == 1 {
		return providers[0], nil
	}
	client := &http.Client{
		Timeout:       5 * time.Second,
		CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse },
	}
	for _, provider := range providers {
		resp, err := client.Get(provider + "/v3/client_info")
		if err != nil {
			continue
		}
		resp.Body.Close()
		if resp.StatusCode == http.StatusOK {
			return provider, nil
		}
	}
	return "", errors.New("anisette providers unavailable")
}

func publicSigningFailure(category, details string) (string, string) {
	details = strings.ToLower(details)
	switch {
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
