package db

import (
	"context"
	"time"

	v1 "github.com/discohaus/discopanel/pkg/proto/discopanel/v1"
)

// HistoryRollupSeconds is the width of stored five-minute history buckets.
const HistoryRollupSeconds = 300

// Reads all requested sparkline series in one query without loading unrelated metrics.
func (s *Store) ServerSparklines(ctx context.Context, ids []string, to time.Time) (map[string]*v1.ServerSparkline, error) {
	if len(ids) == 0 {
		return nil, nil
	}
	to = to.UTC()
	from := to.Add(-time.Hour)
	var samples []*v1.MetricsSample
	err := s.db.WithContext(ctx).
		Select("metrics_samples.server_id, metrics_samples.timestamp, metrics_samples.tps").
		Joins("JOIN servers ON servers.id = metrics_samples.server_id").
		// Include both stored resolutions to keep timestamp in the index range.
		Where("metrics_samples.server_id IN ? AND resolution IN (0, ?) AND metrics_samples.timestamp BETWEEN ? AND ?", ids, HistoryRollupSeconds, from, to).
		Order("metrics_samples.server_id, metrics_samples.timestamp").
		Find(&samples).Error
	if err != nil {
		return nil, err
	}

	series := make(map[string]*v1.ServerSparkline, len(ids))
	for _, sample := range samples {
		diff := sample.Timestamp.AsTime().Sub(from)
		if diff < 0 {
			continue
		}
		line := series[sample.ServerId]
		if line == nil {
			line = &v1.ServerSparkline{}
			series[sample.ServerId] = line
		}
		line.Points = append(line.Points, &v1.SparklinePoint{
			OffsetMs: uint32(diff.Milliseconds()),
			Tps:      sample.Tps,
		})
	}
	return series, nil
}
