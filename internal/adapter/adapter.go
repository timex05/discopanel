// Package adapter encapsulates loader-specific server behavior behind a single
// panel-side interface so services do not branch on individual mod loaders.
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

// TPSProbeSpec describes how to silently poll TPS/MSPT over console stdin when
// no runtime agent telemetry stream is connected.
type TPSProbeSpec struct {
	Command    string
	NewMatcher func() LineMatcher
	Parse      func(output string) (tps, mspt float64, ok bool)
}

// ServerAdapter isolates server-software differences (Java Minecraft vs native
// servers like Pumpkin) from Docker, provisioner, command, metrics, and RPC code.
type ServerAdapter interface {
	// Runtime & container capabilities
	IsNative() bool
	RequiresEULA() bool
	RequiresJava() bool
	SupportsRCON() bool
	NeedsContainerStdin() bool
	SupportsCurseForgeModLookup() bool
	SupportsModrinthAutoInstall() bool
	DefaultMemoryMB() int32
	IsCompatibleImageTag(tag string) bool

	// Version catalog shown in server creation and settings
	ListVersions(ctx context.Context) (versions []*v1.MinecraftVersion, latest string, err error)

	// Panel-managed configuration & player list paths
	OpsFilePath() string
	WhitelistFilePath() string
	WriteServerConfig(server *v1.Server, cfg *v1.ServerProperties, inContainerPort int, mcVersion string) error
	ReadServerProperties(dataPath string) minecraft.PropertiesFile

	// Console capture & telemetry hooks
	NewHelpCaptureMatcher() LineMatcher
	TPSProbe() *TPSProbeSpec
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

// For returns the ServerAdapter for loader, falling back to the standard Java adapter.
func For(loader v1.ModLoader) ServerAdapter {
	mu.RLock()
	a, ok := adapters[loader]
	mu.RUnlock()
	if ok && a != nil {
		return a
	}
	return defaultAdapter
}
