package store

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"time"

	"github.com/fynhq/windwatch/internal/model"
	"github.com/fynhq/windwatch/internal/secret"
)

var ErrResultStale = errors.New("monitor changed while result was pending")

type ResultGuard struct {
	Versioned        bool
	ExpectedRevision int64
	RequireEnabled   bool
}

type ReminderGuard struct {
	ResultGuard
	Status      model.MonitorStatus
	StatusSince time.Time
}

func verifyResultGuard(ctx context.Context, tx *sql.Tx, monitorID int64, guard ResultGuard) error {
	if !guard.Versioned {
		return nil
	}
	var (
		enabled  int
		revision int64
	)
	err := tx.QueryRowContext(ctx,
		"SELECT enabled, config_revision FROM monitors WHERE id = ?", monitorID,
	).Scan(&enabled, &revision)
	if errors.Is(err, sql.ErrNoRows) {
		return ErrNotFound
	}
	if err != nil {
		return fmt.Errorf("verify monitor result guard: %w", err)
	}
	if revision != guard.ExpectedRevision || (guard.RequireEnabled && enabled == 0) {
		return ErrResultStale
	}
	return nil
}

func verifyReminderGuard(ctx context.Context, tx *sql.Tx, monitorID int64, guard ReminderGuard) error {
	if err := verifyResultGuard(ctx, tx, monitorID, guard.ResultGuard); err != nil {
		return err
	}
	if !guard.Versioned {
		return nil
	}
	var (
		status      model.MonitorStatus
		statusSince int64
	)
	err := tx.QueryRowContext(ctx,
		"SELECT status, status_since_ms FROM monitor_state WHERE monitor_id = ?", monitorID,
	).Scan(&status, &statusSince)
	if errors.Is(err, sql.ErrNoRows) {
		return ErrResultStale
	}
	if err != nil {
		return fmt.Errorf("verify reminder guard: %w", err)
	}
	if status != guard.Status || statusSince != guard.StatusSince.UTC().UnixMilli() {
		return ErrResultStale
	}
	return nil
}

const monitorSelect = `
	SELECT
		m.id, m.name, m.type, m.config_json,
		m.interval_seconds, m.timeout_seconds,
		m.fail_threshold, m.recover_threshold,
		m.warning_reminder_count, m.warning_reminder_interval_minutes,
		m.failure_reminder_count, m.failure_reminder_interval_minutes,
		m.notify_enabled, m.enabled, m.proxy_id, m.config_revision,
		m.created_at_ms, m.updated_at_ms,
		ms.status, ms.status_since_ms, ms.last_check_ms, ms.last_error,
		ms.consecutive_failures, ms.consecutive_successes, ms.failure_started_at_ms,
		ms.updated_at_ms, ms.warning_context
	FROM monitors m
	LEFT JOIN monitor_state ms ON ms.monitor_id = m.id
`

type scanner interface {
	Scan(dest ...any) error
}

func scanMonitor(row scanner) (model.Monitor, error) {
	var (
		monitor              model.Monitor
		configJSON           string
		intervalSeconds      int64
		timeoutSeconds       int64
		notifyEnabled        int
		enabled              int
		proxyID              sql.NullInt64
		createdAtMS          int64
		updatedAtMS          int64
		warningCount         int
		warningInterval      int64
		failureCount         int
		failureInterval      int64
		stateStatus          sql.NullString
		statusSinceMS        sql.NullInt64
		lastCheckMS          sql.NullInt64
		lastError            sql.NullString
		consecutiveFailures  sql.NullInt64
		consecutiveSuccesses sql.NullInt64
		failureStartedAtMS   sql.NullInt64
		stateUpdatedAtMS     sql.NullInt64
		warningContext       sql.NullString
	)
	err := row.Scan(
		&monitor.ID, &monitor.Name, &monitor.Type, &configJSON,
		&intervalSeconds, &timeoutSeconds,
		&monitor.FailThreshold, &monitor.RecoverThreshold,
		&warningCount, &warningInterval, &failureCount, &failureInterval,
		&notifyEnabled, &enabled, &proxyID, &monitor.ConfigRevision,
		&createdAtMS, &updatedAtMS,
		&stateStatus, &statusSinceMS, &lastCheckMS, &lastError,
		&consecutiveFailures, &consecutiveSuccesses, &failureStartedAtMS,
		&stateUpdatedAtMS, &warningContext,
	)
	if errors.Is(err, sql.ErrNoRows) {
		return model.Monitor{}, ErrNotFound
	}
	if err != nil {
		return model.Monitor{}, fmt.Errorf("scan monitor: %w", err)
	}

	monitor.Interval = time.Duration(intervalSeconds) * time.Second
	monitor.Timeout = time.Duration(timeoutSeconds) * time.Second
	monitor.Reminders = model.NotificationPolicy{
		WarningReminderCount:    warningCount,
		WarningReminderInterval: time.Duration(warningInterval) * time.Minute,
		FailureReminderCount:    failureCount,
		FailureReminderInterval: time.Duration(failureInterval) * time.Minute,
	}.Normalized()
	monitor.NotifyEnabled = notifyEnabled != 0
	monitor.Enabled = enabled != 0
	if proxyID.Valid {
		id := proxyID.Int64
		monitor.ProxyID = &id
	}
	monitor.CreatedAt = time.UnixMilli(createdAtMS).UTC()
	monitor.UpdatedAt = time.UnixMilli(updatedAtMS).UTC()
	if err := monitor.DecodeConfig([]byte(configJSON)); err != nil {
		return model.Monitor{}, err
	}

	monitor.State.Status = model.StatusPending
	monitor.State.StatusSince = monitor.CreatedAt
	monitor.State.UpdatedAt = monitor.CreatedAt
	if stateStatus.Valid {
		monitor.State.Status = model.MonitorStatus(stateStatus.String)
		if statusSinceMS.Valid {
			monitor.State.StatusSince = time.UnixMilli(statusSinceMS.Int64).UTC()
		}
		if lastCheckMS.Valid {
			monitor.State.LastCheck = time.UnixMilli(lastCheckMS.Int64).UTC()
		}
		monitor.State.LastError = lastError.String
		if consecutiveFailures.Valid {
			monitor.State.ConsecutiveFailures = int(consecutiveFailures.Int64)
		}
		if consecutiveSuccesses.Valid {
			monitor.State.ConsecutiveSuccesses = int(consecutiveSuccesses.Int64)
		}
		if failureStartedAtMS.Valid && failureStartedAtMS.Int64 > 0 {
			monitor.State.FailureStartedAt = time.UnixMilli(failureStartedAtMS.Int64).UTC()
		}
		if stateUpdatedAtMS.Valid {
			monitor.State.UpdatedAt = time.UnixMilli(stateUpdatedAtMS.Int64).UTC()
		}
		monitor.State.WarningContext = warningContext.String
	}
	return monitor, nil
}

func (s *Store) ListMonitors(ctx context.Context) ([]model.Monitor, error) {
	rows, err := s.reader().QueryContext(ctx, monitorSelect+" ORDER BY m.id ASC")
	if err != nil {
		return nil, fmt.Errorf("list monitors: %w", err)
	}

	var monitors []model.Monitor
	for rows.Next() {
		monitor, err := scanMonitor(rows)
		if err != nil {
			rows.Close()
			return nil, err
		}
		monitors = append(monitors, monitor)
	}
	if err := rows.Err(); err != nil {
		rows.Close()
		return nil, fmt.Errorf("iterate monitors: %w", err)
	}
	if err := rows.Close(); err != nil {
		return nil, fmt.Errorf("close monitors: %w", err)
	}
	return monitors, nil
}

func (s *Store) MonitorByID(ctx context.Context, id int64) (model.Monitor, error) {
	return s.monitorByID(ctx, id, true)
}

func (s *Store) MonitorConfigByID(ctx context.Context, id int64) (model.Monitor, error) {
	return s.monitorByID(ctx, id, false)
}

func (s *Store) monitorByID(ctx context.Context, id int64, withChannels bool) (model.Monitor, error) {
	row := s.reader().QueryRowContext(ctx, monitorSelect+" WHERE m.id = ?", id)
	monitor, err := scanMonitor(row)
	if err != nil {
		return model.Monitor{}, err
	}
	if !withChannels {
		return monitor, nil
	}
	monitors := []model.Monitor{monitor}
	if err := s.attachNotificationChannels(ctx, monitors); err != nil {
		return model.Monitor{}, err
	}
	return monitors[0], nil
}

func (s *Store) MonitorsByIDs(ctx context.Context, ids []int64) ([]model.Monitor, error) {
	if len(ids) == 0 {
		return nil, nil
	}
	args := make([]any, 0, len(ids))
	for _, id := range ids {
		args = append(args, id)
	}
	rows, err := s.reader().QueryContext(ctx, monitorSelect+" WHERE m.id IN ("+idPlaceholders(len(ids))+") ORDER BY m.id ASC", args...)
	if err != nil {
		return nil, fmt.Errorf("list monitors by ids: %w", err)
	}

	monitors := make([]model.Monitor, 0, len(ids))
	for rows.Next() {
		monitor, err := scanMonitor(rows)
		if err != nil {
			rows.Close()
			return nil, err
		}
		monitors = append(monitors, monitor)
	}
	if err := rows.Err(); err != nil {
		rows.Close()
		return nil, fmt.Errorf("iterate monitors by ids: %w", err)
	}
	if err := rows.Close(); err != nil {
		return nil, fmt.Errorf("close monitors by ids: %w", err)
	}
	return monitors, nil
}

func (s *Store) attachNotificationChannels(ctx context.Context, monitors []model.Monitor) error {
	if len(monitors) == 0 {
		return nil
	}
	ids := make([]int64, 0, len(monitors))
	byID := make(map[int64]int, len(monitors))
	for index := range monitors {
		ids = append(ids, monitors[index].ID)
		byID[monitors[index].ID] = index
	}
	rows, err := s.reader().QueryContext(ctx, `
		SELECT mn.monitor_id, mn.channel_id, c.enabled
		FROM monitor_notifications mn
		JOIN notification_channels c ON c.id = mn.channel_id
		WHERE mn.monitor_id IN (`+idPlaceholders(len(ids))+`)
		ORDER BY mn.monitor_id ASC, mn.channel_id ASC
	`, int64Args(ids)...)
	if err != nil {
		return fmt.Errorf("list monitor notification channels: %w", err)
	}
	defer rows.Close()

	for rows.Next() {
		var (
			monitorID, channelID int64
			enabled              int
		)
		if err := rows.Scan(&monitorID, &channelID, &enabled); err != nil {
			return fmt.Errorf("scan monitor notification channel: %w", err)
		}
		if index, ok := byID[monitorID]; ok {
			monitors[index].NotificationChannelIDs = append(monitors[index].NotificationChannelIDs, channelID)
			if enabled != 0 {
				monitors[index].EnabledNotificationChannelIDs = append(monitors[index].EnabledNotificationChannelIDs, channelID)
			}
		}
	}
	if err := rows.Err(); err != nil {
		return fmt.Errorf("iterate monitor notification channels: %w", err)
	}
	return nil
}

func int64Args(ids []int64) []any {
	args := make([]any, len(ids))
	for index, id := range ids {
		args[index] = id
	}
	return args
}

func (s *Store) CreateMonitor(ctx context.Context, monitor model.Monitor, now time.Time) (int64, error) {
	return s.createMonitor(ctx, monitor, now, "")
}

func (s *Store) CreateMonitorWithPushToken(ctx context.Context, monitor model.Monitor, token string, now time.Time) (int64, error) {
	if monitor.Type != model.MonitorTypePush || token == "" {
		return 0, errors.New("push token is required for a Push monitor")
	}
	return s.createMonitor(ctx, monitor, now, token)
}

func (s *Store) createMonitor(ctx context.Context, monitor model.Monitor, now time.Time, token string) (int64, error) {
	if err := monitor.Validate(); err != nil {
		return 0, err
	}
	configJSON, err := monitor.ConfigJSON()
	if err != nil {
		return 0, err
	}
	reminders := monitor.Reminders.Normalized()

	now = now.UTC()
	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return 0, fmt.Errorf("begin monitor creation: %w", err)
	}
	defer tx.Rollback()

	var count int
	if err := tx.QueryRowContext(ctx, "SELECT COUNT(*) FROM monitors").Scan(&count); err != nil {
		return 0, fmt.Errorf("count monitors for creation: %w", err)
	}
	if count >= model.MaxMonitors {
		return 0, ErrMonitorLimit
	}

	result, err := tx.ExecContext(ctx, `
		INSERT INTO monitors (
			name, type, config_json, interval_seconds, timeout_seconds,
			fail_threshold, recover_threshold,
			warning_reminder_count, warning_reminder_interval_minutes,
			failure_reminder_count, failure_reminder_interval_minutes,
			notify_enabled, enabled, proxy_id,
			created_at_ms, updated_at_ms
		) VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?)
	`,
		monitor.Name,
		monitor.Type,
		string(configJSON),
		int64(monitor.Interval/time.Second),
		int64(monitor.Timeout/time.Second),
		monitor.FailThreshold,
		monitor.RecoverThreshold,
		reminders.WarningReminderCount,
		int64(reminders.WarningReminderInterval/time.Minute),
		reminders.FailureReminderCount,
		int64(reminders.FailureReminderInterval/time.Minute),
		boolInt(monitor.NotifyEnabled),
		boolInt(monitor.Enabled),
		monitor.ProxyID,
		now.UnixMilli(),
		now.UnixMilli(),
	)
	if err != nil {
		return 0, fmt.Errorf("insert monitor: %w", err)
	}
	id, err := result.LastInsertId()
	if err != nil {
		return 0, fmt.Errorf("read monitor id: %w", err)
	}
	if _, err := tx.ExecContext(ctx, `
		INSERT INTO monitor_state (
			monitor_id, status, status_since_ms, last_error,
			consecutive_failures, consecutive_successes, updated_at_ms
		) VALUES (?, ?, ?, '', 0, 0, ?)
	`, id, model.StatusPending, now.UnixMilli(), now.UnixMilli()); err != nil {
		return 0, fmt.Errorf("insert monitor state: %w", err)
	}
	if token != "" {
		tokenEnc, err := s.sealSecret(secret.StoragePushToken, id, token)
		if err != nil {
			return 0, fmt.Errorf("encrypt push token: %w", err)
		}
		if _, err := tx.ExecContext(ctx, `
			INSERT INTO push_tokens (monitor_id, token_hash, token_enc, created_at_ms)
			VALUES (?, ?, ?, ?)
		`, id, secret.HashToken(token), tokenEnc, now.UnixMilli()); err != nil {
			return 0, fmt.Errorf("insert push token: %w", err)
		}
	}
	if err := insertMonitorNotificationChannels(ctx, tx, id, monitor.NotificationChannelIDs); err != nil {
		return 0, err
	}
	if err := tx.Commit(); err != nil {
		return 0, fmt.Errorf("commit monitor creation: %w", err)
	}
	return id, nil
}

func (s *Store) UpdateMonitor(ctx context.Context, monitor model.Monitor, now time.Time) error {
	if err := monitor.Validate(); err != nil {
		return err
	}
	configJSON, err := monitor.ConfigJSON()
	if err != nil {
		return err
	}
	reminders := monitor.Reminders.Normalized()
	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return fmt.Errorf("begin monitor update: %w", err)
	}
	defer tx.Rollback()

	result, err := tx.ExecContext(ctx, `
		UPDATE monitors SET
			name = ?, config_json = ?, interval_seconds = ?, timeout_seconds = ?,
			fail_threshold = ?, recover_threshold = ?,
			warning_reminder_count = ?, warning_reminder_interval_minutes = ?,
			failure_reminder_count = ?, failure_reminder_interval_minutes = ?,
			notify_enabled = ?, proxy_id = ?, config_revision = config_revision + 1, updated_at_ms = ?
		WHERE id = ?
	`,
		monitor.Name,
		string(configJSON),
		int64(monitor.Interval/time.Second),
		int64(monitor.Timeout/time.Second),
		monitor.FailThreshold,
		monitor.RecoverThreshold,
		reminders.WarningReminderCount,
		int64(reminders.WarningReminderInterval/time.Minute),
		reminders.FailureReminderCount,
		int64(reminders.FailureReminderInterval/time.Minute),
		boolInt(monitor.NotifyEnabled),
		monitor.ProxyID,
		now.UTC().UnixMilli(),
		monitor.ID,
	)
	if err != nil {
		return fmt.Errorf("update monitor: %w", err)
	}
	affected, err := result.RowsAffected()
	if err != nil {
		return fmt.Errorf("update monitor rows: %w", err)
	}
	if affected == 0 {
		return ErrNotFound
	}
	if _, err := tx.ExecContext(ctx, "DELETE FROM monitor_notifications WHERE monitor_id = ?", monitor.ID); err != nil {
		return fmt.Errorf("clear monitor notification channels: %w", err)
	}
	if err := insertMonitorNotificationChannels(ctx, tx, monitor.ID, monitor.NotificationChannelIDs); err != nil {
		return err
	}
	if err := tx.Commit(); err != nil {
		return fmt.Errorf("commit monitor update: %w", err)
	}
	return nil
}

func insertMonitorNotificationChannels(ctx context.Context, tx *sql.Tx, monitorID int64, channelIDs []int64) error {
	seen := make(map[int64]struct{}, len(channelIDs))
	for _, channelID := range channelIDs {
		if channelID <= 0 {
			continue
		}
		if _, ok := seen[channelID]; ok {
			continue
		}
		seen[channelID] = struct{}{}
		if _, err := tx.ExecContext(ctx, `
			INSERT INTO monitor_notifications (monitor_id, channel_id) VALUES (?, ?)
		`, monitorID, channelID); err != nil {
			return fmt.Errorf("link monitor notification channel: %w", err)
		}
	}
	return nil
}

func (s *Store) SetMonitorEnabledWithReset(ctx context.Context, monitorID int64, enabled bool, at time.Time) error {
	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return fmt.Errorf("begin monitor toggle: %w", err)
	}
	defer tx.Rollback()

	var monitorType model.MonitorType
	if err := tx.QueryRowContext(ctx, "SELECT type FROM monitors WHERE id = ?", monitorID).Scan(&monitorType); err != nil {
		if errors.Is(err, sql.ErrNoRows) {
			return ErrNotFound
		}
		return fmt.Errorf("load monitor type for toggle: %w", err)
	}
	if _, err := tx.ExecContext(ctx, `
		UPDATE monitors
		SET enabled = ?, config_revision = config_revision + 1, updated_at_ms = ?
		WHERE id = ?
	`, boolInt(enabled), at.UTC().UnixMilli(), monitorID); err != nil {
		return fmt.Errorf("set monitor enabled: %w", err)
	}
	now := at.UTC()
	if !enabled {
		if _, err := tx.ExecContext(ctx, "DELETE FROM notification_reminders WHERE monitor_id = ?", monitorID); err != nil {
			return fmt.Errorf("clear reminder states after pause: %w", err)
		}
	}
	if err := closeOpenDownEvents(ctx, tx, monitorID, now); err != nil {
		return err
	}
	if err := resetMonitorCounters(ctx, tx, monitorID, now); err != nil {
		return err
	}
	if enabled {
		if err := resetActiveEpisode(ctx, tx, monitorID, now); err != nil {
			return err
		}
		if monitorType == model.MonitorTypePush {
			if _, err := tx.ExecContext(ctx, `
				UPDATE push_tokens SET last_heartbeat_ms = ?
				WHERE monitor_id = ? AND last_heartbeat_ms IS NOT NULL
			`, now.UnixMilli(), monitorID); err != nil {
				return fmt.Errorf("reset push heartbeat after resume: %w", err)
			}
		}
	}
	if err := tx.Commit(); err != nil {
		return fmt.Errorf("commit monitor toggle: %w", err)
	}
	return nil
}

func (s *Store) DeleteMonitor(ctx context.Context, id int64) error {
	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return fmt.Errorf("begin monitor deletion: %w", err)
	}
	defer tx.Rollback()

	result, err := tx.ExecContext(ctx, "DELETE FROM monitors WHERE id = ?", id)
	if err != nil {
		return fmt.Errorf("delete monitor: %w", err)
	}
	affected, err := result.RowsAffected()
	if err != nil {
		return fmt.Errorf("delete monitor rows: %w", err)
	}
	if affected == 0 {
		return ErrNotFound
	}

	patterns := model.NotificationLikePatternsForMonitor(id)
	args := make([]any, 0, len(patterns)+1)
	args = append(args, id)
	query := "DELETE FROM notify_log WHERE status = 'pending' AND (monitor_id = ? OR (monitor_id = 0 AND ("
	for index, pattern := range patterns {
		if index > 0 {
			query += " OR "
		}
		query += "dedupe_key LIKE ?"
		args = append(args, pattern)
	}
	query += ")))"
	if _, err := tx.ExecContext(ctx, query, args...); err != nil {
		return fmt.Errorf("delete pending monitor notifications: %w", err)
	}
	if _, err := tx.ExecContext(ctx, "DELETE FROM notification_outbox WHERE monitor_id = ?", id); err != nil {
		return fmt.Errorf("delete monitor notification outbox: %w", err)
	}
	if err := tx.Commit(); err != nil {
		return fmt.Errorf("commit monitor deletion: %w", err)
	}
	return nil
}
