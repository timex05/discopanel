package docker

import (
	"testing"

	"github.com/discohaus/discopanel/pkg/javaversions"
	v1 "github.com/discohaus/discopanel/pkg/proto/discopanel/v1"
)

func TestDesiredImageNativeRuntime(t *testing.T) {
	c := &Client{config: ClientConfig{}}

	pumpkin := &v1.Server{
		ModLoader: v1.ModLoader_MOD_LOADER_PUMPKIN,
		McVersion: "0.3.1+26.4.1-26.70",
	}
	img, err := c.DesiredImage(pumpkin)
	if err != nil {
		t.Fatalf("DesiredImage(pumpkin) failed: %v", err)
	}
	want := DefaultRuntimeImage + ":" + javaversions.NativeTag
	if img != want {
		t.Fatalf("DesiredImage(pumpkin) = %q, want %q", img, want)
	}

	// Custom full override via docker.native_runtime_image
	custom := &Client{config: ClientConfig{NativeRuntimeImage: "ghcr.io/timex05/discoruntime:native"}}
	img, err = custom.DesiredImage(pumpkin)
	if err != nil {
		t.Fatalf("DesiredImage(custom native) failed: %v", err)
	}
	if img != "ghcr.io/timex05/discoruntime:native" {
		t.Fatalf("DesiredImage(custom native) = %q", img)
	}

	// Native tag must be recognized as valid and listed in RuntimeImages
	if !IsValidRuntimeTag(javaversions.NativeTag) {
		t.Fatal("expected native tag to be valid")
	}
	foundNative := false
	for _, entry := range RuntimeImages() {
		if entry.Tag == javaversions.NativeTag && entry.Native {
			foundNative = true
		}
	}
	if !foundNative {
		t.Fatal("RuntimeImages missing native entry")
	}
}
