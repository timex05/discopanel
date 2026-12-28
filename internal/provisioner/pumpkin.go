package provisioner

import (
	"context"
	"fmt"
	"os"
	"runtime"

	"github.com/discohaus/discopanel/pkg/minecraft"
	v1 "github.com/discohaus/discopanel/pkg/proto/discopanel/v1"
	"github.com/discohaus/discopanel/pkg/runtimespec"
)

const pumpkinBinaryName = "pumpkin"

// Downloads the official Pumpkin Linux binary from GitHub releases and writes a native launch spec
func (p *Provisioner) installPumpkin(ctx context.Context, server *v1.Server) (*Result, error) {
	arch := runtime.GOARCH
	if p.docker != nil {
		if detected := p.docker.DaemonArchitecture(ctx); detected != "" {
			arch = detected
		}
	}

	dl, err := minecraft.ResolvePumpkinBinary(ctx, server.McVersion, arch)
	if err != nil {
		return nil, fmt.Errorf("failed to resolve Pumpkin release for %q (%s): %w", server.McVersion, arch, err)
	}

	var sum *checksum
	if dl.ChecksumsURL != "" {
		if body, cerr := p.getText(ctx, dl.ChecksumsURL); cerr == nil {
			if sha := minecraft.ParseSHA256Checksums(body, dl.AssetName); sha != "" {
				sum = &checksum{algo: "sha256", value: sha}
			}
		} else {
			p.log.Warn("provisioner: could not fetch Pumpkin checksums (%v), downloading without checksum verification", cerr)
		}
	}

	dest := joinData(server.DataPath, pumpkinBinaryName)
	p.progress(server, "downloading Pumpkin %s (%s)...", dl.TagName, dl.AssetName)
	if err := p.download(ctx, dl.DownloadURL, dest, sum, nil, p.reporter(server, dl.AssetName)); err != nil {
		return nil, fmt.Errorf("failed to download Pumpkin %s: %w", dl.TagName, err)
	}

	if err := os.Chmod(dest, 0755); err != nil {
		return nil, fmt.Errorf("failed to mark Pumpkin binary executable: %w", err)
	}

	spec := &v1.LaunchSpec{
		Kind:   v1.LaunchKind_LAUNCH_KIND_BINARY,
		Binary: pumpkinBinaryName,
	}
	return p.finishNativeLaunch(server, spec, v1.ModLoader_MOD_LOADER_PUMPKIN, dl.TagName, dl.TagName)
}

// Writes launch spec for a native non-Java server binary
func (p *Provisioner) finishNativeLaunch(server *v1.Server, spec *v1.LaunchSpec, loader v1.ModLoader, loaderVersion, mcVersion string) (*Result, error) {
	spec.Version = runtimespec.LaunchSpecVersion
	spec.Loader = loader
	spec.McVersion = mcVersion
	spec.JavaMajor = 0

	if !launchTargetExists(server.DataPath, spec) {
		return nil, fmt.Errorf("launch target %q missing after installation", launchTarget(spec))
	}
	if err := runtimespec.WriteLaunchSpec(server.DataPath, spec); err != nil {
		return nil, fmt.Errorf("failed to write launch spec: %w", err)
	}

	return &Result{
		Loader:        loader,
		LoaderVersion: loaderVersion,
		McVersion:     mcVersion,
		JavaMajor:     0,
	}, nil
}
