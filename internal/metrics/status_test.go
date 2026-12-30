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
	c := NewCollector(nil, nil, nil, nil, nil, CollectorConfig{StatsInterval: time.Minute})
	check := func(want bool) {
		t.Helper()
		got, ok := c.CachedContainerStatus(server)
		if ok != want || ok && got != v1.ServerStatus_SERVER_STATUS_RUNNING {
			t.Fatalf("cached status = %v, %v, want hit = %v", got, ok, want)
		}
	}
	check(false)
	c.recordContainerStatus(server, v1.ServerStatus_SERVER_STATUS_RUNNING, now)
	check(true)
	server.ContainerId = "second"
	check(false)
	server.ContainerId = "first"
	server.UpdatedAt = timestamppb.New(now.Add(time.Second))
	check(false)
	server.UpdatedAt = timestamppb.New(now)
	c.recordContainerStatus(server, v1.ServerStatus_SERVER_STATUS_RUNNING, now.Add(-6*time.Second))
	// Unrelated metrics updates must not extend status freshness.
	c.SetAgentConnected(server.Id, true)
	check(false)
	c.recordContainerStatus(server, v1.ServerStatus_SERVER_STATUS_STARTING, now)
	check(false)
	c.recordContainerStatus(server, v1.ServerStatus_SERVER_STATUS_RUNNING, now)
	c.RemoveMetrics(server.Id)
	check(false)
}
