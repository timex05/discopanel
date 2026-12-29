package provisioner

import (
	"bytes"
	"context"
	"crypto/md5"
	"encoding/json"
	"errors"
	"fmt"
	"image"
	_ "image/gif"
	_ "image/jpeg"
	"image/png"
	"io"
	"io/fs"
	"net/http"
	"net/url"
	"strings"
	"time"

	_ "golang.org/x/image/webp"

	"github.com/discohaus/discopanel/internal/adapter"
	storage "github.com/discohaus/discopanel/internal/db"
	"github.com/discohaus/discopanel/internal/netguard"
	"github.com/discohaus/discopanel/pkg/files"
	"github.com/discohaus/discopanel/pkg/hub"
	v1 "github.com/discohaus/discopanel/pkg/proto/discopanel/v1"
)

// Writes panel-managed config files and installs configured Modrinth mods
func (p *Provisioner) applyConfigFiles(ctx context.Context, server *v1.Server, cfg *v1.ServerProperties, mcVersion string, force bool) error {
	runtimeProfile := adapter.RuntimeFor(server.ModLoader)
	configStore := adapter.ConfigFor(server.ModLoader)

	// Install server icon first so adapters like Pumpkin can detect and reference server-icon.png
	if err := p.writeServerIcon(ctx, server, cfg); err != nil {
		p.progress(server, "warning: failed to install server icon: %v", err)
	}
	if err := p.writeServerProperties(server, cfg, mcVersion); err != nil {
		return err
	}
	if runtimeProfile.RequiresEULA() {
		if err := p.writeEULA(server); err != nil {
			return err
		}
	}
	if err := p.writeLoaderConfig(server); err != nil {
		return err
	}
	if err := p.writePlayerListFile(ctx, server, cfg, configStore.OpsFilePath(), strVal(cfg.Ops), true, false); err != nil {
		p.progress(server, "warning: failed to write %s: %v", configStore.OpsFilePath(), err)
	}
	overwriteWhitelist := boolVal(cfg.OverrideWhitelist)
	if err := p.writePlayerListFile(ctx, server, cfg, configStore.WhitelistFilePath(), strVal(cfg.Whitelist), false, overwriteWhitelist); err != nil {
		p.progress(server, "warning: failed to write %s: %v", configStore.WhitelistFilePath(), err)
	}
	if runtimeProfile.SupportsModrinthAutoInstall() {
		if err := p.installModrinthProjects(ctx, server, cfg, mcVersion, force); err != nil {
			return err
		}
	}
	return nil
}

// Writes the loader-managed server config file via the loader's config store
func (p *Provisioner) writeServerProperties(server *v1.Server, cfg *v1.ServerProperties, mcVersion string) error {
	return adapter.ConfigFor(server.ModLoader).WriteServerConfig(server, cfg, storage.InContainerPort(server), mcVersion)
}

// Writes accepted eula.txt after Ensure verifies EULA acceptance
func (p *Provisioner) writeEULA(server *v1.Server) error {
	content := "# Accepted via DiscoPanel\neula=true\n"
	return files.WriteFileUnder(server.DataPath, "eula.txt", []byte(content), 0644)
}

// Downloads and converts the configured icon to 64x64 PNG
func (p *Provisioner) writeServerIcon(ctx context.Context, server *v1.Server, cfg *v1.ServerProperties) error {
	iconURL := strVal(cfg.Icon)
	if iconURL == "" {
		return nil
	}
	if !boolVal(cfg.OverrideIcon) {
		if f, _, err := files.OpenFileUnder(server.DataPath, "server-icon.png"); err == nil {
			f.Close()
			return nil
		}
	}

	iconPNG, err := FetchServerIcon(ctx, p.cfg.Server.UserAgent, iconURL)
	if err != nil {
		return err
	}
	return files.WriteFileUnder(server.DataPath, "server-icon.png", iconPNG, 0644)
}

// Maximum allowed source icon size in bytes
const MaxIconBytes = 4 << 20

// Maximum decoded pixel count for server icons
const MaxIconPixels = 16 << 20

// Guarded HTTP client for fetching server icons
var iconClient = &http.Client{
	Timeout:   15 * time.Second,
	Transport: netguard.NewTransport(false),
}

// Downloads and converts an image to 64x64 PNG
func FetchServerIcon(ctx context.Context, userAgent, iconURL string) ([]byte, error) {
	u, err := url.Parse(strings.TrimSpace(iconURL))
	if err != nil || (u.Scheme != "http" && u.Scheme != "https") || u.Host == "" {
		return nil, fmt.Errorf("icon URL must use http or https")
	}

	req, err := http.NewRequestWithContext(ctx, http.MethodGet, u.String(), nil)
	if err != nil {
		return nil, err
	}
	if userAgent != "" {
		req.Header.Set("User-Agent", userAgent)
	}

	resp, err := iconClient.Do(req)
	if err != nil {
		return nil, err
	}
	defer resp.Body.Close()

	if resp.StatusCode < 200 || resp.StatusCode >= 300 {
		return nil, fmt.Errorf("icon download failed with status %d", resp.StatusCode)
	}
	if resp.ContentLength > MaxIconBytes {
		return nil, fmt.Errorf("icon is larger than %d MB", MaxIconBytes>>20)
	}

	body, err := io.ReadAll(io.LimitReader(resp.Body, MaxIconBytes+1))
	if err != nil {
		return nil, err
	}
	if int64(len(body)) > MaxIconBytes {
		return nil, fmt.Errorf("icon is larger than %d MB", MaxIconBytes>>20)
	}
	return ConvertServerIcon(body)
}

// Decodes and resizes an image to 64x64 PNG
func ConvertServerIcon(data []byte) ([]byte, error) {
	// Check image dimensions before decode to block image bombs
	cfg, _, err := image.DecodeConfig(bytes.NewReader(data))
	if err != nil {
		return nil, fmt.Errorf("unsupported icon image: %w", err)
	}
	if cfg.Width <= 0 || cfg.Height <= 0 || int64(cfg.Width)*int64(cfg.Height) > MaxIconPixels {
		return nil, fmt.Errorf("icon image is %dx%d, larger than %d megapixels", cfg.Width, cfg.Height, MaxIconPixels>>20)
	}
	img, _, err := image.Decode(bytes.NewReader(data))
	if err != nil {
		return nil, fmt.Errorf("unsupported icon image: %w", err)
	}
	img = scaleTo64(img)
	var buf bytes.Buffer
	if err := png.Encode(&buf, img); err != nil {
		return nil, err
	}
	return buf.Bytes(), nil
}

// Nearest-neighbor scales an image to 64x64
func scaleTo64(src image.Image) image.Image {
	const size = 64
	bounds := src.Bounds()
	if bounds.Dx() == size && bounds.Dy() == size {
		return src
	}
	dst := image.NewRGBA(image.Rect(0, 0, size, size))
	for y := 0; y < size; y++ {
		for x := 0; x < size; x++ {
			srcX := bounds.Min.X + x*bounds.Dx()/size
			srcY := bounds.Min.Y + y*bounds.Dy()/size
			dst.Set(x, y, src.At(srcX, srcY))
		}
	}
	return dst
}

// Single ops.json or whitelist.json player entry
type playerEntry struct {
	UUID                string `json:"uuid"`
	Name                string `json:"name"`
	Level               int    `json:"level,omitempty"`
	BypassesPlayerLimit bool   `json:"bypassesPlayerLimit,omitempty"`
}

// Resolves names to UUIDs and merges into list file
func (p *Provisioner) writePlayerListFile(ctx context.Context, server *v1.Server, cfg *v1.ServerProperties, filename, list string, isOps bool, overwrite bool) error {
	names := splitList(list)
	if len(names) == 0 && !overwrite {
		return nil
	}

	entries := []playerEntry{}
	if !overwrite {
		f, info, err := files.OpenFileUnder(server.DataPath, filename)
		if err == nil {
			if !info.Mode().IsRegular() {
				f.Close()
				return fmt.Errorf("existing %s is not a regular file", filename)
			}
			data, rerr := io.ReadAll(io.LimitReader(f, 10<<20))
			f.Close()
			if rerr != nil {
				return rerr
			}
			// Fail instead of overwriting corrupt player list JSON
			if err := json.Unmarshal(data, &entries); err != nil {
				return fmt.Errorf("existing %s is not valid JSON, fix or remove it: %w", filename, err)
			}
		} else if !errors.Is(err, fs.ErrNotExist) {
			return err
		}
	}

	known := map[string]bool{}
	for _, e := range entries {
		known[strings.ToLower(e.Name)] = true
	}

	onlineMode := cfg.OnlineMode == nil || *cfg.OnlineMode
	for _, name := range names {
		if known[strings.ToLower(name)] {
			continue
		}
		entry := playerEntry{Name: name}
		if isUUID(name) {
			entry.UUID = name
			entry.Name = ""
		} else {
			uuid, err := p.resolvePlayerUUID(ctx, name, onlineMode)
			if err != nil {
				p.progress(server, "warning: could not resolve player %q: %v", name, err)
				continue
			}
			entry.UUID = uuid
		}
		if isOps {
			entry.Level = 4
		}
		entries = append(entries, entry)
		known[strings.ToLower(name)] = true
	}

	data, err := json.MarshalIndent(entries, "", "  ")
	if err != nil {
		return err
	}
	return files.WriteFileUnder(server.DataPath, filename, data, 0644)
}

func isUUID(s string) bool {
	if len(s) != 36 {
		return false
	}
	for i, r := range s {
		switch i {
		case 8, 13, 18, 23:
			if r != '-' {
				return false
			}
		default:
			if !((r >= '0' && r <= '9') || (r >= 'a' && r <= 'f') || (r >= 'A' && r <= 'F')) {
				return false
			}
		}
	}
	return true
}

// Resolves username to UUID via Mojang or offline mode
func (p *Provisioner) resolvePlayerUUID(ctx context.Context, name string, onlineMode bool) (string, error) {
	if !onlineMode {
		return offlineUUID(name), nil
	}

	var result struct {
		ID   string `json:"id"`
		Name string `json:"name"`
	}
	url := hub.MojangAPI() + "/users/profiles/minecraft/" + name
	if err := p.getJSON(ctx, url, &result); err != nil {
		return "", err
	}
	if len(result.ID) != 32 {
		return "", fmt.Errorf("unexpected profile response for %q", name)
	}
	id := result.ID
	return fmt.Sprintf("%s-%s-%s-%s-%s", id[0:8], id[8:12], id[12:16], id[16:20], id[20:32]), nil
}

// Computes offline-mode v3 UUID from player username
func offlineUUID(name string) string {
	sum := md5.Sum([]byte("OfflinePlayer:" + name))
	sum[6] = (sum[6] & 0x0f) | 0x30 // Version 3
	sum[8] = (sum[8] & 0x3f) | 0x80 // RFC 4122 variant
	return fmt.Sprintf("%x-%x-%x-%x-%x", sum[0:4], sum[4:6], sum[6:8], sum[8:10], sum[10:16])
}

// Splits comma or newline separated lists, preserving case
func splitList(s string) []string {
	var out []string
	for _, part := range strings.FieldsFunc(s, func(r rune) bool { return r == ',' || r == '\n' }) {
		if part = strings.TrimSpace(part); part != "" {
			out = append(out, part)
		}
	}
	return out
}
