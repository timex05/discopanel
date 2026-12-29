package adapter

import (
	"context"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"net"
	"os"
	"path/filepath"
	"strconv"
	"strings"

	"github.com/discohaus/discopanel/pkg/files"
	"github.com/discohaus/discopanel/pkg/javaversions"
	"github.com/discohaus/discopanel/pkg/mcconsole"
	"github.com/discohaus/discopanel/pkg/minecraft"
	v1 "github.com/discohaus/discopanel/pkg/proto/discopanel/v1"
	"github.com/pelletier/go-toml/v2"
)

const (
	pumpkinConfigFile     = "pumpkin.toml"
	maxPumpkinConfigBytes = 2 << 20
)

func init() {
	Register(v1.ModLoader_MOD_LOADER_PUMPKIN, &PumpkinAdapter{})
}

// PumpkinAdapter translates DiscoPanel's server model to Pumpkin MC's native
// Rust runtime, TOML configuration, MSMP management protocol, and GitHub release catalog.
type PumpkinAdapter struct{}

var _ ServerAdapter = (*PumpkinAdapter)(nil)

func (PumpkinAdapter) IsNative() bool                    { return true }
func (PumpkinAdapter) RequiresEULA() bool                { return false }
func (PumpkinAdapter) RequiresJava() bool                { return false }
func (PumpkinAdapter) SupportsRCON() bool                { return false }
func (PumpkinAdapter) NeedsContainerStdin() bool         { return true }
func (PumpkinAdapter) SupportsCurseForgeModLookup() bool { return false }
func (PumpkinAdapter) SupportsModrinthAutoInstall() bool { return false }
func (PumpkinAdapter) DefaultMemoryMB() int32            { return 1024 }

func (PumpkinAdapter) IsCompatibleImageTag(tag string) bool {
	return javaversions.IsNativeTag(tag)
}

func (PumpkinAdapter) ListVersions(ctx context.Context, includePrereleases bool) ([]*v1.MinecraftVersion, string, error) {
	pumpkinVersions, latest, err := minecraft.GetPumpkinVersions(ctx, includePrereleases)
	if err != nil {
		return nil, "", err
	}
	versions := make([]*v1.MinecraftVersion, 0, len(pumpkinVersions))
	for _, v := range pumpkinVersions {
		versions = append(versions, &v1.MinecraftVersion{
			Id:          v.ID,
			Type:        v.Type,
			ReleaseTime: v.ReleaseTime.Format("2006-01-02T15:04:05Z"),
			Url:         v.URL,
		})
	}
	return versions, latest, nil
}

func (PumpkinAdapter) OpsFilePath() string       { return "data/ops.json" }
func (PumpkinAdapter) WhitelistFilePath() string { return "data/whitelist.json" }

// WriteServerConfig patches DiscoPanel-managed settings into pumpkin.toml while
// preserving comments, formatting, and custom Pumpkin sections.
func (PumpkinAdapter) WriteServerConfig(server *v1.Server, cfg *v1.ServerProperties, inContainerPort int, _ string) error {
	if _, err := files.ResolveUnder(server.DataPath, pumpkinConfigFile); err != nil {
		return err
	}

	var existingRaw []byte
	existingParsed := map[string]any{}
	if f, info, err := files.OpenFileUnder(server.DataPath, pumpkinConfigFile); err == nil {
		defer f.Close()
		if !info.Mode().IsRegular() {
			return fmt.Errorf("existing %s is not a regular file", pumpkinConfigFile)
		}
		raw, rerr := io.ReadAll(io.LimitReader(f, maxPumpkinConfigBytes+1))
		if rerr != nil {
			return fmt.Errorf("failed to read %s: %w", pumpkinConfigFile, rerr)
		}
		if len(raw) > maxPumpkinConfigBytes {
			return fmt.Errorf("existing %s exceeds %d bytes", pumpkinConfigFile, maxPumpkinConfigBytes)
		}
		if len(strings.TrimSpace(string(raw))) > 0 {
			if err := toml.Unmarshal(raw, &existingParsed); err != nil {
				return fmt.Errorf("existing %s is not valid TOML: %w", pumpkinConfigFile, err)
			}
		}
		existingRaw = raw
	} else if !errors.Is(err, fs.ErrNotExist) {
		return err
	}

	existingNet := subTable(existingParsed, "networking")
	existingJava := subTable(existingNet, "java")
	existingMgmt := subTable(existingNet, "management")
	existingPlugins := subTable(existingParsed, "plugins")

	patch := newTOMLPatch()

	// Networking -> Java Edition listener
	patch.Set("networking.java", "enabled", true)
	patch.Set("networking.java", "address", fmt.Sprintf("0.0.0.0:%d", inContainerPort))

	queryPort := 0
	if cfg != nil {
		if cfg.MaxPlayers != nil && *cfg.MaxPlayers > 0 {
			patch.Set("networking.java", "max_players", int64(*cfg.MaxPlayers))
		} else if server.MaxPlayers > 0 {
			patch.Set("networking.java", "max_players", int64(server.MaxPlayers))
		}

		if cfg.OnlineMode != nil {
			patch.Set("networking.java", "online_mode", *cfg.OnlineMode)
			// Pumpkin asserts encryption == true whenever online_mode == true
			if *cfg.OnlineMode {
				patch.Set("networking.java", "encryption", true)
			}
		} else if _, exists := existingJava["online_mode"]; !exists {
			patch.Set("networking.java", "online_mode", true)
			patch.Set("networking.java", "encryption", true)
		}

		if cfg.Motd != nil && *cfg.Motd != "" {
			patch.Set("networking.java", "motd", *cfg.Motd)
		}
		if cfg.ViewDistance != nil && *cfg.ViewDistance > 0 {
			patch.Set("networking.java", "view_distance", int64(clampInt(int(*cfg.ViewDistance), 2, 64)))
		}
		if cfg.SimulationDistance != nil && *cfg.SimulationDistance > 0 {
			patch.Set("networking.java", "simulation_distance", int64(clampInt(int(*cfg.SimulationDistance), 2, 64)))
		}

		// Basic root settings
		if cfg.Level != nil && strings.TrimSpace(*cfg.Level) != "" {
			patch.Set("", "default_level_name", strings.TrimSpace(*cfg.Level))
		}
		if cfg.Difficulty != nil {
			if diff, ok := pumpkinDifficulty(*cfg.Difficulty); ok {
				patch.Set("", "default_difficulty", diff)
			}
		}
		if cfg.Mode != nil {
			if mode, ok := pumpkinGameMode(*cfg.Mode); ok {
				patch.Set("", "default_gamemode", mode)
			}
		}
		if cfg.ForceGamemode != nil {
			patch.Set("", "force_gamemode", *cfg.ForceGamemode)
		}
		if cfg.Hardcore != nil {
			patch.Set("", "hardcore", *cfg.Hardcore)
		}
		if cfg.Seed != nil && strings.TrimSpace(*cfg.Seed) != "" {
			patch.Set("", "seed", strings.TrimSpace(*cfg.Seed))
		}
		if cfg.AllowNether != nil {
			patch.Set("", "allow_nether", *cfg.AllowNether)
		}
		if cfg.EnableWhitelist != nil {
			patch.Set("", "white_list", *cfg.EnableWhitelist)
		}
		if cfg.EnforceWhitelist != nil {
			patch.Set("", "enforce_whitelist", *cfg.EnforceWhitelist)
		}
		if cfg.AllowFlight != nil {
			patch.Set("", "allow_flight", *cfg.AllowFlight)
		}
		if cfg.SpawnProtection != nil && *cfg.SpawnProtection >= 0 {
			patch.Set("", "spawn_protection", int64(*cfg.SpawnProtection))
		}
		if cfg.OpPermissionLevel != nil {
			patch.Set("", "op_permission_level", int64(clampInt(int(*cfg.OpPermissionLevel), 0, 4)))
		}
		if cfg.AcceptsTransfers != nil {
			patch.Set("", "accepts_transfers", *cfg.AcceptsTransfers)
		} else if len(server.ProxyHostnames) > 0 && server.ProxyListenerId != "" {
			patch.Set("", "accepts_transfers", true)
		}
		if cfg.LogIps != nil {
			patch.Set("", "scrub_ips", !*cfg.LogIps)
		}

		// Java networking compression & authentication options
		if cfg.NetworkCompressionThreshold != nil {
			if *cfg.NetworkCompressionThreshold < 0 {
				patch.Set("networking.java.compression", "enabled", false)
			} else {
				patch.Set("networking.java.compression", "enabled", true)
				patch.Set("networking.java.compression", "threshold", int64(*cfg.NetworkCompressionThreshold))
			}
		}
		if cfg.PreventProxyConnections != nil {
			patch.Set("networking.java.authentication", "prevent_proxy_connections", *cfg.PreventProxyConnections)
		}

		// Server links (bug report URL)
		if link := strVal(cfg.BugReportLink); link != "" {
			patch.Set("server_links", "enabled", true)
			patch.Set("server_links", "bug_report", link)
		}

		// PVP section
		if cfg.Pvp != nil {
			patch.Set("pvp", "enabled", *cfg.Pvp)
		}

		// Query section
		if cfg.EnableQuery != nil {
			patch.Set("networking.query", "enabled", *cfg.EnableQuery)
			if cfg.QueryPort != nil && *cfg.QueryPort > 0 {
				queryPort = int(*cfg.QueryPort)
				patch.Set("networking.query", "address", net.JoinHostPort("0.0.0.0", strconv.Itoa(queryPort)))
			}
		}

		// Resource pack (Java)
		if rpURL := strVal(cfg.ResourcePack); rpURL != "" {
			patch.Set("resource_pack.java", "enabled", true)
			patch.Set("resource_pack.java", "url", rpURL)
			if sha := strVal(cfg.ResourcePackSha1); sha != "" {
				patch.Set("resource_pack.java", "sha1", sha)
			}
			if prompt := strVal(cfg.ResourcePackPrompt); prompt != "" {
				patch.Set("resource_pack.java", "prompt_message", prompt)
			}
			if cfg.ResourcePackEnforce != nil {
				patch.Set("resource_pack.java", "force", *cfg.ResourcePackEnforce)
			}
		}

		// Commands section: enable stdin console and disable TTY readline warning inside containers
		patch.Set("commands", "use_console", true)
		patch.Set("commands", "use_tty", false)
		if cfg.BroadcastConsoleToOps != nil {
			patch.Set("commands", "broadcast_console_to_ops", *cfg.BroadcastConsoleToOps)
		}
	} else {
		if server.MaxPlayers > 0 {
			patch.Set("networking.java", "max_players", int64(server.MaxPlayers))
		}
		if _, exists := existingJava["online_mode"]; !exists {
			patch.Set("networking.java", "online_mode", true)
			patch.Set("networking.java", "encryption", true)
		}
		patch.Set("commands", "use_console", true)
		patch.Set("commands", "use_tty", false)
	}

	// Safe plugin default: disable hot_reload unless explicitly configured by admin
	if _, exists := existingPlugins["hot_reload"]; !exists {
		patch.Set("plugins", "hot_reload", false)
	}

	// Loopback-only MSMP management server owned by panel when agent is enabled
	agentEnabled := cfg == nil || cfg.EnableAgent == nil || *cfg.EnableAgent
	if agentEnabled {
		secret, _ := existingMgmt["secret"].(string)
		if secret == "" {
			secret = generateManagementSecret()
		}
		mgmtPort := pickPumpkinManagementPort(existingMgmt, inContainerPort, queryPort)
		patch.Set("networking.management", "enabled", true)
		patch.Set("networking.management", "address", net.JoinHostPort("127.0.0.1", strconv.Itoa(mgmtPort)))
		patch.Set("networking.management", "secret", secret)
		patch.Set("networking.management", "allowed_origins", []string{"http://127.0.0.1"})
		if cfg != nil && cfg.StatusHeartbeatInterval != nil && *cfg.StatusHeartbeatInterval >= 0 {
			patch.Set("networking.management", "status_heartbeat_interval", int64(*cfg.StatusHeartbeatInterval))
		}
	} else {
		patch.Set("networking.management", "enabled", false)
	}

	// Point Pumpkin at server-icon.png when present
	if fileExists(filepath.Join(server.DataPath, "server-icon.png")) {
		patch.Set("", "use_favicon", true)
		patch.Set("", "favicon_path", "server-icon.png")
	}

	patched, err := patch.Apply(existingRaw)
	if err != nil {
		return fmt.Errorf("failed to patch %s: %w", pumpkinConfigFile, err)
	}
	// Owner-only 0600 because pumpkin.toml contains the MSMP bearer secret
	if err := files.WriteFileUnder(server.DataPath, pumpkinConfigFile, patched, 0600); err != nil {
		return err
	}
	if root, err := os.OpenRoot(server.DataPath); err == nil {
		defer root.Close()
		if f, err := root.OpenFile(pumpkinConfigFile, os.O_RDONLY, 0); err == nil {
			_ = f.Chmod(0600)
			_ = f.Close()
		}
	}
	return nil
}

// ReadServerProperties extracts live pumpkin.toml fields into standard
// server.properties keys so the Properties UI shows real defaults.
// Management secrets are intentionally omitted so they are never exposed via the UI.
func (PumpkinAdapter) ReadServerProperties(dataPath string) minecraft.PropertiesFile {
	f, info, err := files.OpenFileUnder(dataPath, pumpkinConfigFile)
	if err != nil || !info.Mode().IsRegular() {
		if f != nil {
			f.Close()
		}
		return nil
	}
	defer f.Close()

	var root map[string]any
	if err := toml.NewDecoder(io.LimitReader(f, maxPumpkinConfigBytes)).Decode(&root); err != nil {
		return nil
	}

	out := minecraft.PropertiesFile{}
	setStr := func(k string, v any) {
		switch x := v.(type) {
		case string:
			if x != "" {
				out[k] = x
			}
		case bool:
			out[k] = strconv.FormatBool(x)
		case int64:
			out[k] = strconv.FormatInt(x, 10)
		}
	}

	setStr("level-name", root["default_level_name"])
	if s, ok := root["default_difficulty"].(string); ok && s != "" {
		out["difficulty"] = strings.ToLower(s)
	}
	if s, ok := root["default_gamemode"].(string); ok && s != "" {
		out["gamemode"] = strings.ToLower(s)
	}
	setStr("force-gamemode", root["force_gamemode"])
	setStr("hardcore", root["hardcore"])
	setStr("level-seed", root["seed"])
	setStr("allow-nether", root["allow_nether"])
	setStr("white-list", root["white_list"])
	setStr("enforce-whitelist", root["enforce_whitelist"])
	setStr("allow-flight", root["allow_flight"])
	setStr("spawn-protection", root["spawn_protection"])
	setStr("op-permission-level", root["op_permission_level"])
	setStr("accepts-transfers", root["accepts_transfers"])
	if scrub, ok := root["scrub_ips"].(bool); ok {
		out["log-ips"] = strconv.FormatBool(!scrub)
	}

	if pvp := subTable(root, "pvp"); pvp != nil {
		setStr("pvp", pvp["enabled"])
	}
	if cmds := subTable(root, "commands"); cmds != nil {
		setStr("broadcast-console-to-ops", cmds["broadcast_console_to_ops"])
	}
	if links := subTable(root, "server_links"); links != nil {
		setStr("bug-report-link", links["bug_report"])
	}
	if netTbl := subTable(root, "networking"); netTbl != nil {
		if java := subTable(netTbl, "java"); java != nil {
			setStr("max-players", java["max_players"])
			setStr("online-mode", java["online_mode"])
			setStr("motd", java["motd"])
			setStr("view-distance", java["view_distance"])
			setStr("simulation-distance", java["simulation_distance"])
			if comp := subTable(java, "compression"); comp != nil {
				if enabled, ok := comp["enabled"].(bool); ok && !enabled {
					out["network-compression-threshold"] = "-1"
				} else {
					setStr("network-compression-threshold", comp["threshold"])
				}
			}
			if auth := subTable(java, "authentication"); auth != nil {
				setStr("prevent-proxy-connections", auth["prevent_proxy_connections"])
			}
		}
		if query := subTable(netTbl, "query"); query != nil {
			setStr("enable-query", query["enabled"])
			if addr, ok := query["address"].(string); ok {
				if _, port, err := net.SplitHostPort(addr); err == nil && port != "" {
					out["query.port"] = port
				}
			}
		}
		if mgmt := subTable(netTbl, "management"); mgmt != nil {
			setStr("management-server-enabled", mgmt["enabled"])
			setStr("status-heartbeat-interval", mgmt["status_heartbeat_interval"])
			// Deliberately do not expose management.secret via ReadServerProperties
		}
	}
	if rp := subTable(subTable(root, "resource_pack"), "java"); rp != nil {
		setStr("resource-pack", rp["url"])
		setStr("resource-pack-sha1", rp["sha1"])
		setStr("resource-pack-prompt", rp["prompt_message"])
		setStr("require-resource-pack", rp["force"])
	}
	return out
}

func (PumpkinAdapter) NewHelpCaptureMatcher() LineMatcher {
	return mcconsole.NewPumpkinHelpMatcher()
}

func subTable(parent map[string]any, key string) map[string]any {
	if parent == nil {
		return nil
	}
	tbl, _ := parent[key].(map[string]any)
	return tbl
}

func pickPumpkinManagementPort(existingMgmt map[string]any, gamePort, queryPort int) int {
	taken := map[int]bool{
		gamePort:  true,
		queryPort: true,
	}
	if addr, ok := existingMgmt["address"].(string); ok {
		if host, portStr, err := net.SplitHostPort(addr); err == nil && (host == "127.0.0.1" || host == "localhost") {
			if p, err := strconv.Atoi(portStr); err == nil && p >= 25580 && p <= 25589 && !taken[p] {
				return p
			}
		}
	}
	for port := 25580; port <= 25589; port++ {
		if !taken[port] {
			return port
		}
	}
	return 25590
}

func clampInt(v, lo, hi int) int {
	if v < lo {
		return lo
	}
	if v > hi {
		return hi
	}
	return v
}

func fileExists(path string) bool {
	info, err := os.Stat(path)
	return err == nil && !info.IsDir()
}

// Maps DiscoPanel difficulty values to Pumpkin's PascalCase serde Difficulty enum
func pumpkinDifficulty(raw string) (string, bool) {
	switch strings.ToLower(strings.TrimSpace(raw)) {
	case "peaceful", "0":
		return "Peaceful", true
	case "easy", "1":
		return "Easy", true
	case "normal", "2":
		return "Normal", true
	case "hard", "3":
		return "Hard", true
	default:
		return "", false
	}
}

// Maps DiscoPanel gamemode values to Pumpkin's PascalCase serde GameMode enum
func pumpkinGameMode(raw string) (string, bool) {
	switch strings.ToLower(strings.TrimSpace(raw)) {
	case "survival", "0":
		return "Survival", true
	case "creative", "1":
		return "Creative", true
	case "adventure", "2":
		return "Adventure", true
	case "spectator", "3":
		return "Spectator", true
	default:
		return "", false
	}
}
