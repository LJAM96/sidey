package api

import (
	"net/url"
	"regexp"
	"strings"
)

// catalogGitHubOrigin derives an update suggestion from the catalog IPA's
// GitHub release URL, including when the link was supplied by an AltStore feed.
func catalogGitHubOrigin(downloadURL string) (repository, assetPattern string) {
	u, err := url.Parse(downloadURL)
	if err != nil || u.Scheme != "https" || u.Host != "github.com" || u.User != nil ||
		u.ForceQuery || u.RawQuery != "" || u.Fragment != "" {
		return "", ""
	}
	parts := strings.Split(strings.TrimPrefix(u.EscapedPath(), "/"), "/")
	if len(parts) != 6 || parts[2] != "releases" || parts[3] != "download" {
		return "", ""
	}
	repo := strings.ToLower(parts[0] + "/" + parts[1])
	if !githubRepoPattern.MatchString(repo) || parts[1] == "." || parts[1] == ".." {
		return "", ""
	}
	tag, tagErr := url.PathUnescape(parts[4])
	asset, assetErr := url.PathUnescape(parts[5])
	if tagErr != nil || tag == "" || tag == "." || tag == ".." || assetErr != nil ||
		strings.ContainsAny(tag, "/\\") || strings.ContainsAny(asset, "*?") ||
		!githubAssetPattern.MatchString(strings.ToLower(asset)) {
		return "", ""
	}
	return repo, catalogReleaseAssetPattern(asset, tag)
}

func catalogReleaseAssetPattern(asset, tag string) string {
	tag = strings.ToLower(tag)
	version := strings.TrimPrefix(tag, "v")
	if (version == tag && !strings.Contains(version, ".")) || !stableIPAVersion.MatchString(version) {
		return asset
	}
	// Keep the variant-specific parts of the filename. Generalize only a
	// single version component matching the selected release tag.
	stem := asset[:len(asset)-len(".ipa")]
	component := regexp.MustCompile(`(?i)(^|[^a-z0-9.])(v?` + regexp.QuoteMeta(version) + `)([^a-z0-9.]|$)`)
	matches := component.FindAllStringSubmatchIndex(stem, -1)
	if len(matches) != 1 {
		return asset
	}
	start, end := matches[0][4], matches[0][5]
	return asset[:start] + "*" + asset[end:]
}
