package metrics

import (
	"time"

	v1 "github.com/discohaus/discopanel/pkg/proto/discopanel/v1"
)

// Docker status has its own timestamp because agent and disk samples update LastUpdated.
type containerStatusSample struct {
	containerID string
	rowStatus   v1.ServerStatus
	rowUpdated  time.Time
	lastStarted time.Time
	status      v1.ServerStatus
	checkedAt   time.Time
}

func (c *Collector) containerStatusGen(serverID string) uint64 {
	c.mu.RLock()
	defer c.mu.RUnlock()
	if m := c.metrics[serverID]; m != nil {
		return m.statusGen
	}
	return 0
}

func (c *Collector) recordContainerStatus(server *v1.Server, status v1.ServerStatus, checkedAt time.Time, gen uint64) {
	c.updateMetrics(server.Id, func(m *ServerMetrics) {
		if m.statusGen != gen {
			return
		}
		m.containerStatus = containerStatusSample{
			containerID: server.ContainerId,
			rowStatus:   server.Status,
			rowUpdated:  server.UpdatedAt.AsTime(),
			lastStarted: server.LastStarted.AsTime(),
			status:      status,
			checkedAt:   checkedAt,
		}
	})
}

// InvalidateContainerStatus drops cached Docker status and rejects any in-flight sample.
func (c *Collector) InvalidateContainerStatus(serverID string) {
	if c == nil || serverID == "" {
		return
	}
	c.updateMetrics(serverID, func(m *ServerMetrics) {
		m.statusGen++
		m.containerStatus = containerStatusSample{}
	})
}

// CachedContainerStatus returns a stable inspection for the same server revision.
// A lifecycle action can reuse a container ID, even across a restart.
func (c *Collector) CachedContainerStatus(server *v1.Server) (v1.ServerStatus, bool) {
	if c == nil {
		return 0, false
	}
	c.mu.RLock()
	defer c.mu.RUnlock()
	m := c.metrics[server.Id]
	if m == nil {
		return 0, false
	}
	s := m.containerStatus
	if s.containerID != server.ContainerId || s.rowStatus != server.Status ||
		!s.rowUpdated.Equal(server.UpdatedAt.AsTime()) || !s.lastStarted.Equal(server.LastStarted.AsTime()) ||
		m.LastExitedAt.After(s.checkedAt) || time.Since(s.checkedAt) >= min(c.collectorConfig.StatsInterval, 5*time.Second) {
		return 0, false
	}
	switch s.status {
	case v1.ServerStatus_SERVER_STATUS_RUNNING, v1.ServerStatus_SERVER_STATUS_PAUSED, v1.ServerStatus_SERVER_STATUS_STOPPED:
		return s.status, true
	default:
		return 0, false
	}
}
