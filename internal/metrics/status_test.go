package metrics

import (
	"testing"
	"time"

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
		c.recordContainerStatus(server, status, at, c.containerStatusGen(server.Id))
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
	gen := c.containerStatusGen(server.Id)
	record(v1.ServerStatus_SERVER_STATUS_RUNNING, now)
	check(true)
	c.InvalidateContainerStatus(server.Id)
	check(false)
	c.recordContainerStatus(server, v1.ServerStatus_SERVER_STATUS_RUNNING, now, gen)
	check(false)

	// Health crossing failure threshold reports a boundary change.
	if c.recordHealth(server.ContainerId, now, false) {
		t.Fatal("first failure should not cross threshold=2")
	}
	if !c.recordHealth(server.ContainerId, now, false) {
		t.Fatal("second failure should cross threshold=2")
	}
}
