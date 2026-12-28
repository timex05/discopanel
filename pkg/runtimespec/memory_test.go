package runtimespec

import (
	"testing"

	v1 "github.com/discohaus/discopanel/pkg/proto/discopanel/v1"
)

func TestNormalizeServerMemoryNativeVsJava(t *testing.T) {
	pumpkin := &v1.Server{
		ModLoader: v1.ModLoader_MOD_LOADER_PUMPKIN,
		Memory:    512,
		MemoryMin: 256,
		MemoryMax: 384,
	}
	if err := NormalizeServerMemory(pumpkin); err != nil {
		t.Fatalf("NormalizeServerMemory(pumpkin 512MB) failed: %v", err)
	}
	if pumpkin.MemoryMin != 0 || pumpkin.MemoryMax != 0 {
		t.Fatalf("expected native heap limits cleared, got min=%d max=%d", pumpkin.MemoryMin, pumpkin.MemoryMax)
	}

	tooSmall := &v1.Server{
		ModLoader: v1.ModLoader_MOD_LOADER_PUMPKIN,
		Memory:    128,
	}
	if err := NormalizeServerMemory(tooSmall); err == nil {
		t.Fatal("expected error for native memory below 256 MB")
	}

	props := &v1.ServerProperties{}
	initVal, maxVal := "1024M", "2048M"
	props.InitMemory = &initVal
	props.MaxMemory = &maxVal
	SyncPropertiesMemory(props, pumpkin)
	if props.InitMemory != nil || props.MaxMemory != nil {
		t.Fatalf("expected SyncPropertiesMemory to clear JVM heap props for native server")
	}

	vanilla := &v1.Server{
		ModLoader: v1.ModLoader_MOD_LOADER_VANILLA,
		Memory:    2048,
	}
	if err := NormalizeServerMemory(vanilla); err != nil {
		t.Fatalf("NormalizeServerMemory(vanilla) failed: %v", err)
	}
	if vanilla.MemoryMin != 1024 || vanilla.MemoryMax != 1536 {
		t.Fatalf("unexpected Java heap defaults: min=%d max=%d", vanilla.MemoryMin, vanilla.MemoryMax)
	}
}
