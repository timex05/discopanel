package adapter

import (
	"context"
	"errors"
	"fmt"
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

const pumpkinConfigFile = "pumpkin.toml"

func init() {
	Register(v1.ModLoader_MOD_LOADER_PUMPKIN, &PumpkinAdapter{})
}

// PumpkinAdapter translates DiscoPanel's server model to Pumpkin MC's native
// Rust runtime, TOML configuration, stdin console, and GitHub release catalog.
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

func (PumpkinAdapter) ListVersions(ctx context.Context) ([]*v1.MinecraftVersion, string, error) {
	pumpkinVersions, latest, err := minecraft.GetPumpkinVersions(ctx)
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

// WriteServerConfig merges DiscoPanel-managed settings into pumpkin.toml while
// preserving custom Pumpkin sections (e.g. [networking.bedrock], [plugins], [fun]).
func (PumpkinAdapter) WriteServerConfig(server *v1.Server, cfg *v1.ServerProperties, inContainerPort int, _ string) error {
	if _, err := files.ResolveUnder(server.DataPath, pumpkinConfigFile); err != nil {
		return err
	}

	root := map[string]any{}
	if f, info, err := files.OpenFileUnder(server.DataPath, pumpkinConfigFile); err == nil {
		defer f.Close()
		if !info.Mode().IsRegular() {
			return fmt.Errorf("existing %s is not a regular file", pumpkinConfigFile)
		}
		if err := toml.NewDecoder(f).Decode(&root); err != nil {
			return fmt.Errorf("existing %s is not valid TOML: %w", pumpkinConfigFile, err)
		}
	} else if !errors.Is(err, fs.ErrNotExist) {
		return err
	}

	// Networking -> Java Edition listener
	networking := ensureTable(root, "networking")
	javaNet := ensureTable(networking, "java")
	javaNet["enabled"] = true
	javaNet["address"] = fmt.Sprintf("0.0.0.0:%d", inContainerPort)

	if cfg != nil {
		if cfg.MaxPlayers != nil && *cfg.MaxPlayers > 0 {
			javaNet["max_players"] = int64(*cfg.MaxPlayers)
		} else if server.MaxPlayers > 0 {
			javaNet["max_players"] = int64(server.MaxPlayers)
		}

		if cfg.OnlineMode != nil {
			javaNet["online_mode"] = *cfg.OnlineMode
			// Pumpkin asserts encryption == true whenever online_mode == true
			if *cfg.OnlineMode {
				javaNet["encryption"] = true
			}
		} else if _, exists := javaNet["online_mode"]; !exists {
			javaNet["online_mode"] = true
			javaNet["encryption"] = true
		}

		if cfg.Motd != nil && *cfg.Motd != "" {
			javaNet["motd"] = *cfg.Motd
		}
		if cfg.ViewDistance != nil && *cfg.ViewDistance > 0 {
			javaNet["view_distance"] = int64(clampInt(int(*cfg.ViewDistance), 2, 64))
		}
		if cfg.SimulationDistance != nil && *cfg.SimulationDistance > 0 {
			javaNet["simulation_distance"] = int64(clampInt(int(*cfg.SimulationDistance), 2, 64))
		}

		// Basic root settings
		if cfg.Level != nil && strings.TrimSpace(*cfg.Level) != "" {
			root["default_level_name"] = strings.TrimSpace(*cfg.Level)
		}
		if cfg.Difficulty != nil {
			if diff, ok := pumpkinDifficulty(*cfg.Difficulty); ok {
				root["default_difficulty"] = diff
			}
		}
		if cfg.Mode != nil {
			if mode, ok := pumpkinGameMode(*cfg.Mode); ok {
				root["default_gamemode"] = mode
			}
		}
		if cfg.ForceGamemode != nil {
			root["force_gamemode"] = *cfg.ForceGamemode
		}
		if cfg.Hardcore != nil {
			root["hardcore"] = *cfg.Hardcore
		}
		if cfg.Seed != nil && strings.TrimSpace(*cfg.Seed) != "" {
			root["seed"] = strings.TrimSpace(*cfg.Seed)
		}
		if cfg.AllowNether != nil {
			root["allow_nether"] = *cfg.AllowNether
		}
		if cfg.EnableWhitelist != nil {
			root["white_list"] = *cfg.EnableWhitelist
		}
		if cfg.EnforceWhitelist != nil {
			root["enforce_whitelist"] = *cfg.EnforceWhitelist
		}
		if cfg.AllowFlight != nil {
			root["allow_flight"] = *cfg.AllowFlight
		}
		if cfg.SpawnProtection != nil && *cfg.SpawnProtection >= 0 {
			root["spawn_protection"] = int64(*cfg.SpawnProtection)
		}
		if cfg.OpPermissionLevel != nil {
			root["op_permission_level"] = int64(clampInt(int(*cfg.OpPermissionLevel), 0, 4))
		}
		if cfg.AcceptsTransfers != nil {
			root["accepts_transfers"] = *cfg.AcceptsTransfers
		} else if len(server.ProxyHostnames) > 0 && server.ProxyListenerId != "" {
			root["accepts_transfers"] = true
		}
		if cfg.LogIps != nil {
			root["scrub_ips"] = !*cfg.LogIps
		}

		// Java networking compression & authentication options
		if cfg.NetworkCompressionThreshold != nil {
			comp := ensureTable(javaNet, "compression")
			if *cfg.NetworkCompressionThreshold < 0 {
				comp["enabled"] = false
			} else {
				comp["enabled"] = true
				comp["threshold"] = int64(*cfg.NetworkCompressionThreshold)
			}
		}
		if cfg.PreventProxyConnections != nil {
			auth := ensureTable(javaNet, "authentication")
			auth["prevent_proxy_connections"] = *cfg.PreventProxyConnections
		}

		// Server links (bug report URL)
		if link := strVal(cfg.BugReportLink); link != "" {
			links := ensureTable(root, "server_links")
			links["enabled"] = true
			links["bug_report"] = link
		}

		// PVP section
		if cfg.Pvp != nil {
			pvp := ensureTable(root, "pvp")
			pvp["enabled"] = *cfg.Pvp
		}

		// Query section
		if cfg.EnableQuery != nil {
			query := ensureTable(networking, "query")
			query["enabled"] = *cfg.EnableQuery
			if cfg.QueryPort != nil && *cfg.QueryPort > 0 {
				query["address"] = net.JoinHostPort("0.0.0.0", strconv.Itoa(int(*cfg.QueryPort)))
			}
		}

		// Management server section
		if cfg.ManagementServerEnabled != nil || cfg.StatusHeartbeatInterval != nil {
			mgmt := ensureTable(networking, "management")
			if cfg.ManagementServerEnabled != nil {
				mgmt["enabled"] = *cfg.ManagementServerEnabled
			}
			host := strings.TrimSpace(strVal(cfg.ManagementServerHost))
			if host == "" {
				host = "127.0.0.1"
			}
			if cfg.ManagementServerPort != nil && *cfg.ManagementServerPort > 0 {
				mgmt["address"] = net.JoinHostPort(host, strconv.Itoa(int(*cfg.ManagementServerPort)))
			}
			if secret := strVal(cfg.ManagementServerSecret); secret != "" {
				mgmt["secret"] = secret
			}
			if origins := splitList(strVal(cfg.ManagementServerAllowedOrigins)); len(origins) > 0 {
				mgmt["allowed_origins"] = origins
			}
			if cfg.StatusHeartbeatInterval != nil && *cfg.StatusHeartbeatInterval >= 0 {
				mgmt["status_heartbeat_interval"] = int64(*cfg.StatusHeartbeatInterval)
			}
		}

		// Resource pack (Java)
		if rpURL := strVal(cfg.ResourcePack); rpURL != "" {
			rp := ensureTable(root, "resource_pack")
			rpJava := ensureTable(rp, "java")
			rpJava["enabled"] = true
			rpJava["url"] = rpURL
			if sha := strVal(cfg.ResourcePackSha1); sha != "" {
				rpJava["sha1"] = sha
			}
			if prompt := strVal(cfg.ResourcePackPrompt); prompt != "" {
				rpJava["prompt_message"] = prompt
			}
			if cfg.ResourcePackEnforce != nil {
				rpJava["force"] = *cfg.ResourcePackEnforce
			}
		}

		// Commands section: enable stdin console and disable TTY readline warning inside containers
		cmds := ensureTable(root, "commands")
		cmds["use_console"] = true
		cmds["use_tty"] = false
		if cfg.BroadcastConsoleToOps != nil {
			cmds["broadcast_console_to_ops"] = *cfg.BroadcastConsoleToOps
		}
	} else {
		if server.MaxPlayers > 0 {
			javaNet["max_players"] = int64(server.MaxPlayers)
		}
		cmds := ensureTable(root, "commands")
		cmds["use_console"] = true
		cmds["use_tty"] = false
	}

	// Point Pumpkin at server-icon.png when present
	if fileExists(filepath.Join(server.DataPath, "server-icon.png")) {
		root["use_favicon"] = true
		root["favicon_path"] = "server-icon.png"
	}

	encoded, err := toml.Marshal(root)
	if err != nil {
		return fmt.Errorf("failed to marshal %s: %w", pumpkinConfigFile, err)
	}
	return files.WriteFileUnder(server.DataPath, pumpkinConfigFile, encoded, 0644)
}

// ReadServerProperties extracts live pumpkin.toml fields into standard
// server.properties keys so the Properties UI shows real defaults.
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
	if err := toml.NewDecoder(f).Decode(&root); err != nil {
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
	sub := func(m map[string]any, key string) map[string]any {
		if m == nil {
			return nil
		}
		tbl, _ := m[key].(map[string]any)
		return tbl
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

	if pvp := sub(root, "pvp"); pvp != nil {
		setStr("pvp", pvp["enabled"])
	}
	if cmds := sub(root, "commands"); cmds != nil {
		setStr("broadcast-console-to-ops", cmds["broadcast_console_to_ops"])
	}
	if links := sub(root, "server_links"); links != nil {
		setStr("bug-report-link", links["bug_report"])
	}
	if netTbl := sub(root, "networking"); netTbl != nil {
		if java := sub(netTbl, "java"); java != nil {
			setStr("max-players", java["max_players"])
			setStr("online-mode", java["online_mode"])
			setStr("motd", java["motd"])
			setStr("view-distance", java["view_distance"])
			setStr("simulation-distance", java["simulation_distance"])
			if comp := sub(java, "compression"); comp != nil {
				if enabled, ok := comp["enabled"].(bool); ok && !enabled {
					out["network-compression-threshold"] = "-1"
				} else {
					setStr("network-compression-threshold", comp["threshold"])
				}
			}
			if auth := sub(java, "authentication"); auth != nil {
				setStr("prevent-proxy-connections", auth["prevent_proxy_connections"])
			}
		}
		if query := sub(netTbl, "query"); query != nil {
			setStr("enable-query", query["enabled"])
			if addr, ok := query["address"].(string); ok {
				if _, port, err := net.SplitHostPort(addr); err == nil && port != "" {
					out["query.port"] = port
				}
			}
		}
		if mgmt := sub(netTbl, "management"); mgmt != nil {
			setStr("management-server-enabled", mgmt["enabled"])
			setStr("status-heartbeat-interval", mgmt["status_heartbeat_interval"])
		}
	}
	if rp := sub(sub(root, "resource_pack"), "java"); rp != nil {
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

func (PumpkinAdapter) TPSProbe() *TPSProbeSpec {
	return &TPSProbeSpec{
		Command:    "tps",
		NewMatcher: mcconsole.NewPumpkinTPSMatcher,
		Parse:      mcconsole.ParsePumpkinTPS,
	}
}

func ensureTable(parent map[string]any, key string) map[string]any {
	if existing, ok := parent[key].(map[string]any); ok {
		return existing
	}
	tbl := map[string]any{}
	parent[key] = tbl
	return tbl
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

func splitList(raw string) []string {
	var out []string
	for _, f := range strings.FieldsFunc(raw, func(r rune) bool {
		return r == ',' || r == '\n' || r == '\r' || r == ';'
	}) {
		if f = strings.TrimSpace(f); f != "" {
			out = append(out, f)
		}
	}
	return out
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
