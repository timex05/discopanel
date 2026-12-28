package adapter

import (
	"context"
	"crypto/rand"
	"encoding/json"
	"fmt"
	"strconv"
	"strings"

	"github.com/discohaus/discopanel/pkg/files"
	"github.com/discohaus/discopanel/pkg/javaversions"
	"github.com/discohaus/discopanel/pkg/minecraft"
	v1 "github.com/discohaus/discopanel/pkg/proto/discopanel/v1"
	"github.com/discohaus/discopanel/pkg/protometa"
)

// JavaAdapter implements ServerAdapter for standard JVM-based Minecraft servers
// (Vanilla, Paper, Fabric, Forge, NeoForge, Quilt, Purpur, Folia, modpacks, etc.).
type JavaAdapter struct{}

var _ ServerAdapter = (*JavaAdapter)(nil)

func (JavaAdapter) IsNative() bool                    { return false }
func (JavaAdapter) RequiresEULA() bool                { return true }
func (JavaAdapter) RequiresJava() bool                { return true }
func (JavaAdapter) SupportsRCON() bool                { return true }
func (JavaAdapter) NeedsContainerStdin() bool         { return false }
func (JavaAdapter) SupportsCurseForgeModLookup() bool { return true }
func (JavaAdapter) SupportsModrinthAutoInstall() bool { return true }
func (JavaAdapter) DefaultMemoryMB() int32            { return 4096 }

func (JavaAdapter) IsCompatibleImageTag(tag string) bool {
	return !javaversions.IsNativeTag(tag)
}

func (JavaAdapter) ListVersions(_ context.Context) ([]*v1.MinecraftVersion, string, error) {
	allVersionIDs := minecraft.GetAllVersions()
	versions := make([]*v1.MinecraftVersion, 0, len(allVersionIDs))
	for _, versionID := range allVersionIDs {
		versionInfo, err := minecraft.GetVersionInfo(versionID)
		if err != nil {
			continue // Skip versions missing metadata
		}
		versions = append(versions, &v1.MinecraftVersion{
			Id:          versionInfo.ID,
			Type:        versionInfo.Type,
			ReleaseTime: versionInfo.ReleaseTime.Format("2006-01-02T15:04:05Z"),
			Url:         versionInfo.URL,
		})
	}

	latest, err := minecraft.GetLatestVersion()
	if err != nil {
		return nil, "", err
	}
	return versions, latest, nil
}

func (JavaAdapter) OpsFilePath() string       { return "ops.json" }
func (JavaAdapter) WhitelistFilePath() string { return "whitelist.json" }

// WriteServerConfig merges annotated fields and custom pairs into server.properties.
func (JavaAdapter) WriteServerConfig(server *v1.Server, cfg *v1.ServerProperties, inContainerPort int, mcVersion string) error {
	if cfg == nil {
		cfg = &v1.ServerProperties{}
	}
	// Refuse escaping symlinks before reading or writing server properties
	if _, err := files.ResolveUnder(server.DataPath, "server.properties"); err != nil {
		return err
	}
	if _, err := files.ResolveUnder(server.DataPath, "server.properties.tmp"); err != nil {
		return err
	}
	props := minecraft.PropertiesFile{}

	m := cfg.ProtoReflect()
	for _, pr := range protometa.Props(m.Descriptor()) {
		if pr.Meta.Prop == "" {
			continue
		}
		if value, set := protometa.ScalarString(m, pr.Field); set {
			props[pr.Meta.Prop] = value
		}
	}

	// Enable RCON by default for panel commands
	if _, ok := props["enable-rcon"]; !ok {
		props["enable-rcon"] = "true"
	}
	if _, ok := props["rcon.port"]; !ok {
		props["rcon.port"] = "25575"
	}
	// Set server port to match container binding
	props["server-port"] = strconv.Itoa(inContainerPort)

	// Enable transfer joins for proxied servers by default
	if _, ok := props["accepts-transfers"]; !ok && len(server.ProxyHostnames) > 0 && server.ProxyListenerId != "" {
		props["accepts-transfers"] = "true"
	}

	// Disable watchdog when autopause is enabled
	if _, ok := props["max-tick-time"]; !ok && boolVal(cfg.EnableAutopause) {
		props["max-tick-time"] = "-1"
	}

	// Configure loopback-only management server with persistent secret
	agentEnabled := cfg.EnableAgent == nil || *cfg.EnableAgent
	if minecraft.SupportsManagementProtocol(mcVersion) {
		if agentEnabled {
			secret := ""
			if existing, err := minecraft.LoadPropertiesFile(server.DataPath); err == nil {
				secret = existing["management-server-secret"]
			}
			if secret == "" {
				secret = generateManagementSecret()
			}
			props["management-server-enabled"] = "true"
			props["management-server-host"] = "127.0.0.1"
			props["management-server-port"] = strconv.Itoa(pickManagementPort(props))
			props["management-server-tls-enabled"] = "false"
			props["management-server-allowed-origins"] = "http://127.0.0.1"
			props["management-server-secret"] = secret
		} else {
			// Explicitly disable management server when agent is off
			props["management-server-enabled"] = "false"
		}
	}

	// Apply custom raw server.properties overrides
	for _, line := range strings.Split(strVal(cfg.CustomServerProperties), "\n") {
		line = strings.TrimSpace(line)
		if line == "" || strings.HasPrefix(line, "#") {
			continue
		}
		if k, v, ok := strings.Cut(line, "="); ok {
			// Prevent custom overrides from changing managed server-port
			if k = strings.TrimSpace(k); k != "server-port" {
				props[k] = strings.TrimSpace(v)
			}
		}
	}

	// Limbo parses several shared keys in its own formats
	if server.ModLoader == v1.ModLoader_MOD_LOADER_LIMBO {
		AdaptLimboProperties(props, server.DataPath)
	}

	if boolVal(cfg.ServerPropertiesEscapeUnicode) {
		for k, v := range props {
			props[k] = escapeUnicodeProperties(v)
		}
	}

	return minecraft.SavePropertiesFile(server.DataPath, props)
}

func (JavaAdapter) ReadServerProperties(dataPath string) minecraft.PropertiesFile {
	props, err := minecraft.LoadPropertiesFile(dataPath)
	if err != nil {
		return nil
	}
	return props
}

func (JavaAdapter) NewHelpCaptureMatcher() LineMatcher { return nil }
func (JavaAdapter) TPSProbe() *TPSProbeSpec            { return nil }

// Picks unused management port avoiding game and RCON ports
func pickManagementPort(props minecraft.PropertiesFile) int {
	taken := map[string]bool{
		props["server-port"]: true,
		props["rcon.port"]:   true,
		props["query.port"]:  true,
	}
	for port := 25580; port <= 25589; port++ {
		if !taken[strconv.Itoa(port)] {
			return port
		}
	}
	return 25590
}

// Allowed characters for Mojang management server secrets
const managementSecretAlphabet = "ABCDEFGHIJKLMNOPQRSTUVWXYZabcdefghijklmnopqrstuvwxyz0123456789"

// Generates the 40-character bearer secret for management server
func generateManagementSecret() string {
	raw := make([]byte, 40)
	if _, err := rand.Read(raw); err != nil {
		return ""
	}
	out := make([]byte, len(raw))
	for i, b := range raw {
		out[i] = managementSecretAlphabet[int(b)%len(managementSecretAlphabet)]
	}
	return string(out)
}

// Escapes non-ASCII runes as \uXXXX for legacy ISO-8859-1 readers
func escapeUnicodeProperties(s string) string {
	var b strings.Builder
	for _, r := range s {
		if r < 128 {
			b.WriteRune(r)
		} else {
			fmt.Fprintf(&b, "\\u%04X", r)
		}
	}
	return b.String()
}

func strVal(p *string) string {
	if p == nil {
		return ""
	}
	return *p
}

func boolVal(p *bool) bool {
	return p != nil && *p
}

// Schematic Limbo generates when the world has none
const limboDefaultSchematic = "spawn.schem"

// AdaptLimboProperties rewrites shared server.properties values into Limbo formats.
func AdaptLimboProperties(props minecraft.PropertiesFile, dataPath string) {
	existing, err := minecraft.LoadPropertiesFile(dataPath)
	if err != nil {
		existing = minecraft.PropertiesFile{}
	}

	level := props["level-name"]
	if level == "" {
		level = existing["level-name"]
	}
	props["level-name"] = LimboLevelName(level)

	// Limbo parses these values as JSON text components
	for _, key := range []string{"motd", "resource-pack-prompt"} {
		value, managed := props[key]
		if !managed {
			// Leave components Limbo or the admin already wrote
			value = existing[key]
			if strings.HasPrefix(value, "{") || strings.HasPrefix(value, "[") || strings.HasPrefix(value, `"`) {
				continue
			}
		}
		if value != "" {
			props[key] = LimboComponent(value)
		}
	}
}

// LimboLevelName pairs a Limbo world key with its schematic file.
func LimboLevelName(level string) string {
	name, schematic, _ := strings.Cut(level, ";")
	var key strings.Builder
	for _, r := range strings.ToLower(strings.TrimSpace(name)) {
		// World keys only allow lowercase resource characters
		if (r >= 'a' && r <= 'z') || (r >= '0' && r <= '9') || strings.ContainsRune("._-/", r) {
			key.WriteRune(r)
		} else {
			key.WriteRune('_')
		}
	}
	if key.Len() == 0 {
		key.WriteString("world")
	}
	if schematic = strings.TrimSpace(schematic); schematic == "" {
		schematic = limboDefaultSchematic
	}
	return key.String() + ";" + schematic
}

// LimboComponent converts plain text into the JSON component Limbo parses.
func LimboComponent(text string) string {
	component := strings.TrimSpace(text)
	if !(strings.HasPrefix(component, "{") || strings.HasPrefix(component, "[")) || !json.Valid([]byte(component)) {
		encoded, err := json.Marshal(map[string]string{"text": text})
		if err != nil {
			return ""
		}
		component = string(encoded)
	}
	// Java properties files treat backslashes as escapes
	return strings.ReplaceAll(component, `\`, `\\`)
}
