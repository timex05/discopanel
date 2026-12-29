package services

import (
	"archive/zip"
	"context"
	"os"
	"path/filepath"
	"testing"

	"connectrpc.com/connect"
	"github.com/discohaus/discopanel/pkg/files"
	v1 "github.com/discohaus/discopanel/pkg/proto/discopanel/v1"
)

func TestValidateWASMHeader(t *testing.T) {
	dir := t.TempDir()

	validPath := filepath.Join(dir, "good.wasm")
	if err := os.WriteFile(validPath, []byte{0x00, 0x61, 0x73, 0x6d, 0x01, 0x00, 0x00, 0x00}, 0644); err != nil {
		t.Fatal(err)
	}
	if err := validateWASMHeader(validPath); err != nil {
		t.Fatalf("expected valid wasm header to pass, got %v", err)
	}

	elfPath := filepath.Join(dir, "fake.wasm")
	if err := os.WriteFile(elfPath, []byte{0x7f, 'E', 'L', 'F', 0x02}, 0644); err != nil {
		t.Fatal(err)
	}
	if err := validateWASMHeader(elfPath); err == nil {
		t.Fatal("expected ELF binary renamed to .wasm to be rejected")
	}

	shortPath := filepath.Join(dir, "short.wasm")
	if err := os.WriteFile(shortPath, []byte{0x00, 0x61}, 0644); err != nil {
		t.Fatal(err)
	}
	if err := validateWASMHeader(shortPath); err == nil {
		t.Fatal("expected truncated .wasm file to be rejected")
	}
}

func TestServerRelBlocksRuntimeStateDir(t *testing.T) {
	dataPath := t.TempDir()
	srv := &v1.Server{Id: "s1", DataPath: dataPath}

	blocked := []string{
		filepath.Join(dataPath, ".discopanel"),
		filepath.Join(dataPath, ".discopanel", "launch.json"),
		filepath.Join(dataPath, ".discopanel", "agent.json"),
		filepath.Join(dataPath, ".discopanel", "bin", "pumpkin"),
	}
	for _, full := range blocked {
		_, err := serverRel(srv, full)
		if err == nil {
			t.Errorf("expected %s to be blocked", full)
			continue
		}
		if connect.CodeOf(err) != connect.CodePermissionDenied {
			t.Errorf("expected CodePermissionDenied for %s, got %v", full, connect.CodeOf(err))
		}
	}

	allowed := filepath.Join(dataPath, "pumpkin.toml")
	rel, err := serverRel(srv, allowed)
	if err != nil || rel != "pumpkin.toml" {
		t.Fatalf("expected pumpkin.toml allowed, got rel=%q err=%v", rel, err)
	}
}

func TestArchivesExcludeAndSkipRuntimeState(t *testing.T) {
	dataPath := t.TempDir()
	if err := os.MkdirAll(filepath.Join(dataPath, ".discopanel", "bin"), 0755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(dataPath, ".discopanel", "agent.json"), []byte(`{"token":"secret"}`), 0600); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(dataPath, ".discopanel", "bin", "pumpkin"), []byte("bin"), 0555); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(dataPath, "pumpkin.toml"), []byte("seed = \"1\"\n"), 0600); err != nil {
		t.Fatal(err)
	}

	// Creating an archive of "." must omit .discopanel completely
	zipPath := filepath.Join(t.TempDir(), "backup.zip")
	if _, err := files.CreateZipArchive([]string{"."}, dataPath, zipPath, true); err != nil {
		t.Fatalf("CreateZipArchive failed: %v", err)
	}
	zr, err := zip.OpenReader(zipPath)
	if err != nil {
		t.Fatal(err)
	}
	defer zr.Close()
	sawConfig := false
	for _, f := range zr.File {
		if files.IsRuntimeStateRel(f.Name) {
			t.Fatalf("archive leaked runtime state entry: %s", f.Name)
		}
		if f.Name == "pumpkin.toml" {
			sawConfig = true
		}
	}
	if !sawConfig {
		t.Fatal("expected pumpkin.toml to be included in archive")
	}

	// Extracting a malicious archive with .discopanel/launch.json must not overwrite Runtime State
	evilZip := filepath.Join(dataPath, "restore.zip")
	zf, err := os.Create(evilZip)
	if err != nil {
		t.Fatal(err)
	}
	zw := zip.NewWriter(zf)
	w1, _ := zw.Create(".discopanel/agent.json")
	_, _ = w1.Write([]byte(`{"token":"pwned"}`))
	w2, _ := zw.Create("world/notes.txt")
	_, _ = w2.Write([]byte("hello"))
	_ = zw.Close()
	_ = zf.Close()

	if _, err := files.ExtractArchiveUnder(context.Background(), dataPath, "restore.zip", ".", nil); err != nil {
		t.Fatalf("ExtractArchiveUnder failed: %v", err)
	}
	gotAgent, err := os.ReadFile(filepath.Join(dataPath, ".discopanel", "agent.json"))
	if err != nil {
		t.Fatal(err)
	}
	if string(gotAgent) != `{"token":"secret"}` {
		t.Fatalf("archive extraction overwrote .discopanel/agent.json: %s", string(gotAgent))
	}
	if _, err := os.Stat(filepath.Join(dataPath, "world", "notes.txt")); err != nil {
		t.Fatalf("expected normal archive file world/notes.txt to extract: %v", err)
	}
}
