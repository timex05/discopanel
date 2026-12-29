package adapter

import (
	"os"
	"path/filepath"
	"strings"
	"testing"

	v1 "github.com/discohaus/discopanel/pkg/proto/discopanel/v1"
	"github.com/pelletier/go-toml/v2"
)

func TestAdapterLookupCapabilities(t *testing.T) {
	java := RuntimeFor(v1.ModLoader_MOD_LOADER_PAPER)
	javaCfg := ConfigFor(v1.ModLoader_MOD_LOADER_PAPER)
	javaComp := CompletionFor(v1.ModLoader_MOD_LOADER_PAPER)
	if java.IsNative() || !java.RequiresJava() || !java.RequiresEULA() || !java.SupportsRCON() {
		t.Fatalf("unexpected Java adapter flags: native=%v java=%v eula=%v rcon=%v",
			java.IsNative(), java.RequiresJava(), java.RequiresEULA(), java.SupportsRCON())
	}
	if java.DefaultMemoryMB() != 4096 || javaCfg.OpsFilePath() != "ops.json" || javaCfg.WhitelistFilePath() != "whitelist.json" {
		t.Fatalf("unexpected Java defaults: mem=%d ops=%s wl=%s",
			java.DefaultMemoryMB(), javaCfg.OpsFilePath(), javaCfg.WhitelistFilePath())
	}
	if !java.IsCompatibleImageTag("21") || java.IsCompatibleImageTag("native") {
		t.Fatal("Java adapter image compatibility mismatch")
	}
	if javaComp.NewHelpCaptureMatcher() != nil {
		t.Fatal("Java adapter should not register console help capture matchers")
	}

	pumpkin := RuntimeFor(v1.ModLoader_MOD_LOADER_PUMPKIN)
	pumpkinCfg := ConfigFor(v1.ModLoader_MOD_LOADER_PUMPKIN)
	pumpkinComp := CompletionFor(v1.ModLoader_MOD_LOADER_PUMPKIN)
	if !pumpkin.IsNative() || pumpkin.RequiresJava() || pumpkin.RequiresEULA() || pumpkin.SupportsRCON() || !pumpkin.NeedsContainerStdin() {
		t.Fatalf("unexpected Pumpkin adapter flags: native=%v java=%v eula=%v rcon=%v stdin=%v",
			pumpkin.IsNative(), pumpkin.RequiresJava(), pumpkin.RequiresEULA(), pumpkin.SupportsRCON(), pumpkin.NeedsContainerStdin())
	}
	if pumpkin.DefaultMemoryMB() != 1024 || pumpkinCfg.OpsFilePath() != "data/ops.json" || pumpkinCfg.WhitelistFilePath() != "data/whitelist.json" {
		t.Fatalf("unexpected Pumpkin defaults: mem=%d ops=%s wl=%s",
			pumpkin.DefaultMemoryMB(), pumpkinCfg.OpsFilePath(), pumpkinCfg.WhitelistFilePath())
	}
	if pumpkin.IsCompatibleImageTag("21") || !pumpkin.IsCompatibleImageTag("native") {
		t.Fatal("Pumpkin adapter image compatibility mismatch")
	}
	if pumpkinComp.NewHelpCaptureMatcher() == nil {
		t.Fatal("Pumpkin adapter must provide a HelpCaptureMatcher")
	}
}

func TestPumpkinConfigPatchPreservesCommentsAndProvisionsMSMP(t *testing.T) {
	dataPath := t.TempDir()
	// Seed comments, custom Pumpkin-only tables, and an unsafe management bind that panel must harden
	existing := `# Top level admin comment
default_difficulty = "Easy" # keep inline comment

[networking.bedrock]
# Custom bedrock comment
enabled = true
address = "0.0.0.0:19132"

[networking.management]
# Should be forced back to loopback
enabled = true
address = "0.0.0.0:25585"

[plugins]
# Admin signature settings remain untouched
verify_signatures = true
`
	if err := os.WriteFile(filepath.Join(dataPath, "pumpkin.toml"), []byte(existing), 0644); err != nil {
		t.Fatal(err)
	}

	strPtr := func(s string) *string { return &s }
	boolPtr := func(b bool) *bool { return &b }
	int32Ptr := func(i int32) *int32 { return &i }

	cfgStore := ConfigFor(v1.ModLoader_MOD_LOADER_PUMPKIN)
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

	if err := cfgStore.WriteServerConfig(server, cfg, 25565, "0.3.1"); err != nil {
		t.Fatalf("WriteServerConfig failed: %v", err)
	}

	tomlPath := filepath.Join(dataPath, "pumpkin.toml")
	info, err := os.Stat(tomlPath)
	if err != nil {
		t.Fatal(err)
	}
	if perm := info.Mode().Perm(); perm != 0600 {
		t.Fatalf("pumpkin.toml permissions = %o, want 0600", perm)
	}

	rawBytes, err := os.ReadFile(tomlPath)
	if err != nil {
		t.Fatal(err)
	}
	raw := string(rawBytes)

	// Verify comments survived patching
	for _, comment := range []string{
		"# Top level admin comment",
		"# keep inline comment",
		"# Custom bedrock comment",
		"# Admin signature settings remain untouched",
	} {
		if !strings.Contains(raw, comment) {
			t.Errorf("expected comment %q to be preserved in:\n%s", comment, raw)
		}
	}

	var parsed map[string]any
	if err := toml.Unmarshal(rawBytes, &parsed); err != nil {
		t.Fatalf("invalid TOML: %v\n%s", err, raw)
	}

	netTbl := parsed["networking"].(map[string]any)
	if netTbl["bedrock"].(map[string]any)["enabled"] != true {
		t.Fatal("custom bedrock section lost")
	}

	// MSMP hardened to loopback with generated 40-char secret
	mgmt := netTbl["management"].(map[string]any)
	if mgmt["enabled"] != true {
		t.Fatalf("expected MSMP enabled=true, got %v", mgmt["enabled"])
	}
	if addr, _ := mgmt["address"].(string); !strings.HasPrefix(addr, "127.0.0.1:2558") {
		t.Fatalf("expected MSMP loopback address, got %q", addr)
	}
	firstSecret, _ := mgmt["secret"].(string)
	if len(firstSecret) != 40 {
		t.Fatalf("expected 40-char MSMP secret, got len=%d", len(firstSecret))
	}

	// Plugins default hot_reload=false without clobbering verify_signatures
	plugins := parsed["plugins"].(map[string]any)
	if plugins["verify_signatures"] != true || plugins["hot_reload"] != false {
		t.Fatalf("unexpected [plugins] table: %+v", plugins)
	}

	// Second WriteServerConfig preserves existing generated secret
	if err := cfgStore.WriteServerConfig(server, cfg, 25565, "0.3.1"); err != nil {
		t.Fatalf("second WriteServerConfig failed: %v", err)
	}
	rawBytes2, err := os.ReadFile(tomlPath)
	if err != nil {
		t.Fatal(err)
	}
	var parsed2 map[string]any
	if err := toml.Unmarshal(rawBytes2, &parsed2); err != nil {
		t.Fatalf("second TOML invalid: %v", err)
	}
	secondSecret, _ := parsed2["networking"].(map[string]any)["management"].(map[string]any)["secret"].(string)
	if secondSecret != firstSecret {
		t.Fatalf("expected MSMP secret to persist across restarts")
	}

	// Bidirectional ReadServerProperties returns standard server.properties keys and masks secret
	readBack := cfgStore.ReadServerProperties(dataPath)
	if _, leaked := readBack["management-server-secret"]; leaked {
		t.Fatal("ReadServerProperties must never expose management-server-secret")
	}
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
		"management-server-enabled":     "true",
	}
	for k, expected := range want {
		if got := readBack[k]; got != expected {
			t.Errorf("ReadServerProperties[%q] = %q, want %q", k, got, expected)
		}
	}

	// Disabling agent turns MSMP off
	cfg.EnableAgent = boolPtr(false)
	if err := cfgStore.WriteServerConfig(server, cfg, 25565, "0.3.1"); err != nil {
		t.Fatalf("WriteServerConfig with EnableAgent=false failed: %v", err)
	}
	rawBytes3, _ := os.ReadFile(tomlPath)
	var parsed3 map[string]any
	_ = toml.Unmarshal(rawBytes3, &parsed3)
	if parsed3["networking"].(map[string]any)["management"].(map[string]any)["enabled"] != false {
		t.Fatal("expected MSMP disabled when EnableAgent=false")
	}
}

func TestPumpkinConfigFailsClosedOnInvalidTOML(t *testing.T) {
	dataPath := t.TempDir()
	broken := "[networking.java\nthis is not valid toml = ???\n"
	tomlPath := filepath.Join(dataPath, "pumpkin.toml")
	if err := os.WriteFile(tomlPath, []byte(broken), 0644); err != nil {
		t.Fatal(err)
	}

	cfgStore := ConfigFor(v1.ModLoader_MOD_LOADER_PUMPKIN)
	err := cfgStore.WriteServerConfig(&v1.Server{Id: "srv-bad", DataPath: dataPath, ModLoader: v1.ModLoader_MOD_LOADER_PUMPKIN}, nil, 25565, "0.3.1")
	if err == nil {
		t.Fatal("expected error on malformed pumpkin.toml")
	}
	// Original broken file must remain untouched
	after, _ := os.ReadFile(tomlPath)
	if string(after) != broken {
		t.Fatal("malformed pumpkin.toml was overwritten")
	}
}

func TestJavaConfigRoundTrip(t *testing.T) {
	dataPath := t.TempDir()
	strPtr := func(s string) *string { return &s }
	int32Ptr := func(i int32) *int32 { return &i }

	cfgStore := ConfigFor(v1.ModLoader_MOD_LOADER_VANILLA)
	server := &v1.Server{
		Id:        "srv-java",
		ModLoader: v1.ModLoader_MOD_LOADER_VANILLA,
		DataPath:  dataPath,
	}
	cfg := &v1.ServerProperties{
		Motd:       strPtr("Java RoundTrip"),
		MaxPlayers: int32Ptr(16),
	}

	if err := cfgStore.WriteServerConfig(server, cfg, 25565, "1.21.4"); err != nil {
		t.Fatalf("WriteServerConfig failed: %v", err)
	}
	readBack := cfgStore.ReadServerProperties(dataPath)
	if readBack["motd"] != "Java RoundTrip" || readBack["max-players"] != "16" || readBack["server-port"] != "25565" || readBack["enable-rcon"] != "true" {
		t.Fatalf("unexpected Java properties readBack: %+v", readBack)
	}
}
