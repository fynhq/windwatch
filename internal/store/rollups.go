package store

import (
	"context"
	"database/sql"
	"fmt"
	"time"

	"github.com/fynhq/windwatch/internal/model"
)

const HalfHourlyResolutionSeconds = 1800

func averageLatency(total int, latencySum int64) time.Duration {
	if total <= 0 {
		return 0
	}
	return time.Duration(latencySum/int64(total)) * time.Millisecond
}

func (s *Store) AggregateHalfHourlyRollups(ctx context.Context, since, before, now time.Time) error {
	bucket := time.Duration(HalfHourlyResolutionSeconds) * time.Second
	since = since.UTC().Truncate(bucket)
	before = before.UTC().Truncate(bucket)
	if !before.After(since) {
		return nil
	}
	bucketMS := int64(HalfHourlyResolutionSeconds) * 1000
	query := fmt.Sprintf(`
		INSERT INTO rollups (
			monitor_id, resolution_seconds, bucket_start_ms,
			total, up, warning, down, latency_sum_ms, updated_at_ms
		)
		SELECT monitor_id,
		       ?,
		       (checked_at_ms / %d) * %d,
		       COUNT(*),
		       COALESCE(SUM(CASE WHEN status = 'up' THEN 1 ELSE 0 END), 0),
		       COALESCE(SUM(CASE WHEN status = 'warning' THEN 1 ELSE 0 END), 0),
		       COALESCE(SUM(CASE WHEN status = 'down' THEN 1 ELSE 0 END), 0),
		       COALESCE(SUM(latency_ms), 0),
		       ?
		FROM checks
		WHERE checked_at_ms >= ? AND checked_at_ms < ?
		GROUP BY monitor_id, (checked_at_ms / %d) * %d
		ON CONFLICT(monitor_id, resolution_seconds, bucket_start_ms) DO UPDATE SET
			total = excluded.total,
			up = excluded.up,
			warning = excluded.warning,
			down = excluded.down,
			latency_sum_ms = excluded.latency_sum_ms,
			updated_at_ms = excluded.updated_at_ms
	`, bucketMS, bucketMS, bucketMS, bucketMS)
	if _, err := s.db.ExecContext(ctx, query,
		HalfHourlyResolutionSeconds, now.UTC().UnixMilli(),
		since.UnixMilli(), before.UnixMilli(),
	); err != nil {
		return fmt.Errorf("aggregate half-hourly rollups: %w", err)
	}
	return nil
}

func (s *Store) LastRollupStart(ctx context.Context) (time.Time, bool, error) {
	var bucket sql.NullInt64
	if err := s.reader().QueryRowContext(ctx, `
		SELECT MAX(bucket_start_ms) FROM rollups WHERE resolution_seconds = ?
	`, HalfHourlyResolutionSeconds).Scan(&bucket); err != nil {
		return time.Time{}, false, fmt.Errorf("last rollup: %w", err)
	}
	if !bucket.Valid || bucket.Int64 == 0 {
		return time.Time{}, false, nil
	}
	return time.UnixMilli(bucket.Int64).UTC(), true, nil
}

func (s *Store) RollupStatsForMonitors(ctx context.Context, monitorIDs []int64, since, before time.Time) (map[int64]model.UptimeStats, error) {
	result := make(map[int64]model.UptimeStats, len(monitorIDs))
	if len(monitorIDs) == 0 {
		return result, nil
	}
	args := make([]any, 0, len(monitorIDs)+3)
	args = append(args, int64Args(monitorIDs)...)
	args = append(args, HalfHourlyResolutionSeconds, since.UTC().UnixMilli(), before.UTC().UnixMilli())
	rows, err := s.reader().QueryContext(ctx, `
		SELECT monitor_id,
		       COALESCE(SUM(total), 0),
		       COALESCE(SUM(up), 0),
		       COALESCE(SUM(warning), 0),
		       COALESCE(SUM(down), 0),
		       COALESCE(SUM(latency_sum_ms), 0)
		FROM rollups
		WHERE monitor_id IN (`+idPlaceholders(len(monitorIDs))+`) AND resolution_seconds = ?
		  AND bucket_start_ms >= ? AND bucket_start_ms < ?
		GROUP BY monitor_id
	`, args...)
	if err != nil {
		return nil, fmt.Errorf("get rollup stats for monitors: %w", err)
	}
	defer rows.Close()

	for rows.Next() {
		var (
			monitorID  int64
			stats      model.UptimeStats
			latencySum int64
		)
		if err := rows.Scan(&monitorID, &stats.Total, &stats.Up, &stats.Warning, &stats.Down, &latencySum); err != nil {
			return nil, fmt.Errorf("scan rollup stats: %w", err)
		}
		stats.LatencySumMs = latencySum
		stats.AvgLatency = averageLatency(stats.Total, latencySum)
		result[monitorID] = stats
	}
	if err := rows.Err(); err != nil {
		return nil, fmt.Errorf("iterate rollup stats: %w", err)
	}
	return result, nil
}

func (s *Store) UptimeStatsForMonitorsCombined(ctx context.Context, monitorIDs []int64, since, now time.Time) (map[int64]model.UptimeStats, error) {
	if len(monitorIDs) == 0 {
		return map[int64]model.UptimeStats{}, nil
	}
	lastBucket, ok, err := s.LastRollupStart(ctx)
	if err != nil {
		return nil, err
	}
	return s.uptimeStatsForMonitorsCombinedWithLast(ctx, monitorIDs, since, now, lastBucket, ok)
}

func (s *Store) UptimeStatsForMonitorsCombinedMany(ctx context.Context, monitorIDs []int64, sinces []time.Time, now time.Time) ([]map[int64]model.UptimeStats, error) {
	result := make([]map[int64]model.UptimeStats, len(sinces))
	if len(monitorIDs) == 0 || len(sinces) == 0 {
		for index := range result {
			result[index] = map[int64]model.UptimeStats{}
		}
		return result, nil
	}
	lastBucket, ok, err := s.LastRollupStart(ctx)
	if err != nil {
		return nil, err
	}
	for index, since := range sinces {
		stats, err := s.uptimeStatsForMonitorsCombinedWithLast(ctx, monitorIDs, since, now, lastBucket, ok)
		if err != nil {
			return nil, err
		}
		result[index] = stats
	}
	return result, nil
}

func (s *Store) uptimeStatsForMonitorsCombinedWithLast(ctx context.Context, monitorIDs []int64, since, now, lastBucket time.Time, hasLast bool) (map[int64]model.UptimeStats, error) {
	result := make(map[int64]model.UptimeStats, len(monitorIDs))
	if len(monitorIDs) == 0 {
		return result, nil
	}
	bucket := time.Duration(HalfHourlyResolutionSeconds) * time.Second
	rollupEnd := since
	if hasLast {
		if next := lastBucket.Add(bucket); next.After(rollupEnd) {
			rollupEnd = next
		}
	}
	if rollupEnd.After(now) {
		rollupEnd = now
	}
	rollupEnd = rollupEnd.Truncate(bucket)
	rollupStart := since.Truncate(bucket)

	if !rollupStart.Before(rollupEnd) {
		return s.uptimeStatsForMonitors(ctx, monitorIDs, since, now)
	}
	rollupStats, err := s.RollupStatsForMonitors(ctx, monitorIDs, rollupStart, rollupEnd)
	if err != nil {
		return nil, err
	}
	for monitorID, stats := range rollupStats {
		mergeUptimeStats(result, monitorID, stats)
	}
	if rollupEnd.Before(now) {
		trailing, err := s.uptimeStatsForMonitors(ctx, monitorIDs, rollupEnd, now)
		if err != nil {
			return nil, err
		}
		for monitorID, stats := range trailing {
			mergeUptimeStats(result, monitorID, stats)
		}
	}
	return result, nil
}

func mergeUptimeStats(target map[int64]model.UptimeStats, monitorID int64, source model.UptimeStats) {
	current := target[monitorID]
	current.Total += source.Total
	current.Up += source.Up
	current.Warning += source.Warning
	current.Down += source.Down
	current.LatencySumMs += source.LatencySumMs
	current.AvgLatency = averageLatency(current.Total, current.LatencySumMs)
	target[monitorID] = current
}

func (s *Store) DailyBucketsForMonitors(ctx context.Context, monitorIDs []int64, since, before time.Time, location *time.Location) (map[int64][]model.HourBucket, error) {
	result := make(map[int64][]model.HourBucket, len(monitorIDs))
	if len(monitorIDs) == 0 {
		return result, nil
	}
	if location == nil {
		location = time.UTC
	}
	args := make([]any, 0, len(monitorIDs)+3)
	args = append(args, int64Args(monitorIDs)...)
	args = append(args, HalfHourlyResolutionSeconds, since.UTC().UnixMilli(), before.UTC().UnixMilli())
	rows, err := s.reader().QueryContext(ctx, `
		SELECT monitor_id, bucket_start_ms, total, up, warning, down, latency_sum_ms
		FROM rollups
		WHERE monitor_id IN (`+idPlaceholders(len(monitorIDs))+`) AND resolution_seconds = ?
		  AND bucket_start_ms >= ? AND bucket_start_ms < ?
		ORDER BY monitor_id, bucket_start_ms
	`, args...)
	if err != nil {
		return nil, fmt.Errorf("get daily buckets for monitors: %w", err)
	}
	defer rows.Close()

	var (
		currentMonitor int64
		currentDay     int64
		current        model.HourBucket
		latencySum     int64
		haveCurrent    bool
	)
	flush := func() {
		if !haveCurrent {
			return
		}
		if current.Total > 0 {
			current.AvgLatency = averageLatency(current.Total, latencySum)
			result[currentMonitor] = append(result[currentMonitor], current)
		}
		haveCurrent = false
	}
	for rows.Next() {
		var (
			monitorID     int64
			bucketMS      int64
			total         int
			up            int
			warning       int
			down          int
			rowLatencySum int64
		)
		if err := rows.Scan(&monitorID, &bucketMS, &total, &up, &warning, &down, &rowLatencySum); err != nil {
			return nil, fmt.Errorf("scan daily bucket for monitors: %w", err)
		}
		local := time.UnixMilli(bucketMS).In(location)
		dayStart := time.Date(local.Year(), local.Month(), local.Day(), 0, 0, 0, 0, location)
		key := dayStart.UnixMilli()
		if !haveCurrent || monitorID != currentMonitor || key != currentDay {
			flush()
			current = model.HourBucket{MonitorID: monitorID, Start: dayStart}
			currentMonitor = monitorID
			currentDay = key
			latencySum = 0
			haveCurrent = true
		}
		current.Total += total
		current.Up += up
		current.Warning += warning
		current.Down += down
		latencySum += rowLatencySum
	}
	if err := rows.Err(); err != nil {
		return nil, fmt.Errorf("iterate daily buckets for monitors: %w", err)
	}
	flush()
	return result, nil
}

func (s *Store) DeleteRollupsBefore(ctx context.Context, before time.Time) error {
	if _, err := s.db.ExecContext(ctx, `
		DELETE FROM rollups WHERE resolution_seconds = ? AND bucket_start_ms < ?
	`, HalfHourlyResolutionSeconds, before.UTC().UnixMilli()); err != nil {
		return fmt.Errorf("delete old rollups: %w", err)
	}
	return nil
}
