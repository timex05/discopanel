package minecraft

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"testing"
	"time"
)

func TestPumpkinReleasesAndResolution(t *testing.T) {
	now := time.Date(2026, 12, 25, 20, 0, 0, 0, time.UTC)
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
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
	}))
	defer srv.Close()

	origURL := PumpkinReleasesAPIURL
	PumpkinReleasesAPIURL = srv.URL
	resetPumpkinCache()
	t.Cleanup(func() {
		PumpkinReleasesAPIURL = origURL
		resetPumpkinCache()
	})

	ctx := context.Background()
	versions, latest, err := GetPumpkinVersions(ctx)
	if err != nil {
		t.Fatalf("GetPumpkinVersions failed: %v", err)
	}
	if latest != "0.3.1+26.4.1-26.70" {
		t.Fatalf("latest = %q, want 0.3.1+26.4.1-26.70", latest)
	}
	if len(versions) != 2 {
		t.Fatalf("len(versions) = %d, want 2 (draft excluded)", len(versions))
	}
	if versions[0].Type != "release" || versions[1].Type != "prerelease" {
		t.Fatalf("unexpected version types: %+v", versions)
	}

	// Exact tag match on amd64
	dl, err := ResolvePumpkinBinary(ctx, "0.3.1+26.4.1-26.70", "amd64")
	if err != nil {
		t.Fatalf("ResolvePumpkinBinary exact failed: %v", err)
	}
	if dl.DownloadURL != "https://example.invalid/0.3.1/pumpkin-X64-Linux" || dl.ChecksumsURL == "" {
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
	if dl.TagName != "nightly" || dl.ChecksumsURL != "" {
		t.Fatalf("unexpected nightly download: %+v", dl)
	}

	// Latest resolves to newest stable release
	dl, err = ResolvePumpkinBinary(ctx, "latest", "amd64")
	if err != nil || dl.TagName != "0.3.1+26.4.1-26.70" {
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

	const sample = "aaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaa  pumpkin-ARM64-Linux\n" +
		"bbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbb *./pumpkin-X64-Linux\n"
	if got := ParseSHA256Checksums(sample, "pumpkin-X64-Linux"); got != "bbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbb" {
		t.Errorf("ParseSHA256Checksums = %q", got)
	}
	if got := ParseSHA256Checksums(sample, "missing"); got != "" {
		t.Errorf("ParseSHA256Checksums(missing) = %q, want empty", got)
	}
}
