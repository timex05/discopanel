package minecraft

import (
	"crypto/sha256"
	_ "embed"
	"encoding/base64"
	"os"
	"path/filepath"
	"sync"
	"time"
)

//go:embed assets/avatar-64.png
var avatarPNG []byte

// Default avatar PNG encoded once as a data URI
var defaultFavicon = sync.OnceValue(func() string {
	return "data:image/png;base64," + base64.StdEncoding.EncodeToString(avatarPNG)
})

// Returns the default DiscoPanel server icon data URI
func DefaultFavicon() string {
	return defaultFavicon()
}

// Caches encoded server icons by file mtime and size
type FaviconCache struct {
	mu      sync.Mutex
	entries map[string]faviconEntry
}

type faviconEntry struct {
	modTime time.Time
	size    int64
	dataURI string
	version string
}

// Returns cached data URI for server-icon.png
func (c *FaviconCache) Get(key, dataPath string) string {
	uri, _ := c.GetVersioned(key, dataPath)
	return uri
}

// GetVersioned returns the data URI and a content identifier computed on cache misses.
func (c *FaviconCache) GetVersioned(key, dataPath string) (string, string) {
	if dataPath == "" {
		return "", ""
	}
	iconPath := filepath.Join(dataPath, "server-icon.png")
	info, err := os.Stat(iconPath)
	if err != nil {
		return "", ""
	}
	c.mu.Lock()
	defer c.mu.Unlock()
	if e, ok := c.entries[key]; ok && e.modTime.Equal(info.ModTime()) && e.size == info.Size() {
		return e.dataURI, e.version
	}
	data, err := os.ReadFile(iconPath)
	if err != nil {
		return "", ""
	}
	uri := "data:image/png;base64," + base64.StdEncoding.EncodeToString(data)
	if c.entries == nil {
		c.entries = make(map[string]faviconEntry)
	}
	hash := sha256.Sum256(data)
	version := base64.RawURLEncoding.EncodeToString(hash[:16])
	c.entries[key] = faviconEntry{modTime: info.ModTime(), size: info.Size(), dataURI: uri, version: version}
	return uri, version
}
