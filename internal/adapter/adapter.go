// Package adapter encapsulates server-software differences behind focused
// capability interfaces so services only depend on the slice they need.
package adapter

import (
	"context"
	"sync"

	"github.com/discohaus/discopanel/pkg/minecraft"
	v1 "github.com/discohaus/discopanel/pkg/proto/discopanel/v1"
)

// LineMatcher decides whether a console log line belongs to a background capture
// and whether the capture is complete.
type LineMatcher = func(line string) (consume bool, done bool)

// RuntimeProfile describes container, JVM, protocol, and extension capabilities
// for a server software implementation.
type RuntimeProfile interface {
	IsNative() bool
	RequiresEULA() bool
	RequiresJava() bool
	SupportsRCON() bool
	NeedsContainerStdin() bool
	SupportsCurseForgeModLookup() bool
	SupportsModrinthAutoInstall() bool
	DefaultMemoryMB() int32
	IsCompatibleImageTag(tag string) bool
}

// ConfigStore reads and writes server configuration and player-list paths.
type ConfigStore interface {
	OpsFilePath() string
	WhitelistFilePath() string
	WriteServerConfig(server *v1.Server, cfg *v1.ServerProperties, inContainerPort int, mcVersion string) error
	ReadServerProperties(dataPath string) minecraft.PropertiesFile
}

// VersionCatalog provides the installable version list for a server software.
type VersionCatalog interface {
	ListVersions(ctx context.Context, includePrereleases bool) (versions []*v1.MinecraftVersion, latest string, err error)
}

// ConsoleCompletion supplies optional console output matchers for command completion.
type ConsoleCompletion interface {
	NewHelpCaptureMatcher() LineMatcher
}

// ServerAdapter composes all adapter facets for registration against a ModLoader.
type ServerAdapter interface {
	RuntimeProfile
	ConfigStore
	VersionCatalog
	ConsoleCompletion
}

var (
	mu             sync.RWMutex
	defaultAdapter ServerAdapter = &JavaAdapter{}
	adapters                     = map[v1.ModLoader]ServerAdapter{}
)

// Register associates a dedicated ServerAdapter with a ModLoader.
func Register(loader v1.ModLoader, a ServerAdapter) {
	if a == nil {
		return
	}
	mu.Lock()
	defer mu.Unlock()
	adapters[loader] = a
}

// For returns the full ServerAdapter for loader, falling back to the JVM adapter.
func For(loader v1.ModLoader) ServerAdapter {
	mu.RLock()
	a, ok := adapters[loader]
	mu.RUnlock()
	if ok && a != nil {
		return a
	}
	return defaultAdapter
}

// RuntimeFor returns the RuntimeProfile for loader.
func RuntimeFor(loader v1.ModLoader) RuntimeProfile { return For(loader) }

// ConfigFor returns the ConfigStore for loader.
func ConfigFor(loader v1.ModLoader) ConfigStore { return For(loader) }

// VersionsFor returns the VersionCatalog for loader.
func VersionsFor(loader v1.ModLoader) VersionCatalog { return For(loader) }

// CompletionFor returns the ConsoleCompletion facet for loader.
func CompletionFor(loader v1.ModLoader) ConsoleCompletion { return For(loader) }
