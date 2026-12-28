package adapter

import (
	"os"
	"path/filepath"
	"testing"

	v1 "github.com/discohaus/discopanel/pkg/proto/discopanel/v1"
	"github.com/pelletier/go-toml/v2"
)

func TestAdapterLookupCapabilities(t *testing.T) {
	java := For(v1.ModLoader_MOD_LOADER_PAPER)
	if java.IsNative() || !java.RequiresJava() || !java.RequiresEULA() || !java.SupportsRCON() {
		t.Fatalf("unexpected Java adapter flags: native=%v java=%v eula=%v rcon=%v",
			java.IsNative(), java.RequiresJava(), java.RequiresEULA(), java.SupportsRCON())
	}
	if java.DefaultMemoryMB() != 4096 || java.OpsFilePath() != "ops.json" || java.WhitelistFilePath() != "whitelist.json" {
		t.Fatalf("unexpected Java defaults: mem=%d ops=%s wl=%s",
			java.DefaultMemoryMB(), java.OpsFilePath(), java.WhitelistFilePath())
	}
	if !java.IsCompatibleImageTag("21") || java.IsCompatibleImageTag("native") {
		t.Fatal("Java adapter image compatibility mismatch")
	}
	if java.NewHelpCaptureMatcher() != nil || java.TPSProbe() != nil {
		t.Fatal("Java adapter should not register console capture matchers or probes")
	}

	pumpkin := For(v1.ModLoader_MOD_LOADER_PUMPKIN)
	if !pumpkin.IsNative() || pumpkin.RequiresJava() || pumpkin.RequiresEULA() || pumpkin.SupportsRCON() || !pumpkin.NeedsContainerStdin() {
		t.Fatalf("unexpected Pumpkin adapter flags: native=%v java=%v eula=%v rcon=%v stdin=%v",
			pumpkin.IsNative(), pumpkin.RequiresJava(), pumpkin.RequiresEULA(), pumpkin.SupportsRCON(), pumpkin.NeedsContainerStdin())
	}
	if pumpkin.DefaultMemoryMB() != 1024 || pumpkin.OpsFilePath() != "data/ops.json" || pumpkin.WhitelistFilePath() != "data/whitelist.json" {
		t.Fatalf("unexpected Pumpkin defaults: mem=%d ops=%s wl=%s",
			pumpkin.DefaultMemoryMB(), pumpkin.OpsFilePath(), pumpkin.WhitelistFilePath())
	}
	if pumpkin.IsCompatibleImageTag("21") || !pumpkin.IsCompatibleImageTag("native") {
		t.Fatal("Pumpkin adapter image compatibility mismatch")
	}
	if pumpkin.NewHelpCaptureMatcher() == nil {
		t.Fatal("Pumpkin adapter must provide a HelpCaptureMatcher")
	}
	probe := pumpkin.TPSProbe()
	if probe == nil || probe.Command != "tps" || probe.NewMatcher == nil || probe.Parse == nil {
		t.Fatalf("unexpected Pumpkin TPSProbe: %+v", probe)
	}
}

func TestPumpkinConfigRoundTrip(t *testing.T) {
	dataPath := t.TempDir()
	// Seed custom Pumpkin-only tables that must survive WriteServerConfig
	existing := `
[networking.bedrock]
enabled = true

[plugins]
hot_reload = true
`
	if err := os.WriteFile(filepath.Join(dataPath, "pumpkin.toml"), []byte(existing), 0644); err != nil {
		t.Fatal(err)
	}

	strPtr := func(s string) *string { return &s }
	boolPtr := func(b bool) *bool { return &b }
	int32Ptr := func(i int32) *int32 { return &i }

	a := For(v1.ModLoader_MOD_LOADER_PUMPKIN)
	server := &v1.Server{
		Id:         "srv-1",
		ModLoader:  v1.ModLoader_MOD_LOADER_PUMPKIN,
		MaxPlayers: 20,
		DataPath:   dataPath,
	}
	cfg := &v1.ServerProperties{
		Motd:                        strPtr("Adapter RoundTrip MOTD"),
		MaxPlayers:                  int32Ptr(42),
		OnlineMode:                  boolPtr(false),
		Difficulty:                  strPtr("hard"),
		Mode:                        strPtr("creative"),
		Pvp:                         boolPtr(false),
		LogIps:                      boolPtr(false),
		NetworkCompressionThreshold: int32Ptr(512),
		PreventProxyConnections:     boolPtr(true),
		BugReportLink:               strPtr("https://example.invalid/bugs"),
		EnableQuery:                 boolPtr(true),
		QueryPort:                   int32Ptr(25567),
	}

	if err := a.WriteServerConfig(server, cfg, 25565, "0.3.1"); err != nil {
		t.Fatalf("WriteServerConfig failed: %v", err)
	}

	// Custom sections preserved
	raw, err := os.ReadFile(filepath.Join(dataPath, "pumpkin.toml"))
	if err != nil {
		t.Fatal(err)
	}
	var parsed map[string]any
	if err := toml.Unmarshal(raw, &parsed); err != nil {
		t.Fatalf("invalid TOML: %v", err)
	}
	if parsed["networking"].(map[string]any)["bedrock"].(map[string]any)["enabled"] != true {
		t.Fatal("custom bedrock section lost")
	}

	// Bidirectional ReadServerProperties returns standard server.properties keys
	readBack := a.ReadServerProperties(dataPath)
	want := map[string]string{
		"motd":                          "Adapter RoundTrip MOTD",
		"max-players":                   "42",
		"online-mode":                   "false",
		"difficulty":                    "hard",
		"gamemode":                      "creative",
		"pvp":                           "false",
		"log-ips":                       "false",
		"network-compression-threshold": "512",
		"prevent-proxy-connections":     "true",
		"bug-report-link":               "https://example.invalid/bugs",
		"enable-query":                  "true",
		"query.port":                    "25567",
	}
	for k, expected := range want {
		if got := readBack[k]; got != expected {
			t.Errorf("ReadServerProperties[%q] = %q, want %q", k, got, expected)
		}
	}
}

func TestJavaConfigRoundTrip(t *testing.T) {
	dataPath := t.TempDir()
	strPtr := func(s string) *string { return &s }
	int32Ptr := func(i int32) *int32 { return &i }

	a := For(v1.ModLoader_MOD_LOADER_VANILLA)
	server := &v1.Server{
		Id:        "srv-java",
		ModLoader: v1.ModLoader_MOD_LOADER_VANILLA,
		DataPath:  dataPath,
	}
	cfg := &v1.ServerProperties{
		Motd:       strPtr("Java RoundTrip"),
		MaxPlayers: int32Ptr(16),
	}

	if err := a.WriteServerConfig(server, cfg, 25565, "1.21.4"); err != nil {
		t.Fatalf("WriteServerConfig failed: %v", err)
	}
	readBack := a.ReadServerProperties(dataPath)
	if readBack["motd"] != "Java RoundTrip" || readBack["max-players"] != "16" || readBack["server-port"] != "25565" || readBack["enable-rcon"] != "true" {
		t.Fatalf("unexpected Java properties readBack: %+v", readBack)
	}
}
