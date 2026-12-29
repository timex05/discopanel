package provisioner

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/discohaus/discopanel/pkg/config"
	"github.com/discohaus/discopanel/pkg/logger"
	"github.com/discohaus/discopanel/pkg/minecraft"
	v1 "github.com/discohaus/discopanel/pkg/proto/discopanel/v1"
	"github.com/discohaus/discopanel/pkg/runtimespec"
	"github.com/pelletier/go-toml/v2"
)

func TestPumpkinConfigMergeAndPreservation(t *testing.T) {
	dataPath := t.TempDir()

	// Seed an existing pumpkin.toml with custom Bedrock and plugin settings that must survive
	existing := `# Custom top comment
[networking.bedrock]
enabled = true

[plugins]
hot_reload = true
max_memory_mb = 128
`
	if err := os.WriteFile(filepath.Join(dataPath, "pumpkin.toml"), []byte(existing), 0644); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(dataPath, "server-icon.png"), []byte("png"), 0644); err != nil {
		t.Fatal(err)
	}

	strPtr := func(s string) *string { return &s }
	boolPtr := func(b bool) *bool { return &b }
	int32Ptr := func(i int32) *int32 { return &i }

	server := &v1.Server{
		Id:         "srv-pumpkin",
		Name:       "PumpkinTest",
		ModLoader:  v1.ModLoader_MOD_LOADER_PUMPKIN,
		McVersion:  "0.3.1+26.4.1-26.70",
		Port:       25566,
		MaxPlayers: 40,
		DataPath:   dataPath,
	}
	props := &v1.ServerProperties{
		Difficulty:            strPtr("hard"),
		Mode:                  strPtr("creative"),
		ForceGamemode:         boolPtr(true),
		Hardcore:              boolPtr(false),
		Level:                 strPtr("custom_world"),
		Seed:                  strPtr("123456789"),
		Motd:                  strPtr("Welcome to Pumpkin"),
		MaxPlayers:            int32Ptr(50),
		OnlineMode:            boolPtr(true),
		ViewDistance:          int32Ptr(12),
		SimulationDistance:    int32Ptr(8),
		AllowNether:           boolPtr(true),
		EnableWhitelist:       boolPtr(true),
		EnforceWhitelist:      boolPtr(true),
		AllowFlight:           boolPtr(true),
		SpawnProtection:       int32Ptr(0),
		OpPermissionLevel:     int32Ptr(4),
		Pvp:                   boolPtr(false),
		EnableQuery:           boolPtr(true),
		QueryPort:             int32Ptr(25566),
		Ops:                   strPtr("00000000-0000-0000-0000-000000000001"),
		Whitelist:             strPtr("00000000-0000-0000-0000-000000000002"),
		BroadcastConsoleToOps: boolPtr(false),
	}

	p := New(nil, nil, &config.Config{}, nil, logger.New())
	if err := p.applyConfigFiles(context.Background(), server, props, server.McVersion, false); err != nil {
		t.Fatalf("applyConfigFiles failed: %v", err)
	}

	// Pumpkin must not write server.properties or eula.txt
	if fileExists(filepath.Join(dataPath, "server.properties")) {
		t.Fatal("Pumpkin should not write server.properties")
	}
	if fileExists(filepath.Join(dataPath, "eula.txt")) {
		t.Fatal("Pumpkin should not write eula.txt")
	}

	// Verify data/ops.json and data/whitelist.json were written
	if !fileExists(filepath.Join(dataPath, "data", "ops.json")) {
		t.Fatal("expected data/ops.json to exist")
	}
	if !fileExists(filepath.Join(dataPath, "data", "whitelist.json")) {
		t.Fatal("expected data/whitelist.json to exist")
	}

	raw, err := os.ReadFile(filepath.Join(dataPath, "pumpkin.toml"))
	if err != nil {
		t.Fatalf("read pumpkin.toml failed: %v", err)
	}
	if !strings.Contains(string(raw), "# Custom top comment") {
		t.Fatalf("expected comment to be preserved in pumpkin.toml")
	}

	var parsed map[string]any
	if err := toml.Unmarshal(raw, &parsed); err != nil {
		t.Fatalf("invalid pumpkin.toml: %v\n%s", err, raw)
	}

	if parsed["default_difficulty"] != "Hard" {
		t.Errorf("default_difficulty = %v, want Hard", parsed["default_difficulty"])
	}
	if parsed["default_gamemode"] != "Creative" {
		t.Errorf("default_gamemode = %v, want Creative", parsed["default_gamemode"])
	}
	if parsed["default_level_name"] != "custom_world" {
		t.Errorf("default_level_name = %v, want custom_world", parsed["default_level_name"])
	}
	if parsed["seed"] != "123456789" {
		t.Errorf("seed = %v, want string 123456789", parsed["seed"])
	}
	if parsed["op_permission_level"] != int64(4) {
		t.Errorf("op_permission_level = %v, want 4", parsed["op_permission_level"])
	}
	if parsed["favicon_path"] != "server-icon.png" {
		t.Errorf("favicon_path = %v, want server-icon.png", parsed["favicon_path"])
	}

	netTbl := parsed["networking"].(map[string]any)
	javaTbl := netTbl["java"].(map[string]any)
	if javaTbl["address"] != "0.0.0.0:25566" {
		t.Errorf("networking.java.address = %v, want 0.0.0.0:25566", javaTbl["address"])
	}
	if javaTbl["online_mode"] != true || javaTbl["encryption"] != true {
		t.Errorf("expected online_mode=true & encryption=true, got %+v", javaTbl)
	}
	if javaTbl["max_players"] != int64(50) {
		t.Errorf("max_players = %v, want 50", javaTbl["max_players"])
	}

	// Custom Bedrock and plugins settings must remain intact
	bedrockTbl := netTbl["bedrock"].(map[string]any)
	if bedrockTbl["enabled"] != true {
		t.Errorf("custom bedrock.enabled lost: %+v", bedrockTbl)
	}
	pluginsTbl := parsed["plugins"].(map[string]any)
	if pluginsTbl["hot_reload"] != true || pluginsTbl["max_memory_mb"] != int64(128) {
		t.Errorf("custom plugins config lost: %+v", pluginsTbl)
	}
}

func TestPumpkinFailClosedChecksumAndRuntimeStatePath(t *testing.T) {
	payload := []byte("#!/bin/sh\necho pumpkin\n")
	sum := sha256.Sum256(payload)
	hexSum := hex.EncodeToString(sum[:])

	var srv *httptest.Server
	srv = httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/releases":
			w.Header().Set("Content-Type", "application/json")
			_ = json.NewEncoder(w).Encode([]minecraft.PumpkinRelease{
				{
					TagName:     "0.3.1+26.4.1-26.70",
					PublishedAt: time.Now(),
					Assets: []minecraft.PumpkinAsset{
						{Name: "pumpkin-X64-Linux", BrowserDownloadURL: srv.URL + "/bin/x64"},
						{Name: "pumpkin-ARM64-Linux", BrowserDownloadURL: srv.URL + "/bin/arm64"},
						{Name: "checksums.sha256", BrowserDownloadURL: srv.URL + "/checksums.sha256"},
					},
				},
				{
					TagName:     "no-checksum",
					PublishedAt: time.Now(),
					Assets: []minecraft.PumpkinAsset{
						{Name: "pumpkin-X64-Linux", BrowserDownloadURL: srv.URL + "/bin/x64"},
						{Name: "pumpkin-ARM64-Linux", BrowserDownloadURL: srv.URL + "/bin/arm64"},
					},
				},
			})
		case "/checksums.sha256":
			_, _ = w.Write([]byte(hexSum + "  pumpkin-X64-Linux\n" + hexSum + "  pumpkin-ARM64-Linux\n"))
		case "/bin/x64", "/bin/arm64":
			_, _ = w.Write(payload)
		default:
			http.NotFound(w, r)
		}
	}))
	defer srv.Close()

	origURL := minecraft.PumpkinReleasesAPIURL
	minecraft.PumpkinReleasesAPIURL = srv.URL + "/releases"
	t.Cleanup(func() { minecraft.PumpkinReleasesAPIURL = origURL })

	p := New(nil, nil, &config.Config{}, nil, logger.New())

	// Fail-closed when checksums.sha256 is absent
	if _, err := p.fetchPumpkinSHA256(context.Background(), &minecraft.PumpkinDownload{
		TagName:   "no-checksum",
		AssetName: "pumpkin-X64-Linux",
	}); err == nil {
		t.Fatal("expected fail-closed error when checksums.sha256 is missing")
	}

	// Binary lives in .discopanel/bin/pumpkin
	dataPath := t.TempDir()
	binPath := filepath.Join(dataPath, pumpkinBinaryRel)
	if err := os.MkdirAll(filepath.Dir(binPath), 0755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(binPath, payload, 0555); err != nil {
		t.Fatal(err)
	}
	// Legacy /data/pumpkin should be cleaned up cleanly
	legacyPath := filepath.Join(dataPath, legacyPumpkinBinaryRel)
	if err := os.WriteFile(legacyPath, []byte("old"), 0755); err != nil {
		t.Fatal(err)
	}
	cleanupLegacyPumpkinBinary(dataPath)
	if fileExists(legacyPath) {
		t.Fatal("expected legacy /data/pumpkin to be removed")
	}

	server := &v1.Server{
		Id:        "s-pumpkin",
		Name:      "pumpkin",
		DataPath:  dataPath,
		ModLoader: v1.ModLoader_MOD_LOADER_PUMPKIN,
		McVersion: "0.3.1+26.4.1-26.70",
	}
	res, err := p.finishNativeLaunch(server, &v1.LaunchSpec{
		Kind:   v1.LaunchKind_LAUNCH_KIND_BINARY,
		Binary: pumpkinBinaryRel,
	}, v1.ModLoader_MOD_LOADER_PUMPKIN, "0.3.1+26.4.1-26.70", "0.3.1+26.4.1-26.70")
	if err != nil {
		t.Fatalf("finishNativeLaunch failed: %v", err)
	}
	if res.JavaMajor != 0 {
		t.Fatalf("expected JavaMajor 0 for native loader, got %d", res.JavaMajor)
	}
	spec, err := runtimespec.ReadLaunchSpec(dataPath)
	if err != nil {
		t.Fatalf("ReadLaunchSpec failed: %v", err)
	}
	if spec.Kind != v1.LaunchKind_LAUNCH_KIND_BINARY || spec.Binary != pumpkinBinaryRel || spec.JavaMajor != 0 {
		t.Fatalf("unexpected launch spec: %+v", spec)
	}
	if !launchTargetExists(dataPath, spec) {
		t.Fatal("expected launchTargetExists to be true")
	}

	// Legacy launch spec pointing to root "pumpkin" triggers reinstall migration
	if !p.needsPumpkinReinstall(context.Background(), server, &v1.LaunchSpec{
		Kind:   v1.LaunchKind_LAUNCH_KIND_BINARY,
		Binary: legacyPumpkinBinaryRel,
	}) {
		t.Fatal("expected legacy /data/pumpkin launch spec to trigger migration reinstall")
	}

	// Ensure Pumpkin bypasses EULA gate when already provisioned under .discopanel/bin/pumpkin
	if err := runtimespec.WriteManifest(dataPath, &v1.Manifest{
		Version:       1,
		Loader:        v1.ModLoader_MOD_LOADER_PUMPKIN,
		LoaderVersion: "0.3.1+26.4.1-26.70",
		McVersion:     "0.3.1+26.4.1-26.70",
	}); err != nil {
		t.Fatal(err)
	}
	ensured, err := p.Ensure(context.Background(), server, &v1.ServerProperties{})
	if err != nil {
		t.Fatalf("Ensure for Pumpkin without EULA failed: %v", err)
	}
	if ensured.Loader != v1.ModLoader_MOD_LOADER_PUMPKIN || ensured.JavaMajor != 0 {
		t.Fatalf("unexpected ensured result: %+v", ensured)
	}
}
