package metrics

import (
	"testing"
	"time"

	agentv1 "github.com/discohaus/discopanel/pkg/proto/discopanel/agent/v1"
	v1 "github.com/discohaus/discopanel/pkg/proto/discopanel/v1"
	"google.golang.org/protobuf/types/known/timestamppb"
)

func TestCachedContainerStatus(t *testing.T) {
	now := time.Now()
	server := &v1.Server{Id: "srv", ContainerId: "first", Status: v1.ServerStatus_SERVER_STATUS_STARTING, UpdatedAt: timestamppb.New(now)}
	c := NewCollector(nil, nil, nil, nil, nil, CollectorConfig{StatsInterval: time.Minute, HealthFailThreshold: 2})
	check := func(want bool) {
		t.Helper()
		got, ok := c.CachedContainerStatus(server)
		if ok != want || ok && got != v1.ServerStatus_SERVER_STATUS_RUNNING {
			t.Fatalf("cached status = %v, %v, want hit = %v", got, ok, want)
		}
	}
	record := func(status v1.ServerStatus, at time.Time) {
		c.recordContainerStatus(server, status, at, c.containerStatusGen())
	}
	check(false)
	record(v1.ServerStatus_SERVER_STATUS_RUNNING, now)
	check(true)
	server.ContainerId = "second"
	check(false)
	server.ContainerId = "first"
	server.UpdatedAt = timestamppb.New(now.Add(time.Second))
	check(false)
	server.UpdatedAt = timestamppb.New(now)
	record(v1.ServerStatus_SERVER_STATUS_RUNNING, now.Add(-6*time.Second))
	// Unrelated metrics updates must not extend status freshness.
	c.SetAgentConnected(server.Id, true)
	check(false)
	record(v1.ServerStatus_SERVER_STATUS_STARTING, now)
	check(false)
	record(v1.ServerStatus_SERVER_STATUS_RUNNING, now)
	c.RemoveMetrics(server.Id)
	check(false)

	// Changing LastStarted within the same UpdatedAt second must invalidate cache.
	record(v1.ServerStatus_SERVER_STATUS_RUNNING, now)
	check(true)
	server.LastStarted = timestamppb.New(now.Add(500 * time.Millisecond))
	check(false)

	// Abrupt agent disconnect must invalidate cached container status.
	record(v1.ServerStatus_SERVER_STATUS_RUNNING, now)
	check(true)
	c.SetAgentConnected(server.Id, false)
	check(false)

	// Explicit invalidation must drop cached status and reject stale in-flight samples.
	gen := c.containerStatusGen()
	record(v1.ServerStatus_SERVER_STATUS_RUNNING, now)
	check(true)
	c.InvalidateContainerStatus(server.Id)
	check(false)
	c.recordContainerStatus(server, v1.ServerStatus_SERVER_STATUS_RUNNING, now, gen)
	check(false)

	// Health crossing failure threshold on an already-healthy container reports a boundary change.
	c.recordHealth(server.ContainerId, now, true)
	if c.recordHealth(server.ContainerId, now, false) {
		t.Fatal("first failure on healthy container should not cross threshold=2")
	}
	if !c.recordHealth(server.ContainerId, now, false) {
		t.Fatal("second failure on healthy container should cross threshold=2")
	}
}

func TestContainerStatusInvalidationEdgeCases(t *testing.T) {
	now := time.Now()
	server := &v1.Server{Id: "srv", ContainerId: "c1", Status: v1.ServerStatus_SERVER_STATUS_RUNNING, UpdatedAt: timestamppb.New(now)}
	c := NewCollector(nil, nil, nil, nil, nil, CollectorConfig{
		StatsInterval:       time.Minute,
		HealthStartupGrace:  time.Minute,
		HealthFailThreshold: 3,
	})
	record := func(at time.Time) {
		c.recordContainerStatus(server, v1.ServerStatus_SERVER_STATUS_RUNNING, at, c.containerStatusGen())
	}

	// 1A. First failed SLP ping when h == nil past grace flips ContainerHealth to UNHEALTHY.
	if !c.recordHealth(server.ContainerId, now.Add(-2*time.Minute), false) {
		t.Fatal("initial failed ping when health record is nil must signal boundary change")
	}

	// 1B. First failed SLP ping after an external container restart (new startedAt) flips to STARTING.
	c.recordHealth(server.ContainerId, now.Add(-2*time.Minute), true)
	if !c.recordHealth(server.ContainerId, now, false) {
		t.Fatal("first failed ping after container startedAt reset must signal boundary change")
	}

	// 2. ApplyAgentExit with millisecond-truncated timestamp <= checkedAt must still invalidate.
	checkedAt := time.Now()
	record(checkedAt)
	if _, ok := c.CachedContainerStatus(server); !ok {
		t.Fatal("expected cached status before exit")
	}
	if !c.ApplyAgentExit(server.Id, &agentv1.Exited{ExitedAtUnixMs: checkedAt.Add(-time.Millisecond).UnixMilli()}) {
		t.Fatal("expected fresh exit")
	}
	if _, ok := c.CachedContainerStatus(server); ok {
		t.Fatal("ApplyAgentExit must invalidate cached status even when ExitedAtUnixMs <= checkedAt")
	}

	// 3. InvalidateContainerStatus must not allocate entries for nonexistent server IDs.
	for i := range 20 {
		c.InvalidateContainerStatus("missing-" + string(rune('a'+i)))
	}
	if got := len(c.GetAllMetrics()); got != 1 {
		t.Fatalf("len(metrics) = %d, want 1", got)
	}
}
