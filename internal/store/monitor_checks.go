package store

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"strings"
	"time"

	"github.com/fynhq/windwatch/internal/model"
)

func (s *Store) RecordCheck(ctx context.Context, check model.Check, state model.MonitorState, event *model.Event, closeDownEvent bool) error {
	return s.recordCheck(ctx, check, state, event, closeDownEvent, nil, nil, ResultGuard{})
}

func (s *Store) RecordCheckWithNotificationsGuarded(
	ctx context.Context,
	check model.Check,
	state model.MonitorState,
	event *model.Event,
	closeDownEvent bool,
	notifications []model.Notification,
	warningContext *string,
	guard ResultGuard,
) error {
	return s.recordCheck(ctx, check, state, event, closeDownEvent, notifications, warningContext, guard)
}

func (s *Store) recordCheck(
	ctx context.Context,
	check model.Check,
	state model.MonitorState,
	event *model.Event,
	closeDownEvent bool,
	notifications []model.Notification,
	warningContext *string,
	guard ResultGuard,
) error {
	metaJSON := check.MetaJSON
	if strings.TrimSpace(metaJSON) == "" {
		metaJSON = "{}"
	}
	eventMeta := "{}"
	if event != nil && strings.TrimSpace(event.MetaJSON) != "" {
		eventMeta = event.MetaJSON
	}

	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return fmt.Errorf("begin check record: %w", err)
	}
	defer tx.Rollback()

	if err := verifyResultGuard(ctx, tx, check.MonitorID, guard); err != nil {
		return err
	}

	var httpStatus any
	if check.HTTPStatus != 0 {
		httpStatus = check.HTTPStatus
	}
	if _, err := tx.ExecContext(ctx, `
		INSERT INTO checks (
			monitor_id, checked_at_ms, status, latency_ms, http_status,
			error_kind, error_message, meta_json, cert_fingerprint
		) VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?)
	`,
		check.MonitorID,
		check.CheckedAt.UTC().UnixMilli(),
		check.Status,
		check.Latency.Milliseconds(),
		httpStatus,
		check.ErrorKind,
		check.ErrorMessage,
		metaJSON,
		check.CertFingerprint,
	); err != nil {
		return fmt.Errorf("insert check: %w", err)
	}
	if check.Certificate != nil {
		if err := upsertCertificate(ctx, tx, *check.Certificate, check.CheckedAt); err != nil {
			return err
		}
	}

	var lastCheck any
	if !state.LastCheck.IsZero() {
		lastCheck = state.LastCheck.UTC().UnixMilli()
	}
	var failureStartedAt int64
	if !state.FailureStartedAt.IsZero() {
		failureStartedAt = state.FailureStartedAt.UTC().UnixMilli()
	}
	if _, err := tx.ExecContext(ctx, `
		INSERT INTO monitor_state (
			monitor_id, status, status_since_ms, last_check_ms, last_error,
			consecutive_failures, consecutive_successes, failure_started_at_ms, updated_at_ms
		) VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?)
		ON CONFLICT(monitor_id) DO UPDATE SET
			status = excluded.status,
			status_since_ms = excluded.status_since_ms,
			last_check_ms = excluded.last_check_ms,
			last_error = excluded.last_error,
			consecutive_failures = excluded.consecutive_failures,
			consecutive_successes = excluded.consecutive_successes,
			failure_started_at_ms = excluded.failure_started_at_ms,
			updated_at_ms = excluded.updated_at_ms
	`,
		check.MonitorID,
		state.Status,
		state.StatusSince.UTC().UnixMilli(),
		lastCheck,
		state.LastError,
		state.ConsecutiveFailures,
		state.ConsecutiveSuccesses,
		failureStartedAt,
		state.UpdatedAt.UTC().UnixMilli(),
	); err != nil {
		return fmt.Errorf("upsert monitor state: %w", err)
	}

	if warningContext != nil {
		if _, err := tx.ExecContext(ctx, `
			UPDATE monitor_state SET warning_context = ? WHERE monitor_id = ?
		`, *warningContext, check.MonitorID); err != nil {
			return fmt.Errorf("set warning context: %w", err)
		}
	}

	if closeDownEvent {
		if _, err := tx.ExecContext(ctx, `
			UPDATE events SET ended_at_ms = ?
			WHERE monitor_id = ? AND type = ? AND ended_at_ms IS NULL
		`, check.CheckedAt.UTC().UnixMilli(), check.MonitorID, model.EventDown); err != nil {
			return fmt.Errorf("close down event: %w", err)
		}
	}
	if event != nil {
		if _, err := tx.ExecContext(ctx, `
			INSERT INTO events (monitor_id, type, message, started_at_ms, meta_json)
			VALUES (?, ?, ?, ?, ?)
		`,
			check.MonitorID,
			event.Type,
			event.Message,
			event.StartedAt.UTC().UnixMilli(),
			eventMeta,
		); err != nil {
			return fmt.Errorf("insert event: %w", err)
		}
	}

	enqueuedAt := check.CheckedAt.UTC()
	if enqueuedAt.IsZero() {
		enqueuedAt = state.UpdatedAt.UTC()
	}
	if enqueuedAt.IsZero() {
		enqueuedAt = time.Now().UTC()
	}
	for _, notification := range notifications {
		if err := enqueueNotificationOutbox(ctx, tx, notification, enqueuedAt); err != nil {
			return err
		}
	}

	if err := tx.Commit(); err != nil {
		return fmt.Errorf("commit check record: %w", err)
	}
	return nil
}

func (s *Store) RecentCheckSummariesByMonitor(ctx context.Context, monitorIDs []int64, limit int) (map[int64][]model.CheckSummary, error) {
	result := make(map[int64][]model.CheckSummary, len(monitorIDs))
	if limit <= 0 {
		limit = 50
	}
	const monitorsPerQuery = 100
	for start := 0; start < len(monitorIDs); start += monitorsPerQuery {
		end := start + monitorsPerQuery
		if end > len(monitorIDs) {
			end = len(monitorIDs)
		}
		chunk := monitorIDs[start:end]
		var query strings.Builder
		query.WriteString("SELECT * FROM (")
		args := make([]any, 0, len(chunk)*2)
		for index, monitorID := range chunk {
			if index > 0 {
				query.WriteString(" UNION ALL ")
			}
			query.WriteString(`SELECT * FROM (
				SELECT monitor_id, checked_at_ms, status, latency_ms
				FROM checks
				WHERE monitor_id = ?
				ORDER BY checked_at_ms DESC, id DESC
				LIMIT ?
			)`)
			args = append(args, monitorID, limit)
		}
		query.WriteString(") ORDER BY monitor_id ASC, checked_at_ms DESC")
		rows, err := s.reader().QueryContext(ctx, query.String(), args...)
		if err != nil {
			return nil, fmt.Errorf("list recent checks by monitor: %w", err)
		}
		for rows.Next() {
			var (
				check     model.CheckSummary
				checkedAt int64
				latencyMS int64
			)
			if err := rows.Scan(&check.MonitorID, &checkedAt, &check.Status, &latencyMS); err != nil {
				rows.Close()
				return nil, fmt.Errorf("scan recent check by monitor: %w", err)
			}
			check.CheckedAt = time.UnixMilli(checkedAt).UTC()
			check.Latency = time.Duration(latencyMS) * time.Millisecond
			result[check.MonitorID] = append(result[check.MonitorID], check)
		}
		if err := rows.Err(); err != nil {
			rows.Close()
			return nil, fmt.Errorf("iterate recent checks by monitor: %w", err)
		}
		if err := rows.Close(); err != nil {
			return nil, fmt.Errorf("close recent checks by monitor: %w", err)
		}
	}
	return result, nil
}

func (s *Store) RecentCheckSummaries(ctx context.Context, monitorID int64, limit int) ([]model.CheckSummary, error) {
	if limit <= 0 {
		limit = 50
	}
	rows, err := s.reader().QueryContext(ctx, `
		SELECT monitor_id, checked_at_ms, status, latency_ms
		FROM checks
		WHERE monitor_id = ?
		ORDER BY checked_at_ms DESC, id DESC
		LIMIT ?
	`, monitorID, limit)
	if err != nil {
		return nil, fmt.Errorf("list recent checks: %w", err)
	}
	defer rows.Close()

	checks := make([]model.CheckSummary, 0, limit)
	for rows.Next() {
		var (
			check     model.CheckSummary
			checkedAt int64
			latencyMS int64
		)
		if err := rows.Scan(&check.MonitorID, &checkedAt, &check.Status, &latencyMS); err != nil {
			return nil, fmt.Errorf("scan recent check: %w", err)
		}
		check.CheckedAt = time.UnixMilli(checkedAt).UTC()
		check.Latency = time.Duration(latencyMS) * time.Millisecond
		checks = append(checks, check)
	}
	if err := rows.Err(); err != nil {
		return nil, fmt.Errorf("iterate recent checks: %w", err)
	}
	return checks, nil
}

func (s *Store) CloseOpenDownEvents(ctx context.Context, monitorID int64, at time.Time) error {
	return closeOpenDownEvents(ctx, s.db, monitorID, at)
}

func (s *Store) ResetMonitorCounters(ctx context.Context, monitorID int64, at time.Time) error {
	return resetMonitorCounters(ctx, s.db, monitorID, at)
}

func (s *Store) EnsureOpenDownEvent(ctx context.Context, monitorID int64, at time.Time, message string) error {
	if _, err := s.db.ExecContext(ctx, `
		INSERT INTO events (monitor_id, type, message, started_at_ms, meta_json)
		SELECT ?, ?, ?, ?, '{}'
		WHERE NOT EXISTS (
			SELECT 1 FROM events
			WHERE monitor_id = ? AND type = ? AND ended_at_ms IS NULL
		)
	`, monitorID, model.EventDown, message, at.UTC().UnixMilli(), monitorID, model.EventDown); err != nil {
		return fmt.Errorf("open down event: %w", err)
	}
	return nil
}

func (s *Store) OpenDownEventStart(ctx context.Context, monitorID int64) (time.Time, bool, error) {
	var startedAt int64
	err := s.reader().QueryRowContext(ctx, `
		SELECT started_at_ms FROM events
		WHERE monitor_id = ? AND type = ? AND ended_at_ms IS NULL
		ORDER BY started_at_ms DESC
		LIMIT 1
	`, monitorID, model.EventDown).Scan(&startedAt)
	if errors.Is(err, sql.ErrNoRows) {
		return time.Time{}, false, nil
	}
	if err != nil {
		return time.Time{}, false, fmt.Errorf("load open down event: %w", err)
	}
	return time.UnixMilli(startedAt).UTC(), true, nil
}

func (s *Store) RecentEvents(ctx context.Context, monitorID int64, limit int) ([]model.Event, error) {
	if limit <= 0 {
		limit = 100
	}
	query := `
		SELECT e.id, e.monitor_id, m.name, e.type, e.message, e.started_at_ms, e.ended_at_ms, e.meta_json
		FROM events e
		JOIN monitors m ON m.id = e.monitor_id
	`
	var args []any
	if monitorID > 0 {
		query += " WHERE e.monitor_id = ?"
		args = append(args, monitorID)
	}
	query += " ORDER BY e.started_at_ms DESC LIMIT ?"
	args = append(args, limit)

	rows, err := s.reader().QueryContext(ctx, query, args...)
	if err != nil {
		return nil, fmt.Errorf("list events: %w", err)
	}
	defer rows.Close()

	var events []model.Event
	for rows.Next() {
		var (
			event     model.Event
			startedAt int64
			endedAt   sql.NullInt64
		)
		if err := rows.Scan(
			&event.ID, &event.MonitorID, &event.MonitorName, &event.Type,
			&event.Message, &startedAt, &endedAt, &event.MetaJSON,
		); err != nil {
			return nil, fmt.Errorf("scan event: %w", err)
		}
		event.StartedAt = time.UnixMilli(startedAt).UTC()
		if endedAt.Valid {
			t := time.UnixMilli(endedAt.Int64).UTC()
			event.EndedAt = &t
		}
		events = append(events, event)
	}
	if err := rows.Err(); err != nil {
		return nil, fmt.Errorf("iterate events: %w", err)
	}
	return events, nil
}

func (s *Store) UptimeStats(ctx context.Context, monitorID int64, since time.Time) (model.UptimeStats, error) {
	var (
		stats      model.UptimeStats
		avgLatency float64
	)
	err := s.reader().QueryRowContext(ctx, `
		SELECT COUNT(*),
		       COALESCE(SUM(CASE WHEN status = 'up' THEN 1 ELSE 0 END), 0),
		       COALESCE(SUM(CASE WHEN status = 'warning' THEN 1 ELSE 0 END), 0),
		       COALESCE(SUM(CASE WHEN status = 'down' THEN 1 ELSE 0 END), 0),
		       COALESCE(AVG(latency_ms), 0)
		FROM checks
		WHERE monitor_id = ? AND checked_at_ms >= ?
	`, monitorID, since.UTC().UnixMilli()).Scan(
		&stats.Total, &stats.Up, &stats.Warning, &stats.Down, &avgLatency,
	)
	if err != nil {
		return model.UptimeStats{}, fmt.Errorf("get uptime stats: %w", err)
	}
	stats.AvgLatency = time.Duration(avgLatency) * time.Millisecond
	return stats, nil
}

func (s *Store) uptimeStatsForMonitors(ctx context.Context, monitorIDs []int64, since, before time.Time) (map[int64]model.UptimeStats, error) {
	result := make(map[int64]model.UptimeStats, len(monitorIDs))
	if len(monitorIDs) == 0 {
		return result, nil
	}
	args := make([]any, 0, len(monitorIDs)+2)
	args = append(args, int64Args(monitorIDs)...)
	args = append(args, since.UTC().UnixMilli())
	window := "checked_at_ms >= ?"
	if !before.IsZero() {
		window += " AND checked_at_ms < ?"
		args = append(args, before.UTC().UnixMilli())
	}
	rows, err := s.reader().QueryContext(ctx, `
		SELECT monitor_id, COUNT(*),
		       COALESCE(SUM(CASE WHEN status = 'up' THEN 1 ELSE 0 END), 0),
		       COALESCE(SUM(CASE WHEN status = 'warning' THEN 1 ELSE 0 END), 0),
		       COALESCE(SUM(CASE WHEN status = 'down' THEN 1 ELSE 0 END), 0),
		       COALESCE(SUM(latency_ms), 0)
		FROM checks
		WHERE monitor_id IN (`+idPlaceholders(len(monitorIDs))+`) AND `+window+`
		GROUP BY monitor_id
	`, args...)
	if err != nil {
		return nil, fmt.Errorf("get uptime stats for monitors: %w", err)
	}
	defer rows.Close()

	for rows.Next() {
		var (
			monitorID  int64
			stats      model.UptimeStats
			latencySum int64
		)
		if err := rows.Scan(&monitorID, &stats.Total, &stats.Up, &stats.Warning, &stats.Down, &latencySum); err != nil {
			return nil, fmt.Errorf("scan uptime stats: %w", err)
		}
		stats.LatencySumMs = latencySum
		if stats.Total > 0 {
			stats.AvgLatency = time.Duration(latencySum/int64(stats.Total)) * time.Millisecond
		}
		result[monitorID] = stats
	}
	if err := rows.Err(); err != nil {
		return nil, fmt.Errorf("iterate uptime stats: %w", err)
	}
	return result, nil
}

func (s *Store) HourlyBucketsForMonitor(ctx context.Context, monitorID int64, since time.Time) ([]model.HourBucket, error) {
	rows, err := s.reader().QueryContext(ctx, `
		SELECT (checked_at_ms / 3600000) * 3600000 AS bucket_start_ms,
		       COUNT(*),
		       COALESCE(SUM(CASE WHEN status = 'up' THEN 1 ELSE 0 END), 0),
		       COALESCE(SUM(CASE WHEN status = 'warning' THEN 1 ELSE 0 END), 0),
		       COALESCE(SUM(CASE WHEN status = 'down' THEN 1 ELSE 0 END), 0),
		       COALESCE(AVG(latency_ms), 0)
		FROM checks
		WHERE monitor_id = ? AND checked_at_ms >= ?
		GROUP BY bucket_start_ms
		ORDER BY bucket_start_ms ASC
	`, monitorID, since.UTC().UnixMilli())
	if err != nil {
		return nil, fmt.Errorf("get hourly buckets for monitor: %w", err)
	}
	defer rows.Close()

	var buckets []model.HourBucket
	for rows.Next() {
		var (
			bucket     model.HourBucket
			bucketMS   int64
			avgLatency float64
		)
		if err := rows.Scan(&bucketMS, &bucket.Total, &bucket.Up, &bucket.Warning, &bucket.Down, &avgLatency); err != nil {
			return nil, fmt.Errorf("scan hourly bucket: %w", err)
		}
		bucket.MonitorID = monitorID
		bucket.Start = time.UnixMilli(bucketMS).UTC()
		bucket.AvgLatency = time.Duration(avgLatency) * time.Millisecond
		buckets = append(buckets, bucket)
	}
	if err := rows.Err(); err != nil {
		return nil, fmt.Errorf("iterate hourly buckets: %w", err)
	}
	return buckets, nil
}

func idPlaceholders(count int) string {
	return strings.TrimSuffix(strings.Repeat("?,", count), ",")
}

func (s *Store) DeleteChecksBefore(ctx context.Context, before time.Time) error {
	if _, err := s.db.ExecContext(ctx, "DELETE FROM checks WHERE checked_at_ms < ?", before.UTC().UnixMilli()); err != nil {
		return fmt.Errorf("delete old checks: %w", err)
	}
	return nil
}

func (s *Store) DeleteEventsBefore(ctx context.Context, before time.Time) error {
	cutoff := before.UTC().UnixMilli()
	if _, err := s.db.ExecContext(ctx, `
		DELETE FROM events
		WHERE (ended_at_ms IS NOT NULL AND ended_at_ms < ?)
		   OR (type = 'up' AND started_at_ms < ?)
	`, cutoff, cutoff); err != nil {
		return fmt.Errorf("delete old events: %w", err)
	}
	return nil
}

func boolInt(value bool) int {
	if value {
		return 1
	}
	return 0
}
