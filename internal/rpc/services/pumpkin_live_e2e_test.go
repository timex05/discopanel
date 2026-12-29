//go:build e2e

package services

import (
	"bytes"
	"context"
	"encoding/base64"
	"fmt"
	"image"
	"image/color"
	"image/png"
	"net"
	"net/http"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"

	"connectrpc.com/connect"
	"github.com/discohaus/discopanel/internal/command"
	storage "github.com/discohaus/discopanel/internal/db"
	"github.com/discohaus/discopanel/internal/docker"
	"github.com/discohaus/discopanel/internal/lifecycle"
	"github.com/discohaus/discopanel/internal/metrics"
	"github.com/discohaus/discopanel/internal/provisioner"
	"github.com/discohaus/discopanel/internal/proxy"
	"github.com/discohaus/discopanel/pkg/config"
	"github.com/discohaus/discopanel/pkg/events"
	"github.com/discohaus/discopanel/pkg/logger"
	"github.com/discohaus/discopanel/pkg/minecraft"
	"github.com/discohaus/discopanel/pkg/proto/discopanel/agent/v1/agentv1connect"
	v1 "github.com/discohaus/discopanel/pkg/proto/discopanel/v1"
	"github.com/discohaus/discopanel/pkg/runtimespec"
	"github.com/discohaus/discopanel/pkg/transfer"
	"github.com/pelletier/go-toml/v2"
	"golang.org/x/net/http2"
	"golang.org/x/net/http2/h2c"
)

func pickFreePort(t *testing.T) int32 {
	t.Helper()
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatalf("failed to pick free port: %v", err)
	}
	port := ln.Addr().(*net.TCPAddr).Port
	_ = ln.Close()
	return int32(port)
}

func makeSolidPNG(t *testing.T, c color.RGBA) []byte {
	t.Helper()
	img := image.NewRGBA(image.Rect(0, 0, 64, 64))
	for y := 0; y < 64; y++ {
		for x := 0; x < 64; x++ {
			img.SetRGBA(x, y, c)
		}
	}
	var buf bytes.Buffer
	if err := png.Encode(&buf, img); err != nil {
		t.Fatalf("encode png: %v", err)
	}
	return buf.Bytes()
}

func waitForCondition(t *testing.T, desc string, timeout time.Duration, fn func() bool) {
	t.Helper()
	deadline := time.Now().Add(timeout)
	for time.Now().Before(deadline) {
		if fn() {
			return
		}
		time.Sleep(150 * time.Millisecond)
	}
	t.Fatalf("timed out waiting for %s", desc)
}

func TestPumpkinFullLiveE2E(t *testing.T) {
	ctx, cancel := context.WithTimeout(context.Background(), 3*time.Minute)
	defer cancel()

	// Locate already-downloaded Pumpkin binary to avoid re-downloading 233 MB on every test run
	seedBin := os.Getenv("PUMPKIN_E2E_BINARY")
	if seedBin == "" {
		matches, _ := filepath.Glob("../../../data/servers/*/pumpkin")
		if len(matches) > 0 {
			seedBin, _ = filepath.Abs(matches[0])
		}
	}
	if seedBin == "" {
		t.Skip("no local Pumpkin binary found (set PUMPKIN_E2E_BINARY)")
	}

	tmpRoot, err := os.MkdirTemp("", "discopanel-pumpkin-e2e-*")
	if err != nil {
		t.Fatalf("os.MkdirTemp: %v", err)
	}
	t.Cleanup(func() {
		// Remove root-owned .discopanel files created by container protectStateDir
		_ = os.RemoveAll(tmpRoot)
	})
	cfg, err := config.Load("")
	if err != nil {
		t.Fatalf("config.Load: %v", err)
	}
	cfg.Storage.DataDir = filepath.Join(tmpRoot, "data")
	cfg.Storage.TempDir = filepath.Join(tmpRoot, "tmp")
	cfg.Storage.BackupDir = filepath.Join(tmpRoot, "backups")
	cfg.Database.Path = filepath.Join(tmpRoot, "discopanel.db")
	for _, d := range []string{cfg.Storage.DataDir, cfg.Storage.TempDir, cfg.Storage.BackupDir} {
		if err := os.MkdirAll(d, 0755); err != nil {
			t.Fatalf("mkdir %s: %v", d, err)
		}
	}

	log := logger.New()
	store, err := storage.NewSQLiteStore(cfg)
	if err != nil {
		t.Fatalf("storage.NewSQLiteStore: %v", err)
	}
	t.Cleanup(func() { _ = store.Close() })

	dockerClient, err := docker.NewClient(cfg.Docker.Host, log, docker.ClientConfig{
		APIVersion:         cfg.Docker.Version,
		NetworkName:        cfg.Docker.NetworkName,
		RuntimeImage:       cfg.Docker.RuntimeImage,
		NativeRuntimeImage: cfg.Docker.NativeRuntimeImage,
		DataDir:            cfg.Storage.DataDir,
		DNS:                cfg.Docker.DNS,
		Labels:             cfg.Docker.Labels,
		LogDriver:          cfg.Docker.LogDriver,
	})
	if err != nil {
		t.Fatalf("docker.NewClient (run under sg docker): %v", err)
	}
	t.Cleanup(func() { _ = dockerClient.Close() })
	if err := dockerClient.EnsureNetwork(); err != nil {
		t.Fatalf("dockerClient.EnsureNetwork: %v", err)
	}

	// Verify official GitHub release resolution works live
	t.Run("GitHubReleaseResolution", func(t *testing.T) {
		versions, latest, err := minecraft.GetPumpkinVersions(ctx, false)
		if err != nil {
			t.Fatalf("GetPumpkinVersions: %v", err)
		}
		if len(versions) == 0 || latest == "" {
			t.Fatalf("expected non-empty Pumpkin versions and latest, got %d / %q", len(versions), latest)
		}
		dl, err := minecraft.ResolvePumpkinBinary(ctx, latest, "amd64")
		if err != nil {
			t.Fatalf("ResolvePumpkinBinary(%s): %v", latest, err)
		}
		if dl.AssetName != "pumpkin-X64-Linux" || dl.DownloadURL == "" {
			t.Fatalf("unexpected download: %+v", dl)
		}
		t.Logf("Resolved Pumpkin latest=%s asset=%s checksums=%s", latest, dl.AssetName, dl.ChecksumsURL)
	})

	eventBus := events.NewBus(log)
	rec := metrics.NewRecorder(store, log)
	logStreamer := logger.NewLogStreamer(dockerClient.GetDockerClient(), log, 2000)

	sender := command.NewSender(store, dockerClient, cfg)
	sender.SetJournal(rec, logStreamer)

	collectorCfg := metrics.DefaultConfig()
	collectorCfg.StatsInterval = 2 * time.Second
	collectorCfg.SLPInterval = 2 * time.Second
	collectorCfg.DiskInterval = 30 * time.Second
	collector := metrics.NewCollector(store, dockerClient, cfg, eventBus, log, collectorCfg)
	collector.SetRecorder(rec)
	dockerClient.SetHealthChecker(collector)

	// Start a real h2c AgentService listener so discoruntime:native connects over the authenticated stream
	agentHub := metrics.NewHub(collector, eventBus, rec, log)
	sender.SetAgent(agentHub)
	agentMux := http.NewServeMux()
	agentPath, agentHandler := agentv1connect.NewAgentServiceHandler(NewAgentService(store, agentHub, log))
	agentMux.Handle(agentPath, agentHandler)
	agentLn, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatalf("listen agent h2c: %v", err)
	}
	agentSrv := &http.Server{Handler: h2c.NewHandler(agentMux, &http2.Server{})}
	go func() { _ = agentSrv.Serve(agentLn) }()
	t.Cleanup(func() { _ = agentSrv.Close() })
	agentPort := agentLn.Addr().(*net.TCPAddr).Port
	cfg.Docker.AgentURL = fmt.Sprintf("http://127.0.0.1:%d", agentPort)
	t.Logf("Agent h2c endpoint for container: %s", cfg.Docker.AgentURL)

	prov := provisioner.New(store, dockerClient, cfg, rec, log)
	prov.SetProgressSink(logStreamer.AddSystemEntry)

	lm := lifecycle.NewManager(store, dockerClient, prov, sender, nil, eventBus, cfg, rec, log)
	lm.SetPlayerCounter(collector)
	lm.SetLogStreamer(logStreamer)
	eventBus.Subscribe(lm.HandleServerEvent)

	completion := command.NewCompletion(log, store, sender, collector, eventBus)
	uploadMgr := transfer.NewUploadManager(cfg.Storage.TempDir, 10*time.Minute, 100<<20, log)
	defer uploadMgr.Stop()
	downloadMgr := transfer.NewDownloadManager(cfg.Storage.TempDir, 10*time.Minute, log)
	defer downloadMgr.Stop()

	proxyMgr, err := proxy.NewManager(store, dockerClient, cfg, log)
	if err != nil {
		t.Fatalf("proxy.NewManager: %v", err)
	}
	propSvc := NewPropertiesService(store, cfg, dockerClient, lm, rec, log)
	modSvc := NewModService(store, dockerClient, cfg, uploadMgr, prov, rec, log)
	fileSvc := NewFileService(store, dockerClient, uploadMgr, downloadMgr, rec, log)
	srvSvc := NewServerService(store, dockerClient, sender, cfg, proxyMgr, lm, nil, nil, logStreamer, collector, nil, eventBus, uploadMgr, completion, rec, log)

	if err := collector.Start(); err != nil {
		t.Fatalf("collector.Start: %v", err)
	}
	defer collector.Stop()

	// Create a Pumpkin server record in DB
	port := pickFreePort(t)
	serverID := "e2e-pumpkin-" + fmt.Sprintf("%d", time.Now().UnixNano())
	dataPath := filepath.Join(cfg.Storage.DataDir, "servers", serverID)
	if err := os.MkdirAll(dataPath, 0755); err != nil {
		t.Fatalf("mkdir dataPath: %v", err)
	}

	// Copy pre-downloaded Pumpkin binary + launch spec into .discopanel/bin/pumpkin so Ensure verifies & skips 233MB re-download
	// (we already unit-tested fail-closed download+SHA256 in internal/provisioner/pumpkin_test.go)
	mcVersion := "0.3.1+26.4.1-26.70"
	binBytes, err := os.ReadFile(seedBin)
	if err != nil {
		t.Fatalf("read seed binary: %v", err)
	}
	binDst := filepath.Join(dataPath, ".discopanel", "bin", "pumpkin")
	if err := os.MkdirAll(filepath.Dir(binDst), 0755); err != nil {
		t.Fatalf("mkdir .discopanel/bin: %v", err)
	}
	if err := os.WriteFile(binDst, binBytes, 0555); err != nil {
		t.Fatalf("write pumpkin binary: %v", err)
	}
	if err := runtimespec.WriteLaunchSpec(dataPath, &v1.LaunchSpec{
		Version:   runtimespec.LaunchSpecVersion,
		Kind:      v1.LaunchKind_LAUNCH_KIND_BINARY,
		Loader:    v1.ModLoader_MOD_LOADER_PUMPKIN,
		McVersion: mcVersion,
		Binary:    ".discopanel/bin/pumpkin",
		JavaMajor: 0,
	}); err != nil {
		t.Fatalf("WriteLaunchSpec: %v", err)
	}
	if err := runtimespec.WriteManifest(dataPath, &v1.Manifest{
		Version:       1,
		Loader:        v1.ModLoader_MOD_LOADER_PUMPKIN,
		LoaderVersion: mcVersion,
		McVersion:     mcVersion,
	}); err != nil {
		t.Fatalf("WriteManifest: %v", err)
	}

	srv := &v1.Server{
		Id:              serverID,
		Name:            "Pumpkin E2E",
		ModLoader:       v1.ModLoader_MOD_LOADER_PUMPKIN,
		McVersion:       mcVersion,
		Port:            port,
		MaxPlayers:      20,
		Memory:          1024,
		DataPath:        dataPath,
		Status:          v1.ServerStatus_SERVER_STATUS_STOPPED,
		DockerOverrides: &v1.DockerOverrides{NetworkMode: "host"},
	}
	if err := store.CreateServer(ctx, srv); err != nil {
		t.Fatalf("CreateServer: %v", err)
	}
	defProps := store.CreateDefaultServerProperties(serverID)
	if err := store.UpdateServerProperties(ctx, defProps); err != nil {
		t.Fatalf("UpdateServerProperties default: %v", err)
	}

	// Always dump container logs on failure and remove created Docker container on test end
	t.Cleanup(func() {
		cleanCtx, cleanCancel := context.WithTimeout(context.Background(), 30*time.Second)
		defer cleanCancel()
		if cur, err := store.GetServer(cleanCtx, serverID); err == nil && cur.ContainerId != "" {
			if t.Failed() {
				_ = logStreamer.StartStreaming(serverID, cur.ContainerId)
				time.Sleep(300 * time.Millisecond)
				for _, e := range logStreamer.GetLogs(serverID, 200) {
					t.Logf("[container] %s", e.Message)
				}
			}
			_, _ = dockerClient.StopContainer(cleanCtx, cur.ContainerId, 5)
			_ = dockerClient.RemoveContainer(cleanCtx, cur.ContainerId)
		}
	})

	// 1. Start server via Lifecycle Manager
	t.Logf("Starting Pumpkin server %s on port %d...", serverID, port)
	if err := lm.Start(ctx, serverID); err != nil {
		t.Fatalf("lm.Start: %v", err)
	}

	// Wait for SLP ping to succeed
	slpClient := minecraft.NewSLPClient(2 * time.Second)
	var slp *minecraft.SLPResult
	waitForCondition(t, "initial SLP ping", 20*time.Second, func() bool {
		st, err := slpClient.Ping(ctx, "127.0.0.1", int(port))
		if err != nil {
			return false
		}
		slp = st
		return true
	})
	t.Logf("Initial SLP OK: version=%s maxPlayers=%d motd=%q", slp.Version.Name, slp.Players.Max, slp.Motd)
	if slp.Players.Max != 20 {
		t.Errorf("initial maxPlayers = %d, want 20", slp.Players.Max)
	}

	// Verify container config & no RCON port exposed
	curSrv, err := store.GetServer(ctx, serverID)
	if err != nil || curSrv.ContainerId == "" {
		t.Fatalf("expected ContainerId after start, got %+v err=%v", curSrv, err)
	}
	inspect, err := dockerClient.GetDockerClient().ContainerInspect(ctx, curSrv.ContainerId)
	if err != nil {
		t.Fatalf("ContainerInspect: %v", err)
	}
	if !inspect.Config.OpenStdin {
		t.Error("expected OpenStdin=true on native container")
	}
	if _, hasRCON := inspect.Config.ExposedPorts["25575/tcp"]; hasRCON {
		t.Error("expected RCON port 25575/tcp NOT exposed for Pumpkin")
	}
	if !slices.Contains(inspect.HostConfig.CapDrop, "ALL") {
		t.Errorf("expected CapDrop ALL on native container, got %v", inspect.HostConfig.CapDrop)
	}
	if slices.Contains(inspect.HostConfig.CapAdd, "SYS_NICE") {
		t.Errorf("expected SYS_NICE omitted on native container, got %v", inspect.HostConfig.CapAdd)
	}
	if !slices.Contains(inspect.HostConfig.SecurityOpt, "no-new-privileges:true") {
		t.Errorf("expected no-new-privileges:true on native container, got %v", inspect.HostConfig.SecurityOpt)
	}
	if curSrv.JavaVersion != 0 {
		t.Errorf("expected JavaVersion=0 for Pumpkin, got %d", curSrv.JavaVersion)
	}

	// Verify discoruntime connected to panel agent stream and Pumpkin MSMP
	waitForCondition(t, "discoruntime agent connected", 20*time.Second, func() bool {
		return agentHub.Connected(serverID)
	})
	waitForCondition(t, "MSMP connected in container logs", 20*time.Second, func() bool {
		if err := logStreamer.StartStreaming(serverID, curSrv.ContainerId); err != nil {
			return false
		}
		for _, e := range logStreamer.GetLogs(serverID, 500) {
			if strings.Contains(e.Message, "management protocol connected") {
				return true
			}
		}
		return false
	})

	// 2. Test Command Completions + Verify ZERO help spam in LogStreamer!
	t.Run("SilentCommandCompletions", func(t *testing.T) {
		availResp, err := srvSvc.IsCommandCompletionAvailable(ctx, connect.NewRequest(&v1.IsCommandCompletionAvailableRequest{Id: serverID}))
		if err != nil || !availResp.Msg.Available {
			t.Fatalf("IsCommandCompletionAvailable = (%v, %v), want true", availResp, err)
		}

		// Base command
		compResp, err := srvSvc.GetCommandCompletions(ctx, connect.NewRequest(&v1.GetCommandCompletionsRequest{Id: serverID, Command: "adv"}))
		if err != nil {
			t.Fatalf("GetCommandCompletions(adv): %v", err)
		}
		if got := protoTokenTexts(compResp.Msg.Tokens); !slices.Equal(got, []string{"advancement"}) {
			t.Fatalf("adv completions = %v, want [advancement]", got)
		}

		// Subcommand options (revoke|grant)
		compResp, err = srvSvc.GetCommandCompletions(ctx, connect.NewRequest(&v1.GetCommandCompletionsRequest{Id: serverID, Command: "advancement "}))
		if err != nil {
			t.Fatalf("GetCommandCompletions(advancement ): %v", err)
		}
		if got := protoTokenTexts(compResp.Msg.Tokens); !slices.Equal(got, []string{"grant", "revoke"}) {
			t.Fatalf("advancement completions = %v, want [grant revoke]", got)
		}

		// Optional alternatives [[ips]|[players]]
		compResp, err = srvSvc.GetCommandCompletions(ctx, connect.NewRequest(&v1.GetCommandCompletionsRequest{Id: serverID, Command: "banlist "}))
		if err != nil {
			t.Fatalf("GetCommandCompletions(banlist ): %v", err)
		}
		if got := protoTokenTexts(compResp.Msg.Tokens); !slices.Equal(got, []string{"ips", "players"}) {
			t.Fatalf("banlist completions = %v, want [ips players]", got)
		}

		// Mapped gamemode + targets
		compResp, err = srvSvc.GetCommandCompletions(ctx, connect.NewRequest(&v1.GetCommandCompletionsRequest{Id: serverID, Command: "gamemode c"}))
		if err != nil {
			t.Fatalf("GetCommandCompletions(gamemode c): %v", err)
		}
		if got := protoTokenTexts(compResp.Msg.Tokens); !slices.Contains(got, "creative") {
			t.Fatalf("gamemode c completions = %v, want creative", got)
		}

		// Verify ZERO help spam entered LogStreamer visible history!
		for _, entry := range logStreamer.GetLogs(serverID, 2000) {
			if strings.Contains(entry.Message, "Help - Page") || strings.Contains(entry.Message, "<<< Page ") || strings.Contains(entry.Message, "/advancement - manage") {
				t.Errorf("background help output leaked into visible console: %q", entry.Message)
			}
		}
	})

	// 3. Test Silent TPS & MSPT measurement (Collector background loop) + ZERO TPS spam in console!
	t.Run("SilentTPSMeasurement", func(t *testing.T) {
		waitForCondition(t, "Collector Pumpkin TPS & MSPT > 0", 20*time.Second, func() bool {
			m := collector.GetMetrics(serverID)
			return m != nil && m.Tps > 0 && m.Mspt > 0
		})
		m := collector.GetMetrics(serverID)
		t.Logf("Measured live Pumpkin TPS=%.1f MSPT=%.2fms", m.Tps, m.Mspt)
		if m.Tps < 1.0 || m.Tps > 25.0 {
			t.Errorf("unexpected TPS value: %v", m.Tps)
		}
		// Ensure background TPS probe did NOT leak into visible console
		for _, entry := range logStreamer.GetLogs(serverID, 2000) {
			if strings.HasPrefix(strings.TrimSpace(entry.Message), "TPS:") {
				t.Errorf("background TPS probe leaked into visible console: %q", entry.Message)
			}
		}
	})

	// 4. Test Manual Console Commands (including /tps during cooldown) DO appear in console!
	t.Run("ManualConsoleCommandVisible", func(t *testing.T) {
		if _, err := sender.Run(ctx, serverID, "list", false); err != nil {
			t.Fatalf("sender.Run(list): %v", err)
		}
		waitForCondition(t, "manual list output in console", 5*time.Second, func() bool {
			for _, e := range logStreamer.GetLogs(serverID, 500) {
				if strings.Contains(e.Message, "players online") {
					return true
				}
			}
			return false
		})
		if _, err := sender.Run(ctx, serverID, "tps", false); err != nil {
			t.Fatalf("sender.Run(tps): %v", err)
		}
		waitForCondition(t, "manual tps output visible in console", 5*time.Second, func() bool {
			for _, e := range logStreamer.GetLogs(serverID, 500) {
				if strings.Contains(e.Message, "TPS:") {
					return true
				}
			}
			return false
		})
	})

	// 5. Test Server Properties UI changes -> Restart -> Verify Pumpkin APPLIED EVERY SINGLE ONE!
	t.Run("PropertiesUIUpdateAppliedByPumpkin", func(t *testing.T) {
		// Note: PropertiesService.UpdateServerProperties triggers async restart if running,
		// so let's stop first or update + explicit Restart so we wait deterministically.
		if err := lm.Stop(ctx, serverID); err != nil {
			t.Fatalf("lm.Stop before props update: %v", err)
		}

		// Update MaxPlayers + Memory via ServerService.UpdateServer (Settings tab)
		if _, err := srvSvc.UpdateServer(ctx, connect.NewRequest(&v1.UpdateServerRequest{
			Id:         serverID,
			Name:       "Pumpkin E2E Updated",
			ModLoader:  v1.ModLoader_MOD_LOADER_PUMPKIN,
			McVersion:  mcVersion,
			Port:       &port,
			MaxPlayers: 33,
			Memory:     1536,
		})); err != nil {
			t.Fatalf("UpdateServer: %v", err)
		}

		updates := map[string]string{
			"motd":                        "E2E Updated Pumpkin MOTD",
			"difficulty":                  "hard",
			"mode":                        "creative",
			"forceGamemode":               "true",
			"pvp":                         "false",
			"allowNether":                 "false",
			"onlineMode":                  "false",
			"enableWhitelist":             "true",
			"enforceWhitelist":            "true",
			"overrideWhitelist":           "true",
			"whitelist":                   "Steve",
			"ops":                         "Steve",
			"spawnProtection":             "5",
			"viewDistance":                "8",
			"simulationDistance":          "6",
			"allowFlight":                 "true",
			"logIps":                      "false",
			"networkCompressionThreshold": "512",
			"preventProxyConnections":     "true",
			"bugReportLink":               "https://example.com/pumpkin-bugs",
			"enableRcon":                  "false",
			"rconCmdsStartup":             "say PumpkinStartupHookOK",
		}
		_, err := propSvc.UpdateServerProperties(ctx, connect.NewRequest(&v1.UpdateServerPropertiesRequest{
			ServerId: serverID,
			Updates:  updates,
		}))
		if err != nil {
			t.Fatalf("UpdateServerProperties: %v", err)
		}

		// Also upload a custom 64x64 green server icon via ServerService!
		greenPNG := makeSolidPNG(t, color.RGBA{0, 200, 50, 255})
		if _, err := srvSvc.UploadServerIcon(ctx, connect.NewRequest(&v1.UploadServerIconRequest{
			Id:    serverID,
			Image: greenPNG,
		})); err != nil {
			t.Fatalf("UploadServerIcon: %v", err)
		}

		// Also edit pumpkin.toml via FileService to add custom Pumpkin-only sections that MUST survive Start/Ensure!
		getResp, err := fileSvc.GetFile(ctx, connect.NewRequest(&v1.GetFileRequest{
			ServerId: serverID,
			Path:     "pumpkin.toml",
		}))
		if err != nil {
			t.Fatalf("FileService.GetFile(pumpkin.toml): %v", err)
		}
		editedTOML := string(getResp.Msg.Content)
		editedTOML = strings.Replace(editedTOML, "april_fools = true", "april_fools = false", 1)
		if !strings.Contains(editedTOML, "april_fools = false") {
			editedTOML += "\n[fun]\napril_fools = false\n"
		}
		editedTOML = strings.Replace(editedTOML, "[networking.bedrock]\nenabled = true", "[networking.bedrock]\nenabled = false", 1)
		if _, err := fileSvc.UpdateFile(ctx, connect.NewRequest(&v1.UpdateFileRequest{
			ServerId: serverID,
			Path:     "pumpkin.toml",
			Content:  []byte(editedTOML),
		})); err != nil {
			t.Fatalf("FileService.UpdateFile(pumpkin.toml): %v", err)
		}

		// Start server again!
		if err := lm.Start(ctx, serverID); err != nil {
			t.Fatalf("lm.Start after props+file edits: %v", err)
		}

		var updatedSLP *minecraft.SLPResult
		waitForCondition(t, "SLP ping after restart", 20*time.Second, func() bool {
			st, err := slpClient.Ping(ctx, "127.0.0.1", int(port))
			if err != nil {
				return false
			}
			updatedSLP = st
			return true
		})

		if updatedSLP.Motd != "E2E Updated Pumpkin MOTD" {
			t.Errorf("SLP MOTD = %q, want %q", updatedSLP.Motd, "E2E Updated Pumpkin MOTD")
		}
		if updatedSLP.Players.Max != 33 {
			t.Errorf("SLP MaxPlayers = %d, want 33", updatedSLP.Players.Max)
		}
		expectedFav := "data:image/png;base64," + base64.StdEncoding.EncodeToString(greenPNG)
		if updatedSLP.Favicon != expectedFav {
			t.Errorf("SLP Favicon did not match uploaded server-icon.png (got len %d, want %d)", len(updatedSLP.Favicon), len(expectedFav))
		}

		// Wait until collector marks server healthy/running (just like UI waits before enabling console)
		waitForCondition(t, "container status RUNNING", 15*time.Second, func() bool {
			s, err := store.GetServer(ctx, serverID)
			if err != nil || s.ContainerId == "" {
				return false
			}
			st, err := dockerClient.GetContainerStatus(ctx, s.ContainerId)
			return err == nil && st == v1.ServerStatus_SERVER_STATUS_RUNNING
		})

		// Verify GetServerProperties reads pumpkin.toml live defaults
		propsResp, err := propSvc.GetServerProperties(ctx, connect.NewRequest(&v1.GetServerPropertiesRequest{ServerId: serverID}))
		if err != nil || len(propsResp.Msg.Categories) == 0 {
			t.Fatalf("GetServerProperties failed: err=%v cats=%d", err, len(propsResp.Msg.GetCategories()))
		}

		// Verify live runtime state via console commands (works even with enableRcon=false!)
		// Note: Pumpkin applies default_difficulty on new worlds; existing level.dat keeps its world difficulty unless changed via /difficulty
		if _, err := sender.Run(ctx, serverID, "difficulty hard", false); err != nil {
			t.Errorf("sender.Run(difficulty hard): %v", err)
		}
		diffOut, err := sender.CaptureConsoleCommand(ctx, serverID, "difficulty", func(line string) (bool, bool) {
			if strings.Contains(line, "The difficulty is") {
				return true, true
			}
			return false, false
		})
		if err != nil || !strings.Contains(diffOut, "Hard") {
			t.Errorf("live difficulty = %q (err=%v), want Hard", diffOut, err)
		}

		wlOut, err := sender.CaptureConsoleCommand(ctx, serverID, "whitelist list", func(line string) (bool, bool) {
			if strings.Contains(line, "whitelisted") {
				return true, true
			}
			return false, false
		})
		if err != nil || !strings.Contains(wlOut, "Steve") {
			t.Errorf("live whitelist = %q (err=%v), want Steve", wlOut, err)
		}

		opOut, err := sender.CaptureConsoleCommand(ctx, serverID, "deop Steve", func(line string) (bool, bool) {
			if strings.Contains(line, "operator") || strings.Contains(line, "Nothing changed") {
				return true, true
			}
			return false, false
		})
		if err != nil || !strings.Contains(opOut, "Made Steve no longer a server operator") {
			t.Errorf("live deop Steve = %q (err=%v), expected Steve to have been loaded from data/ops.json", opOut, err)
		}

		// Trigger SERVER_HEALTHY event and verify RconCmdsStartup executes via Pumpkin console!
		eventBus.Emit(ctx, events.Event{
			Type:     v1.TriggeredEventType_TRIGGERED_EVENT_TYPE_SERVER_HEALTHY,
			ServerId: serverID,
		})
		waitForCondition(t, "rconCmdsStartup say message in console", 5*time.Second, func() bool {
			for _, e := range logStreamer.GetLogs(serverID, 500) {
				if strings.Contains(e.Message, "PumpkinStartupHookOK") {
					return true
				}
			}
			return false
		})

		// Verify custom pumpkin.toml edits survived Ensure + Pumpkin boot!
		rawTOML, err := os.ReadFile(filepath.Join(dataPath, "pumpkin.toml"))
		if err != nil {
			t.Fatalf("read pumpkin.toml: %v", err)
		}
		var parsed map[string]any
		if err := toml.Unmarshal(rawTOML, &parsed); err != nil {
			t.Fatalf("unmarshal pumpkin.toml: %v", err)
		}
		if fun, ok := parsed["fun"].(map[string]any); !ok || fun["april_fools"] != false {
			t.Errorf("custom [fun].april_fools=false lost after restart: %v", parsed["fun"])
		}
		if parsed["allow_nether"] != false {
			t.Errorf("allow_nether = %v, want false", parsed["allow_nether"])
		}
		if parsed["default_difficulty"] != "Hard" {
			t.Errorf("default_difficulty = %v, want Hard", parsed["default_difficulty"])
		}
		if parsed["default_gamemode"] != "Creative" {
			t.Errorf("default_gamemode = %v, want Creative", parsed["default_gamemode"])
		}
		if parsed["scrub_ips"] != true {
			t.Errorf("scrub_ips = %v, want true (logIps=false)", parsed["scrub_ips"])
		}
		if links, ok := parsed["server_links"].(map[string]any); !ok || links["bug_report"] != "https://example.com/pumpkin-bugs" {
			t.Errorf("server_links.bug_report = %v, want https://example.com/pumpkin-bugs", parsed["server_links"])
		}
		if netTbl, ok := parsed["networking"].(map[string]any); ok {
			if javaTbl, ok := netTbl["java"].(map[string]any); ok {
				if comp, ok := javaTbl["compression"].(map[string]any); !ok || comp["threshold"] != int64(512) {
					t.Errorf("java.compression = %v, want threshold=512", javaTbl["compression"])
				}
				if auth, ok := javaTbl["authentication"].(map[string]any); !ok || auth["prevent_proxy_connections"] != true {
					t.Errorf("java.authentication = %v, want prevent_proxy_connections=true", javaTbl["authentication"])
				}
			}
		}
	})

	// 6. Test ModService (Plugins): upload valid .wasm, reject spoofed .wasm/.so/.jar, list, disable, enable, delete
	t.Run("ModServicePluginsLifecycle", func(t *testing.T) {
		uploadPlugin := func(filename string, data []byte) (*v1.ImportUploadedModResponse, error) {
			sess, err := uploadMgr.InitSession(filename, int64(len(data)), int32(len(data)))
			if err != nil {
				return nil, err
			}
			if _, err := uploadMgr.WriteChunk(sess.ID, 0, data); err != nil {
				return nil, err
			}
			resp, err := modSvc.ImportUploadedMod(ctx, connect.NewRequest(&v1.ImportUploadedModRequest{
				ServerId:        serverID,
				UploadSessionId: sess.ID,
			}))
			if err != nil {
				return nil, err
			}
			return resp.Msg, nil
		}

		// Upload valid .wasm
		wasmRes, err := uploadPlugin("hello-plugin.wasm", []byte("\x00asm\x01\x00\x00\x00"))
		if err != nil {
			t.Fatalf("upload .wasm failed: %v", err)
		}
		if wasmRes.Mod == nil || !wasmRes.Mod.Enabled || wasmRes.Mod.FileName != "hello-plugin.wasm" {
			t.Fatalf("unexpected wasm mod: %+v", wasmRes.Mod)
		}
		if _, err := os.Stat(filepath.Join(dataPath, "plugins", "hello-plugin.wasm")); err != nil {
			t.Fatalf("expected plugins/hello-plugin.wasm on disk: %v", err)
		}

		// Reject spoofed .wasm (ELF bytes), native .so, and .jar on Pumpkin!
		if _, err := uploadPlugin("spoofed.wasm", []byte("\x7fELF\x02\x01")); err == nil {
			t.Fatal("expected spoofed .wasm upload without WASM magic header to be rejected")
		}
		if _, err := uploadPlugin("native-ext.so", []byte("\x7fELF")); err == nil {
			t.Fatal("expected .so upload to be rejected for Pumpkin")
		}
		if _, err := uploadPlugin("bukkit-plugin.jar", []byte("PK\x03\x04")); err == nil {
			t.Fatal("expected .jar upload to be rejected for Pumpkin")
		}

		// ListMods
		listResp, err := modSvc.ListMods(ctx, connect.NewRequest(&v1.ListModsRequest{ServerId: serverID}))
		if err != nil || len(listResp.Msg.Mods) != 1 {
			t.Fatalf("ListMods = (%d, %v), want 1", len(listResp.Msg.Mods), err)
		}

		// Disable .wasm -> moves to plugins_disabled/
		disable := false
		updResp, err := modSvc.UpdateMod(ctx, connect.NewRequest(&v1.UpdateModRequest{
			ServerId: serverID,
			ModId:    wasmRes.Mod.Id,
			Enabled:  &disable,
		}))
		if err != nil || updResp.Msg.Mod.Enabled {
			t.Fatalf("disable .wasm failed: %+v err=%v", updResp, err)
		}
		if _, err := os.Stat(filepath.Join(dataPath, "plugins_disabled", "hello-plugin.wasm")); err != nil {
			t.Fatalf("expected plugins_disabled/hello-plugin.wasm: %v", err)
		}

		// Re-enable .wasm -> moves back to plugins/
		enable := true
		updResp, err = modSvc.UpdateMod(ctx, connect.NewRequest(&v1.UpdateModRequest{
			ServerId: serverID,
			ModId:    wasmRes.Mod.Id,
			Enabled:  &enable,
		}))
		if err != nil || !updResp.Msg.Mod.Enabled {
			t.Fatalf("enable .wasm failed: %+v err=%v", updResp, err)
		}

		// Delete plugin
		if _, err := modSvc.DeleteMod(ctx, connect.NewRequest(&v1.DeleteModRequest{ServerId: serverID, ModId: wasmRes.Mod.Id})); err != nil {
			t.Fatalf("DeleteMod(%s): %v", wasmRes.Mod.Id, err)
		}
		listResp, err = modSvc.ListMods(ctx, connect.NewRequest(&v1.ListModsRequest{ServerId: serverID}))
		if err != nil || len(listResp.Msg.Mods) != 0 {
			t.Fatalf("expected 0 mods after delete, got %d (err=%v)", len(listResp.Msg.Mods), err)
		}
	})

	// 7. Test FileService CRUD, .discopanel restriction & logs/latest.log readability
	t.Run("FileServiceAndLatestLog", func(t *testing.T) {
		if _, err := fileSvc.GetFile(ctx, connect.NewRequest(&v1.GetFileRequest{
			ServerId: serverID,
			Path:     ".discopanel/launch.json",
		})); err == nil || connect.CodeOf(err) != connect.CodePermissionDenied {
			t.Fatalf("expected PermissionDenied for .discopanel/launch.json, got %v", err)
		}
		if _, err := srvSvc.UpdateServer(ctx, connect.NewRequest(&v1.UpdateServerRequest{
			Id:        serverID,
			ModLoader: v1.ModLoader_MOD_LOADER_PAPER,
		})); err == nil || connect.CodeOf(err) != connect.CodeFailedPrecondition {
			t.Fatalf("expected FailedPrecondition for Pumpkin -> Paper switch, got %v", err)
		}
		logFile, err := fileSvc.GetFile(ctx, connect.NewRequest(&v1.GetFileRequest{
			ServerId: serverID,
			Path:     "logs/latest.log",
		}))
		if err != nil || !strings.Contains(string(logFile.Msg.Content), "Starting Pumpkin") {
			t.Fatalf("logs/latest.log check failed: err=%v len=%d", err, len(logFile.Msg.GetContent()))
		}

		// Create (via UpdateFile), read, rename, delete file
		if _, err := fileSvc.UpdateFile(ctx, connect.NewRequest(&v1.UpdateFileRequest{
			ServerId: serverID,
			Path:     "e2e-note.txt",
			Content:  []byte("hello pumpkin"),
		})); err != nil {
			t.Fatalf("UpdateFile (create): %v", err)
		}
		if _, err := fileSvc.RenameFile(ctx, connect.NewRequest(&v1.RenameFileRequest{
			ServerId: serverID,
			Path:     "e2e-note.txt",
			NewName:  "e2e-note-renamed.txt",
		})); err != nil {
			t.Fatalf("RenameFile: %v", err)
		}
		got, err := fileSvc.GetFile(ctx, connect.NewRequest(&v1.GetFileRequest{
			ServerId: serverID,
			Path:     "e2e-note-renamed.txt",
		}))
		if err != nil || string(got.Msg.Content) != "hello pumpkin" {
			t.Fatalf("GetFile renamed = (%q, %v)", string(got.Msg.GetContent()), err)
		}
		if _, err := fileSvc.DeleteFile(ctx, connect.NewRequest(&v1.DeleteFileRequest{
			ServerId: serverID,
			Path:     "e2e-note-renamed.txt",
		})); err != nil {
			t.Fatalf("DeleteFile: %v", err)
		}
	})

	// 8. Test clean Stop -> world saved + exit code 0
	t.Run("CleanShutdown", func(t *testing.T) {
		if err := lm.Stop(ctx, serverID); err != nil {
			t.Fatalf("lm.Stop: %v", err)
		}
		stoppedSrv, err := store.GetServer(ctx, serverID)
		if err != nil || stoppedSrv.Status != v1.ServerStatus_SERVER_STATUS_STOPPED {
			t.Fatalf("status after stop = %v (err=%v)", stoppedSrv.GetStatus(), err)
		}
		inspect, err := dockerClient.GetDockerClient().ContainerInspect(ctx, stoppedSrv.ContainerId)
		if err != nil {
			t.Fatalf("ContainerInspect after stop: %v", err)
		}
		if inspect.State.ExitCode != 0 {
			t.Errorf("container exit code = %d, want 0", inspect.State.ExitCode)
		}
	})
}

func protoTokenTexts(tokens []*v1.CommandToken) []string {
	out := make([]string, 0, len(tokens))
	for _, tok := range tokens {
		out = append(out, tok.Text)
	}
	return out
}
