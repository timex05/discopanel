package provisioner

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"runtime"
	"strings"

	"github.com/discohaus/discopanel/pkg/minecraft"
	v1 "github.com/discohaus/discopanel/pkg/proto/discopanel/v1"
	"github.com/discohaus/discopanel/pkg/runtimespec"
)

const (
	// Stored inside Runtime State so protectStateDir locks it root:root 0555 and FileService blocks edits.
	pumpkinBinaryRel       = ".discopanel/bin/pumpkin"
	legacyPumpkinBinaryRel = "pumpkin"
)

func (p *Provisioner) pumpkinTargetArch(ctx context.Context) string {
	arch := runtime.GOARCH
	if p.docker != nil {
		if detected := p.docker.DaemonArchitecture(ctx); detected != "" {
			arch = detected
		}
	}
	return arch
}

// Fetches and validates the expected SHA-256 digest for a resolved Pumpkin binary (fail-closed).
func (p *Provisioner) fetchPumpkinSHA256(ctx context.Context, dl *minecraft.PumpkinDownload) (string, error) {
	if dl.ChecksumsURL == "" {
		return "", fmt.Errorf("Pumpkin release %s does not publish checksums.sha256; refusing unverified binary download", dl.TagName)
	}
	body, err := p.getText(ctx, dl.ChecksumsURL)
	if err != nil {
		return "", fmt.Errorf("failed to fetch checksums.sha256 for Pumpkin %s: %w", dl.TagName, err)
	}
	sha := minecraft.ParseSHA256Checksums(body, dl.AssetName)
	if sha == "" {
		return "", fmt.Errorf("checksums.sha256 for Pumpkin %s does not contain an entry for %s", dl.TagName, dl.AssetName)
	}
	return sha, nil
}

// Reports whether an installed Pumpkin server needs re-provisioning because of a legacy
// binary location or a newer upstream digest on a rolling tag (e.g. nightly/latest).
func (p *Provisioner) needsPumpkinReinstall(ctx context.Context, server *v1.Server, spec *v1.LaunchSpec) bool {
	if spec == nil || spec.Kind != v1.LaunchKind_LAUNCH_KIND_BINARY || filepath.ToSlash(spec.Binary) != pumpkinBinaryRel {
		return true
	}
	if !minecraft.IsPumpkinRollingTag(server.McVersion) {
		return false
	}

	dl, err := minecraft.ResolvePumpkinBinary(ctx, server.McVersion, p.pumpkinTargetArch(ctx))
	if err != nil {
		p.log.Warn("provisioner: rolling Pumpkin check failed for %s (%v); keeping installed binary", server.McVersion, err)
		return false
	}
	wantSHA, err := p.fetchPumpkinSHA256(ctx, dl)
	if err != nil {
		p.log.Warn("provisioner: rolling Pumpkin checksum lookup failed for %s (%v); keeping installed binary", server.McVersion, err)
		return false
	}
	gotSHA, err := fileSHA256(joinData(server.DataPath, pumpkinBinaryRel))
	if err != nil {
		return true
	}
	return !strings.EqualFold(gotSHA, wantSHA)
}

// Downloads the official Pumpkin Linux binary from GitHub releases with fail-closed
// SHA-256 verification and writes a native launch spec under Runtime State.
func (p *Provisioner) installPumpkin(ctx context.Context, server *v1.Server) (*Result, error) {
	arch := p.pumpkinTargetArch(ctx)

	dl, err := minecraft.ResolvePumpkinBinary(ctx, server.McVersion, arch)
	if err != nil {
		return nil, fmt.Errorf("failed to resolve Pumpkin release for %q (%s): %w", server.McVersion, arch, err)
	}

	sha, err := p.fetchPumpkinSHA256(ctx, dl)
	if err != nil {
		return nil, err
	}
	sum := &checksum{algo: "sha256", value: sha}

	dest := joinData(server.DataPath, pumpkinBinaryRel)
	if err := os.MkdirAll(filepath.Dir(dest), 0755); err != nil {
		return nil, fmt.Errorf("failed to create runtime bin directory: %w", err)
	}

	p.progress(server, "downloading Pumpkin %s (%s)...", dl.TagName, dl.AssetName)
	if err := p.download(ctx, dl.DownloadURL, dest, sum, nil, p.reporter(server, dl.AssetName)); err != nil {
		return nil, fmt.Errorf("failed to download Pumpkin %s: %w", dl.TagName, err)
	}

	// Mark executable and read-only; container protectStateDir locks root:root 0555
	if err := os.Chmod(dest, 0555); err != nil {
		return nil, fmt.Errorf("failed to set Pumpkin binary permissions: %w", err)
	}

	// Clean up legacy /data/pumpkin binary from pre-hardening installs without following symlinks
	cleanupLegacyPumpkinBinary(server.DataPath)

	spec := &v1.LaunchSpec{
		Kind:   v1.LaunchKind_LAUNCH_KIND_BINARY,
		Binary: pumpkinBinaryRel,
	}
	return p.finishNativeLaunch(server, spec, v1.ModLoader_MOD_LOADER_PUMPKIN, dl.TagName, dl.TagName)
}

func cleanupLegacyPumpkinBinary(dataPath string) {
	legacy := joinData(dataPath, legacyPumpkinBinaryRel)
	info, err := os.Lstat(legacy)
	if err != nil || !info.Mode().IsRegular() {
		return
	}
	_ = os.Remove(legacy)
}

func fileSHA256(path string) (string, error) {
	f, err := os.Open(path)
	if err != nil {
		return "", err
	}
	defer f.Close()
	h := sha256.New()
	if _, err := io.Copy(h, f); err != nil {
		return "", err
	}
	return hex.EncodeToString(h.Sum(nil)), nil
}

// Writes launch spec for a native non-Java server binary
func (p *Provisioner) finishNativeLaunch(server *v1.Server, spec *v1.LaunchSpec, loader v1.ModLoader, loaderVersion, mcVersion string) (*Result, error) {
	if spec == nil || spec.Kind != v1.LaunchKind_LAUNCH_KIND_BINARY {
		return nil, errors.New("native servers require LAUNCH_KIND_BINARY")
	}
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
