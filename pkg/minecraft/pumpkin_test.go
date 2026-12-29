package minecraft

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"sync/atomic"
	"testing"
	"time"
)

func TestPumpkinReleasesAndResolution(t *testing.T) {
	now := time.Date(2026, 12, 25, 20, 0, 0, 0, time.UTC)
	var listHits atomic.Int32
	var etag304Hits atomic.Int32
	var tagHits atomic.Int32

	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/releases":
			listHits.Add(1)
			if r.Header.Get("If-None-Match") == `"etag-v1"` {
				etag304Hits.Add(1)
				w.WriteHeader(http.StatusNotModified)
				return
			}
			w.Header().Set("ETag", `"etag-v1"`)
			w.Header().Set("Content-Type", "application/json")
			_ = json.NewEncoder(w).Encode([]PumpkinRelease{
				{
					TagName:     "0.3.1+26.4.1-26.70",
					Name:        "Release 0.3.1+26.4.1-26.70",
					Prerelease:  false,
					PublishedAt: now,
					HTMLURL:     "https://github.com/Pumpkin-MC/Pumpkin/releases/tag/0.3.1%2B26.4.1-26.70",
					Assets: []PumpkinAsset{
						{Name: "pumpkin-X64-Linux", BrowserDownloadURL: "https://example.invalid/0.3.1/pumpkin-X64-Linux"},
						{Name: "pumpkin-ARM64-Linux", BrowserDownloadURL: "https://example.invalid/0.3.1/pumpkin-ARM64-Linux"},
						{Name: "checksums.sha256", BrowserDownloadURL: "https://example.invalid/0.3.1/checksums.sha256"},
					},
				},
				{
					TagName:     "nightly",
					Name:        "Nightly Build",
					Prerelease:  true,
					PublishedAt: now.Add(-time.Hour),
					HTMLURL:     "https://github.com/Pumpkin-MC/Pumpkin/releases/tag/nightly",
					Assets: []PumpkinAsset{
						{Name: "pumpkin-X64-Linux", BrowserDownloadURL: "https://example.invalid/nightly/pumpkin-X64-Linux"},
						{Name: "pumpkin-ARM64-Linux", BrowserDownloadURL: "https://example.invalid/nightly/pumpkin-ARM64-Linux"},
					},
				},
				{
					TagName:     "draft-rel",
					Draft:       true,
					PublishedAt: now,
					Assets: []PumpkinAsset{
						{Name: "pumpkin-X64-Linux", BrowserDownloadURL: "https://example.invalid/draft/pumpkin-X64-Linux"},
					},
				},
			})
		case "/releases/tags/0.1.0+1.21.4":
			tagHits.Add(1)
			w.Header().Set("Content-Type", "application/json")
			_ = json.NewEncoder(w).Encode(PumpkinRelease{
				TagName:     "0.1.0+1.21.4",
				Name:        "Legacy 0.1.0",
				Prerelease:  false,
				PublishedAt: now.Add(-365 * 24 * time.Hour),
				Assets: []PumpkinAsset{
					{Name: "pumpkin-X64-Linux", BrowserDownloadURL: "https://example.invalid/0.1.0/pumpkin-X64-Linux"},
					{Name: "checksums.sha256", BrowserDownloadURL: "https://example.invalid/0.1.0/checksums.sha256"},
				},
			})
		default:
			http.NotFound(w, r)
		}
	}))
	defer srv.Close()

	origListURL := PumpkinReleasesAPIURL
	origTagURL := PumpkinReleaseByTagAPIURL
	PumpkinReleasesAPIURL = srv.URL + "/releases"
	PumpkinReleaseByTagAPIURL = srv.URL + "/releases/tags/%s"
	resetPumpkinCache()
	t.Cleanup(func() {
		PumpkinReleasesAPIURL = origListURL
		PumpkinReleaseByTagAPIURL = origTagURL
		resetPumpkinCache()
	})

	ctx := context.Background()

	// Default catalog excludes prereleases and rolling tags
	stableVersions, latest, err := GetPumpkinVersions(ctx, false)
	if err != nil {
		t.Fatalf("GetPumpkinVersions(false) failed: %v", err)
	}
	if latest != "0.3.1+26.4.1-26.70" {
		t.Fatalf("latest = %q, want 0.3.1+26.4.1-26.70", latest)
	}
	if len(stableVersions) != 1 || stableVersions[0].Type != "release" {
		t.Fatalf("expected 1 stable release, got %+v", stableVersions)
	}

	// Opt-in catalog includes prereleases/rolling tags (draft still excluded)
	allVersions, latestAll, err := GetPumpkinVersions(ctx, true)
	if err != nil {
		t.Fatalf("GetPumpkinVersions(true) failed: %v", err)
	}
	if latestAll != "0.3.1+26.4.1-26.70" || len(allVersions) != 2 {
		t.Fatalf("unexpected allVersions: latest=%q versions=%+v", latestAll, allVersions)
	}
	if allVersions[0].Type != "release" || allVersions[1].Type != "prerelease" {
		t.Fatalf("unexpected version types: %+v", allVersions)
	}

	// Verify ETag revalidation when cache window expires
	pumpkinCache.mu.Lock()
	pumpkinCache.lastFetchTime = time.Now().Add(-2 * time.Hour)
	pumpkinCache.lastAttempt = time.Now().Add(-2 * time.Minute)
	pumpkinCache.mu.Unlock()
	if _, err := FetchPumpkinReleases(ctx); err != nil {
		t.Fatalf("ETag refetch failed: %v", err)
	}
	if etag304Hits.Load() != 1 {
		t.Fatalf("expected 1 ETag 304 hit, got %d (total list hits=%d)", etag304Hits.Load(), listHits.Load())
	}

	// Exact tag match on amd64
	dl, err := ResolvePumpkinBinary(ctx, "0.3.1+26.4.1-26.70", "amd64")
	if err != nil {
		t.Fatalf("ResolvePumpkinBinary exact failed: %v", err)
	}
	if dl.DownloadURL != "https://example.invalid/0.3.1/pumpkin-X64-Linux" || dl.ChecksumsURL == "" || dl.Rolling {
		t.Fatalf("unexpected download: %+v", dl)
	}

	// Embedded Java MC version match on arm64
	dl, err = ResolvePumpkinBinary(ctx, "26.4.1", "aarch64")
	if err != nil {
		t.Fatalf("ResolvePumpkinBinary MC version failed: %v", err)
	}
	if dl.TagName != "0.3.1+26.4.1-26.70" || dl.AssetName != "pumpkin-ARM64-Linux" {
		t.Fatalf("unexpected arm64 download: %+v", dl)
	}

	// Rolling prerelease tag match
	dl, err = ResolvePumpkinBinary(ctx, "nightly", "x86_64")
	if err != nil {
		t.Fatalf("ResolvePumpkinBinary nightly failed: %v", err)
	}
	if dl.TagName != "nightly" || dl.ChecksumsURL != "" || !dl.Rolling {
		t.Fatalf("unexpected nightly download: %+v", dl)
	}

	// Older pinned tag outside top-30 falls back to /releases/tags/<tag>
	dl, err = ResolvePumpkinBinary(ctx, "0.1.0+1.21.4", "amd64")
	if err != nil {
		t.Fatalf("ResolvePumpkinBinary older pinned tag failed: %v", err)
	}
	if dl.TagName != "0.1.0+1.21.4" || dl.ChecksumsURL == "" || tagHits.Load() != 1 {
		t.Fatalf("unexpected fallback tag download: dl=%+v tagHits=%d", dl, tagHits.Load())
	}

	// Latest resolves to newest stable release
	dl, err = ResolvePumpkinBinary(ctx, "latest", "amd64")
	if err != nil || dl.TagName != "0.3.1+26.4.1-26.70" || !dl.Rolling {
		t.Fatalf("ResolvePumpkinBinary latest failed: dl=%+v err=%v", dl, err)
	}
}

func TestPumpkinJavaMCVersionAndChecksums(t *testing.T) {
	if got := PumpkinJavaMCVersion("0.3.1+26.4.1-26.70"); got != "26.4.1" {
		t.Errorf("PumpkinJavaMCVersion = %q, want 26.4.1", got)
	}
	if got := PumpkinJavaMCVersion("nightly"); got != "" {
		t.Errorf("PumpkinJavaMCVersion(nightly) = %q, want empty", got)
	}
	if !IsPumpkinRollingTag("nightly") || !IsPumpkinRollingTag("latest") || IsPumpkinRollingTag("0.3.1+26.4.1-26.70") {
		t.Errorf("IsPumpkinRollingTag classification mismatch")
	}

	const sample = "AAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAA  pumpkin-ARM64-Linux\n" +
		"BBBBBBBBBBBBBBBBBBBBBBBBBBBBBBBBBBBBBBBBBBBBBBBBBBBBBBBBBBBBBBBB *./pumpkin-X64-Linux\n"
	if got := ParseSHA256Checksums(sample, "pumpkin-X64-Linux"); got != "bbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbb" {
		t.Errorf("ParseSHA256Checksums = %q", got)
	}
	if got := ParseSHA256Checksums(sample, "missing"); got != "" {
		t.Errorf("ParseSHA256Checksums(missing) = %q, want empty", got)
	}
}
