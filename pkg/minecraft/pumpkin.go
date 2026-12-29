package minecraft

import (
	"context"
	"errors"
	"fmt"
	"net/url"
	"strings"
	"sync"
	"time"

	"github.com/discohaus/discopanel/pkg/indexers"
)

// Official GitHub Releases API endpoints for Pumpkin-MC/Pumpkin
var (
	PumpkinReleasesAPIURL     = "https://api.github.com/repos/Pumpkin-MC/Pumpkin/releases?per_page=30"
	PumpkinReleaseByTagAPIURL = "https://api.github.com/repos/Pumpkin-MC/Pumpkin/releases/tags/%s"
)

const (
	pumpkinCacheDuration = time.Hour
	pumpkinRefetchFloor  = time.Minute
	pumpkinFetchTimeout  = 30 * time.Second
	pumpkinUserAgent     = "DiscoPanel-PumpkinCatalog/1.0"
)

// Shared HTTP client with ETag (If-None-Match) caching, singleflight, and rate-limit backoff.
var pumpkinHTTP = indexers.NewHTTPClient("github-pumpkin", pumpkinUserAgent, nil)

// Single GitHub release asset for Pumpkin
type PumpkinAsset struct {
	Name               string `json:"name"`
	BrowserDownloadURL string `json:"browser_download_url"`
}

// Single GitHub release from Pumpkin-MC/Pumpkin
type PumpkinRelease struct {
	TagName     string         `json:"tag_name"`
	Name        string         `json:"name"`
	Prerelease  bool           `json:"prerelease"`
	Draft       bool           `json:"draft"`
	PublishedAt time.Time      `json:"published_at"`
	HTMLURL     string         `json:"html_url"`
	Assets      []PumpkinAsset `json:"assets"`
}

// Resolved Pumpkin binary download details
type PumpkinDownload struct {
	TagName      string
	AssetName    string
	DownloadURL  string
	ChecksumsURL string
	Prerelease   bool
	Rolling      bool
}

type pumpkinReleaseCache struct {
	mu            sync.RWMutex
	releases      []PumpkinRelease
	byTag         map[string]PumpkinRelease
	lastFetchTime time.Time
	lastAttempt   time.Time
}

var pumpkinCache = &pumpkinReleaseCache{
	byTag: map[string]PumpkinRelease{},
}

// Resets the in-memory Pumpkin release cache and HTTP ETag state (used by tests)
func resetPumpkinCache() {
	pumpkinCache.mu.Lock()
	pumpkinCache.releases = nil
	pumpkinCache.byTag = map[string]PumpkinRelease{}
	pumpkinCache.lastFetchTime = time.Time{}
	pumpkinCache.lastAttempt = time.Time{}
	pumpkinCache.mu.Unlock()
	pumpkinHTTP = indexers.NewHTTPClient("github-pumpkin", pumpkinUserAgent, nil)
}

// IsPumpkinRollingTag reports whether version targets a moving tag whose asset changes over time.
func IsPumpkinRollingTag(version string) bool {
	switch strings.ToLower(strings.TrimSpace(version)) {
	case "", "latest", "nightly", "canary", "dev", "edge":
		return true
	default:
		return false
	}
}

// Fetches Pumpkin GitHub releases with hourly caching, ETag revalidation, and stale fallback
func FetchPumpkinReleases(ctx context.Context) ([]PumpkinRelease, error) {
	pumpkinCache.mu.RLock()
	stale := pumpkinCache.releases
	fresh := stale != nil && time.Since(pumpkinCache.lastFetchTime) < pumpkinCacheDuration
	attempted := time.Since(pumpkinCache.lastAttempt) < pumpkinRefetchFloor
	pumpkinCache.mu.RUnlock()
	if fresh || (stale != nil && attempted) {
		return stale, nil
	}

	pumpkinCache.mu.Lock()
	pumpkinCache.lastAttempt = time.Now()
	pumpkinCache.mu.Unlock()

	reqCtx, cancel := context.WithTimeout(ctx, pumpkinFetchTimeout)
	defer cancel()

	var raw []PumpkinRelease
	if err := pumpkinHTTP.DoJSON(reqCtx, PumpkinReleasesAPIURL, &raw); err != nil {
		if stale != nil {
			return stale, nil
		}
		return nil, fmt.Errorf("failed to fetch Pumpkin releases from GitHub: %w", err)
	}

	// Filter out drafts and releases without any Linux binary
	filtered := make([]PumpkinRelease, 0, len(raw))
	for _, rel := range raw {
		if rel.Draft || rel.TagName == "" || !hasLinuxPumpkinBinary(rel.Assets) {
			continue
		}
		filtered = append(filtered, rel)
	}

	pumpkinCache.mu.Lock()
	pumpkinCache.releases = filtered
	pumpkinCache.lastFetchTime = time.Now()
	pumpkinCache.mu.Unlock()

	return filtered, nil
}

// Fetches a single pinned Pumpkin release by exact tag when it falls outside the recent page
func FetchPumpkinReleaseByTag(ctx context.Context, tag string) (*PumpkinRelease, error) {
	tag = strings.TrimSpace(tag)
	if tag == "" {
		return nil, errors.New("empty Pumpkin release tag")
	}

	if !IsPumpkinRollingTag(tag) {
		pumpkinCache.mu.RLock()
		if cached, ok := pumpkinCache.byTag[tag]; ok {
			pumpkinCache.mu.RUnlock()
			return &cached, nil
		}
		pumpkinCache.mu.RUnlock()
	}

	reqCtx, cancel := context.WithTimeout(ctx, pumpkinFetchTimeout)
	defer cancel()

	endpoint := fmt.Sprintf(PumpkinReleaseByTagAPIURL, url.PathEscape(tag))
	var rel PumpkinRelease
	if err := pumpkinHTTP.DoJSON(reqCtx, endpoint, &rel); err != nil {
		return nil, fmt.Errorf("failed to fetch Pumpkin release tag %q: %w", tag, err)
	}
	if rel.Draft || rel.TagName == "" || !hasLinuxPumpkinBinary(rel.Assets) {
		return nil, fmt.Errorf("Pumpkin release tag %q has no publishable Linux binary", tag)
	}

	if !IsPumpkinRollingTag(rel.TagName) {
		pumpkinCache.mu.Lock()
		pumpkinCache.byTag[rel.TagName] = rel
		pumpkinCache.mu.Unlock()
	}
	return &rel, nil
}

func hasLinuxPumpkinBinary(assets []PumpkinAsset) bool {
	for _, a := range assets {
		if a.Name == "pumpkin-X64-Linux" || a.Name == "pumpkin-ARM64-Linux" {
			return true
		}
	}
	return false
}

// Extracts the Java Minecraft version from a Pumpkin tag like "0.3.1+26.4.1-26.70"
func PumpkinJavaMCVersion(tag string) string {
	_, buildMeta, ok := strings.Cut(strings.TrimSpace(tag), "+")
	if !ok || buildMeta == "" {
		return ""
	}
	javaVer, _, _ := strings.Cut(buildMeta, "-")
	return strings.TrimSpace(javaVer)
}

// Returns available Pumpkin versions and the latest stable release tag.
// When includePrereleases is false, prereleases and rolling tags are excluded.
func GetPumpkinVersions(ctx context.Context, includePrereleases bool) ([]Version, string, error) {
	releases, err := FetchPumpkinReleases(ctx)
	if err != nil {
		return nil, "", err
	}
	if len(releases) == 0 {
		return nil, "", errors.New("no Pumpkin releases available from GitHub")
	}

	versions := make([]Version, 0, len(releases))
	latest := ""
	for _, rel := range releases {
		isPre := rel.Prerelease || IsPumpkinRollingTag(rel.TagName)
		if isPre && !includePrereleases {
			continue
		}
		vType := "release"
		if isPre {
			vType = "prerelease"
		} else if latest == "" {
			latest = rel.TagName
		}
		versions = append(versions, Version{
			ID:          rel.TagName,
			Type:        vType,
			URL:         rel.HTMLURL,
			ReleaseTime: rel.PublishedAt,
		})
	}
	if len(versions) == 0 {
		return nil, "", errors.New("no stable Pumpkin releases available from GitHub")
	}
	if latest == "" {
		latest = versions[0].ID
	}
	return versions, latest, nil
}

// Maps Docker/Go CPU architecture names to the official Pumpkin Linux asset name
func PumpkinLinuxAssetName(arch string) (string, error) {
	switch strings.ToLower(strings.TrimSpace(arch)) {
	case "amd64", "x86_64", "x64":
		return "pumpkin-X64-Linux", nil
	case "arm64", "aarch64":
		return "pumpkin-ARM64-Linux", nil
	default:
		return "", fmt.Errorf("unsupported Pumpkin Linux architecture %q", arch)
	}
}

// Resolves a requested Pumpkin version (exact tag, "latest", or Java MC version) to a Linux binary download.
// Falls back to the single-tag endpoint when an explicit pinned tag is older than the cached page.
func ResolvePumpkinBinary(ctx context.Context, version, arch string) (*PumpkinDownload, error) {
	assetName, err := PumpkinLinuxAssetName(arch)
	if err != nil {
		return nil, err
	}

	releases, err := FetchPumpkinReleases(ctx)
	if err != nil {
		return nil, err
	}
	if len(releases) == 0 {
		return nil, errors.New("no Pumpkin releases available from GitHub")
	}

	target := strings.TrimSpace(version)
	var chosen *PumpkinRelease

	if target == "" || strings.EqualFold(target, "latest") {
		for i := range releases {
			if !releases[i].Prerelease && !IsPumpkinRollingTag(releases[i].TagName) {
				chosen = &releases[i]
				break
			}
		}
		if chosen == nil {
			chosen = &releases[0]
		}
	} else {
		// Exact release tag match (case-insensitive for rolling tags like nightly/canary)
		for i := range releases {
			if releases[i].TagName == target || strings.EqualFold(releases[i].TagName, target) {
				chosen = &releases[i]
				break
			}
		}
		// Fall back to matching the embedded Java Minecraft version (e.g. "26.4.1")
		if chosen == nil {
			for i := range releases {
				if PumpkinJavaMCVersion(releases[i].TagName) == target {
					chosen = &releases[i]
					break
				}
			}
		}
		// Fall back to direct /releases/tags/<tag> lookup for older pinned releases outside top 30
		if chosen == nil {
			if exact, tagErr := FetchPumpkinReleaseByTag(ctx, target); tagErr == nil {
				chosen = exact
			}
		}
	}

	if chosen == nil {
		return nil, fmt.Errorf("no Pumpkin release found for version %q", version)
	}

	dl := &PumpkinDownload{
		TagName:    chosen.TagName,
		AssetName:  assetName,
		Prerelease: chosen.Prerelease,
		Rolling:    IsPumpkinRollingTag(target) || IsPumpkinRollingTag(chosen.TagName),
	}
	for _, asset := range chosen.Assets {
		switch asset.Name {
		case assetName:
			dl.DownloadURL = asset.BrowserDownloadURL
		case "checksums.sha256":
			dl.ChecksumsURL = asset.BrowserDownloadURL
		}
	}
	if dl.DownloadURL == "" {
		return nil, fmt.Errorf("Pumpkin release %s has no %s asset", chosen.TagName, assetName)
	}
	return dl, nil
}

// Extracts the SHA256 hex digest for assetName from a sha256sum file
func ParseSHA256Checksums(content, assetName string) string {
	for _, line := range strings.Split(content, "\n") {
		fields := strings.Fields(strings.TrimSpace(line))
		if len(fields) < 2 {
			continue
		}
		hash := fields[0]
		name := strings.TrimPrefix(fields[1], "*")
		name = strings.TrimPrefix(name, "./")
		if name == assetName && len(hash) == 64 {
			return strings.ToLower(hash)
		}
	}
	return ""
}
