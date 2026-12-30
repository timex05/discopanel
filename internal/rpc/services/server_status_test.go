package services

import (
	"fmt"
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"connectrpc.com/connect"
	"github.com/discohaus/discopanel/internal/auth"
	storage "github.com/discohaus/discopanel/internal/db"
	"github.com/discohaus/discopanel/internal/docker"
	"github.com/discohaus/discopanel/internal/lifecycle"
	"github.com/discohaus/discopanel/internal/metrics"
	"github.com/discohaus/discopanel/internal/rbac"
	"github.com/discohaus/discopanel/pkg/config"
	"github.com/discohaus/discopanel/pkg/logger"
	v1 "github.com/discohaus/discopanel/pkg/proto/discopanel/v1"
)

func TestListServersReusesCollectorStatus(t *testing.T) {
	cfg := &config.Config{}
	cfg.Database.Path = filepath.Join(t.TempDir(), "status.db")
	cfg.Database.AutoMigrate = true
	store, err := storage.NewSQLiteStore(cfg)
	if err != nil {
		t.Fatal(err)
	}
	defer store.Close()
	enforcer, err := rbac.NewEnforcer(store.DB())
	if err != nil {
		t.Fatal(err)
	}
	if err := enforcer.SeedDefaultPolicies(false); err != nil {
		t.Fatal(err)
	}
	ctx := auth.WithUser(t.Context(), &v1.User{Roles: []string{"admin"}})
	server := &v1.Server{Id: "srv", ContainerId: "container", Status: v1.ServerStatus_SERVER_STATUS_STARTING}
	if err := store.CreateServer(ctx, server); err != nil {
		t.Fatal(err)
	}

	var inspections atomic.Int32
	var paused atomic.Bool
	api := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		switch {
		case strings.HasSuffix(r.URL.Path, "/containers/container/json"):
			inspections.Add(1)
			status := "running"
			if paused.Load() {
				status = "paused"
			}
			fmt.Fprintf(w, `{"State":{"Status":%q}}`, status)
		case strings.HasSuffix(r.URL.Path, "/containers/container/stats"):
			fmt.Fprint(w, `{"memory_stats":{"usage":1048576}}`)
		case strings.HasSuffix(r.URL.Path, "/containers/container/pause"):
			paused.Store(true)
			w.WriteHeader(http.StatusNoContent)
		case strings.HasSuffix(r.URL.Path, "/containers/container/unpause"):
			paused.Store(false)
			w.WriteHeader(http.StatusNoContent)
		default:
			t.Errorf("unexpected Docker request %s", r.URL)
			http.NotFound(w, r)
		}
	}))
	defer api.Close()
	log := logger.New()
	client, err := docker.NewClient("tcp://"+api.Listener.Addr().String(), log, docker.ClientConfig{APIVersion: "1.45"})
	if err != nil {
		t.Fatal(err)
	}
	defer client.Close()
	collector := metrics.NewCollector(store, client, cfg, nil, log, metrics.CollectorConfig{StatsInterval: time.Minute})
	if err := collector.Start(); err != nil {
		t.Fatal(err)
	}
	// The collector always completes its initial sample before Stop returns.
	collector.Stop()
	if inspections.Load() != 1 {
		t.Fatalf("initial collector inspections = %d, want 1", inspections.Load())
	}
	svc := &ServerService{store: store, docker: client, metricsCollector: collector, enforcer: enforcer, log: log}
	list := func(want v1.ServerStatus, wantCalls int32) {
		t.Helper()
		res, err := svc.ListServers(ctx, connect.NewRequest(&v1.ListServersRequest{FullStats: true}))
		if err != nil {
			t.Fatal(err)
		}
		if len(res.Msg.Servers) != 1 || res.Msg.Servers[0].Status != want || res.Msg.Servers[0].MemoryUsage != 1 {
			t.Fatalf("unexpected server response %v", res.Msg.Servers)
		}
		if got := inspections.Load(); got != wantCalls {
			t.Fatalf("Docker inspections = %d, want %d", got, wantCalls)
		}
	}
	list(v1.ServerStatus_SERVER_STATUS_RUNNING, 1)
	paused.Store(true)
	if err := store.UpdateServerFields(ctx, server.Id, map[string]any{"status": v1.ServerStatus_SERVER_STATUS_PAUSED}); err != nil {
		t.Fatal(err)
	}
	list(v1.ServerStatus_SERVER_STATUS_PAUSED, 2)

	// Same-second lifecycle transitions reusing the container ID and ending in the same
	// DB status must still invalidate CachedContainerStatus.
	rec := metrics.NewRecorder(store, log)
	lm := lifecycle.NewManager(store, client, nil, nil, nil, nil, cfg, rec, log)
	lm.SetStatusInvalidator(collector)
	svc.lifecycle = lm

	paused.Store(false)
	if err := store.UpdateServerFields(ctx, server.Id, map[string]any{"status": v1.ServerStatus_SERVER_STATUS_RUNNING}); err != nil {
		t.Fatal(err)
	}
	// Fresh collector sample caches RUNNING for the current DB updated_at second.
	if err := collector.Start(); err != nil {
		t.Fatal(err)
	}
	collector.Stop()
	beforeLifecycle := inspections.Load()
	list(v1.ServerStatus_SERVER_STATUS_RUNNING, beforeLifecycle)

	// Pause and wake within the same calendar second, leaving DB status RUNNING again.
	if err := lm.Pause(ctx, server.Id); err != nil {
		t.Fatal(err)
	}
	if err := lm.Wake(ctx, server.Id); err != nil {
		t.Fatal(err)
	}
	// Simulate container transitioning to paused after wake; cache must not mask it.
	paused.Store(true)
	afterLifecycle := inspections.Load()
	list(v1.ServerStatus_SERVER_STATUS_PAUSED, afterLifecycle+1)
}

func TestDeleteServerInvalidatesAndRemovesMetrics(t *testing.T) {
	cfg := &config.Config{}
	cfg.Database.Path = filepath.Join(t.TempDir(), "delete.db")
	cfg.Database.AutoMigrate = true
	store, err := storage.NewSQLiteStore(cfg)
	if err != nil {
		t.Fatal(err)
	}
	defer store.Close()
	enforcer, err := rbac.NewEnforcer(store.DB())
	if err != nil {
		t.Fatal(err)
	}
	if err := enforcer.SeedDefaultPolicies(false); err != nil {
		t.Fatal(err)
	}
	ctx := auth.WithUser(t.Context(), &v1.User{Roles: []string{"admin"}})
	server := &v1.Server{
		Id:          "srv-del",
		ContainerId: "container",
		Status:      v1.ServerStatus_SERVER_STATUS_RUNNING,
		DataPath:    t.TempDir(),
	}
	if err := store.CreateServer(ctx, server); err != nil {
		t.Fatal(err)
	}

	var stopObservedCached atomic.Bool
	var collector *metrics.Collector
	api := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		switch {
		case strings.HasSuffix(r.URL.Path, "/containers/container/json"):
			fmt.Fprint(w, `{"State":{"Status":"running"}}`)
		case strings.HasSuffix(r.URL.Path, "/containers/container/stats"):
			fmt.Fprint(w, `{"memory_stats":{"usage":1048576}}`)
		case strings.Contains(r.URL.Path, "/containers/container/stop"):
			if _, ok := collector.CachedContainerStatus(server); ok {
				stopObservedCached.Store(true)
			}
			w.WriteHeader(http.StatusNoContent)
		case r.Method == http.MethodDelete && strings.HasSuffix(r.URL.Path, "/containers/container"):
			w.WriteHeader(http.StatusNoContent)
		default:
			http.NotFound(w, r)
		}
	}))
	defer api.Close()

	log := logger.New()
	client, err := docker.NewClient("tcp://"+api.Listener.Addr().String(), log, docker.ClientConfig{APIVersion: "1.45"})
	if err != nil {
		t.Fatal(err)
	}
	defer client.Close()
	collector = metrics.NewCollector(store, client, cfg, nil, log, metrics.CollectorConfig{StatsInterval: time.Minute})
	if err := collector.Start(); err != nil {
		t.Fatal(err)
	}
	collector.Stop()

	stored, err := store.GetServer(ctx, server.Id)
	if err != nil {
		t.Fatal(err)
	}
	server = stored
	if _, ok := collector.CachedContainerStatus(server); !ok {
		t.Fatal("expected cached status before DeleteServer")
	}

	svc := &ServerService{store: store, docker: client, metricsCollector: collector, enforcer: enforcer, log: log}
	if _, err := svc.DeleteServer(ctx, connect.NewRequest(&v1.DeleteServerRequest{Id: server.Id})); err != nil {
		t.Fatal(err)
	}
	if stopObservedCached.Load() {
		t.Fatal("DeleteServer must invalidate CachedContainerStatus before stopping the container")
	}
	if collector.GetMetrics(server.Id) != nil {
		t.Fatal("DeleteServer must remove server metrics from collector")
	}
}

func TestProxyRecreateInvalidatesCachedStatus(t *testing.T) {
	cfg := &config.Config{}
	cfg.Database.Path = filepath.Join(t.TempDir(), "proxy-recreate.db")
	cfg.Database.AutoMigrate = true
	store, err := storage.NewSQLiteStore(cfg)
	if err != nil {
		t.Fatal(err)
	}
	defer store.Close()

	ctx := auth.WithUser(t.Context(), &v1.User{Roles: []string{"admin"}})
	server := &v1.Server{
		Id:          "srv-proxy",
		ContainerId: "container",
		Status:      v1.ServerStatus_SERVER_STATUS_RUNNING,
		DataPath:    t.TempDir(),
	}
	if err := store.CreateServer(ctx, server); err != nil {
		t.Fatal(err)
	}

	var stopObservedCached atomic.Bool
	var collector *metrics.Collector
	api := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		switch {
		case strings.HasSuffix(r.URL.Path, "/containers/container/json"):
			fmt.Fprint(w, `{"State":{"Status":"running"}}`)
		case strings.HasSuffix(r.URL.Path, "/containers/container/stats"):
			fmt.Fprint(w, `{"memory_stats":{"usage":1048576}}`)
		case strings.Contains(r.URL.Path, "/containers/container/stop"):
			if _, ok := collector.CachedContainerStatus(server); ok {
				stopObservedCached.Store(true)
			}
			w.WriteHeader(http.StatusNoContent)
		case r.Method == http.MethodDelete && strings.HasSuffix(r.URL.Path, "/containers/container"):
			w.WriteHeader(http.StatusNoContent)
		default:
			http.NotFound(w, r)
		}
	}))
	defer api.Close()

	log := logger.New()
	client, err := docker.NewClient("tcp://"+api.Listener.Addr().String(), log, docker.ClientConfig{APIVersion: "1.45"})
	if err != nil {
		t.Fatal(err)
	}
	defer client.Close()
	collector = metrics.NewCollector(store, client, cfg, nil, log, metrics.CollectorConfig{StatsInterval: time.Minute})
	if err := collector.Start(); err != nil {
		t.Fatal(err)
	}
	collector.Stop()

	stored, err := store.GetServer(ctx, server.Id)
	if err != nil {
		t.Fatal(err)
	}
	server = stored
	if _, ok := collector.CachedContainerStatus(server); !ok {
		t.Fatal("expected cached status before recreateForConvert")
	}

	ps := NewProxyService(store, client, nil, nil, collector, cfg, nil, log)
	ps.recreateForConvert(ctx, server)
	if stopObservedCached.Load() {
		t.Fatal("ProxyService.recreateForConvert must invalidate CachedContainerStatus before recreating container")
	}
}
