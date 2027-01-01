package store

import (
	"context"
	"database/sql"
	"errors"
	"io/fs"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/fynhq/windwatch/internal/model"
)

func expectedMigrationCount(t *testing.T) int {
	t.Helper()
	entries, err := fs.ReadDir(migrationFS, "migrations")
	if err != nil {
		t.Fatalf("read migrations: %v", err)
	}
	count := 0
	for _, entry := range entries {
		if !entry.IsDir() && strings.HasSuffix(entry.Name(), ".sql") {
			count++
		}
	}
	return count
}

func assertNotifyLogContextSchema(t *testing.T, st *Store) {
	t.Helper()
	ctx := t.Context()
	var columns int
	if err := st.db.QueryRowContext(ctx, `
		SELECT COUNT(*) FROM pragma_table_info('notify_log') WHERE name IN ('monitor_id', 'kind')
	`).Scan(&columns); err != nil {
		t.Fatalf("check notify_log context columns: %v", err)
	}
	if columns != 2 {
		t.Fatalf("notify_log context columns = %d, want 2", columns)
	}
	var indexCount int
	if err := st.db.QueryRowContext(ctx, `
		SELECT COUNT(*) FROM sqlite_master WHERE type = 'index' AND name = 'notify_log_state_order'
	`).Scan(&indexCount); err != nil {
		t.Fatalf("check notify_log_state_order index: %v", err)
	}
	if indexCount != 1 {
		t.Fatalf("notify_log_state_order indexes = %d, want 1", indexCount)
	}
	rows, err := st.db.QueryContext(ctx, `
		SELECT name FROM pragma_index_info('notify_log_state_order') ORDER BY seqno
	`)
	if err != nil {
		t.Fatalf("read notify_log_state_order columns: %v", err)
	}
	var indexColumns []string
	for rows.Next() {
		var name string
		if err := rows.Scan(&name); err != nil {
			rows.Close()
			t.Fatalf("scan notify_log_state_order column: %v", err)
		}
		indexColumns = append(indexColumns, name)
	}
	if err := rows.Err(); err != nil {
		rows.Close()
		t.Fatalf("iterate notify_log_state_order columns: %v", err)
	}
	if err := rows.Close(); err != nil {
		t.Fatalf("close notify_log_state_order columns: %v", err)
	}
	if got, want := strings.Join(indexColumns, ","), "monitor_id,status,channel_id,target,id"; got != want {
		t.Fatalf("notify_log_state_order columns = %q, want %q", got, want)
	}
}

func TestMigrateFreshDatabase(t *testing.T) {
	ctx := context.Background()
	st, err := Open(filepath.Join(t.TempDir(), "fresh.db"))
	if err != nil {
		t.Fatalf("Open: %v", err)
	}
	t.Cleanup(func() { _ = st.Close() })

	if err := st.Migrate(ctx); err != nil {
		t.Fatalf("Migrate: %v", err)
	}
	if err := st.Migrate(ctx); err != nil {
		t.Fatalf("Migrate twice: %v", err)
	}

	var versions int
	if err := st.db.QueryRowContext(ctx, "SELECT COUNT(*) FROM schema_migrations").Scan(&versions); err != nil {
		t.Fatalf("count migrations: %v", err)
	}
	if versions != expectedMigrationCount(t) {
		t.Fatalf("schema versions = %d, want %d", versions, expectedMigrationCount(t))
	}

	expectedTables := []string{
		"admin", "sessions", "settings", "proxies", "monitors", "monitor_state",
		"checks", "events", "push_tokens", "cert_info",
		"notification_channels", "monitor_notifications", "notify_log",
		"notification_reminders", "rollups", "notification_outbox",
	}
	for _, table := range expectedTables {
		var count int
		if err := st.db.QueryRowContext(ctx,
			"SELECT COUNT(*) FROM sqlite_master WHERE type = 'table' AND name = ?", table).Scan(&count); err != nil {
			t.Fatalf("check table %s: %v", table, err)
		}
		if count != 1 {
			t.Fatalf("missing table %s", table)
		}
	}
	var droppedDomainTable int
	if err := st.db.QueryRowContext(ctx,
		"SELECT COUNT(*) FROM sqlite_master WHERE type = 'table' AND name = 'domain_info'").Scan(&droppedDomainTable); err != nil {
		t.Fatalf("check dropped domain table: %v", err)
	}
	if droppedDomainTable != 0 {
		t.Fatal("domain_info table should be dropped")
	}
	var cleanupIndexes int
	if err := st.db.QueryRowContext(ctx, `
		SELECT COUNT(*) FROM sqlite_master
		WHERE type = 'index' AND name IN ('events_ended_at', 'checks_cert_fingerprint')
	`).Scan(&cleanupIndexes); err != nil {
		t.Fatalf("check cleanup indexes: %v", err)
	}
	if cleanupIndexes != 2 {
		t.Fatalf("cleanup indexes = %d, want 2", cleanupIndexes)
	}

	var reminderColumns int
	if err := st.db.QueryRowContext(ctx, `
		SELECT COUNT(*) FROM pragma_table_info('monitors')
		WHERE name IN (
			'warning_reminder_count', 'warning_reminder_interval_minutes',
			'failure_reminder_count', 'failure_reminder_interval_minutes'
		)
	`).Scan(&reminderColumns); err != nil {
		t.Fatalf("check reminder columns: %v", err)
	}
	if reminderColumns != 4 {
		t.Fatalf("reminder columns = %d, want 4", reminderColumns)
	}

	var webhookFormatColumns int
	if err := st.db.QueryRowContext(ctx, `
		SELECT COUNT(*) FROM pragma_table_info('notification_channels') WHERE name = 'webhook_format'
	`).Scan(&webhookFormatColumns); err != nil {
		t.Fatalf("check webhook format column: %v", err)
	}
	if webhookFormatColumns != 1 {
		t.Fatalf("notification_channels webhook_format columns = %d, want 1", webhookFormatColumns)
	}

	var monitorNameColumns int
	if err := st.db.QueryRowContext(ctx, `
		SELECT COUNT(*) FROM pragma_table_info('notify_log') WHERE name = 'monitor_name'
	`).Scan(&monitorNameColumns); err != nil {
		t.Fatalf("check notify log monitor column: %v", err)
	}
	if monitorNameColumns != 1 {
		t.Fatalf("notify_log monitor_name columns = %d, want 1", monitorNameColumns)
	}

	var retryColumns int
	if err := st.db.QueryRowContext(ctx, `
		SELECT COUNT(*) FROM pragma_table_info('notify_log') WHERE name IN ('attempts', 'next_attempt_at_ms')
	`).Scan(&retryColumns); err != nil {
		t.Fatalf("check notify log retry columns: %v", err)
	}
	if retryColumns != 2 {
		t.Fatalf("notify_log retry columns = %d, want 2", retryColumns)
	}
	assertNotifyLogContextSchema(t, st)

	var warningContextColumns int
	if err := st.db.QueryRowContext(ctx, `
		SELECT COUNT(*) FROM pragma_table_info('monitor_state')
		WHERE name IN ('warning_context', 'failure_started_at_ms')
	`).Scan(&warningContextColumns); err != nil {
		t.Fatalf("check monitor state guard columns: %v", err)
	}
	if warningContextColumns != 2 {
		t.Fatalf("monitor_state guard columns = %d, want 2", warningContextColumns)
	}
	var configRevisionColumns int
	if err := st.db.QueryRowContext(ctx, `
		SELECT COUNT(*) FROM pragma_table_info('monitors') WHERE name = 'config_revision'
	`).Scan(&configRevisionColumns); err != nil {
		t.Fatalf("check config revision column: %v", err)
	}
	if configRevisionColumns != 1 {
		t.Fatalf("monitors config_revision columns = %d, want 1", configRevisionColumns)
	}

	setTestCipher(t, st)
	now := time.Now().UTC()
	firstProxy, err := st.CreateProxy(ctx, model.Proxy{
		Name: "Office", Type: model.ProxyHTTP, Address: "127.0.0.1:7890",
	}, "", now)
	if err != nil {
		t.Fatalf("CreateProxy: %v", err)
	}
	if _, err := st.CreateProxy(ctx, model.Proxy{
		Name: "office", Type: model.ProxyHTTP, Address: "127.0.0.1:7891",
	}, "", now); !errors.Is(err, ErrProxyNameTaken) {
		t.Fatalf("duplicate proxy error = %v, want ErrProxyNameTaken", err)
	}

	channelID, err := st.CreateNotificationChannel(ctx, model.NotificationChannel{
		Name: "Ops hook", Type: model.NotificationChannelWebhook, Enabled: true,
		WebhookURL: "https://example.com/hook",
	}, "", now)
	if err != nil {
		t.Fatalf("CreateNotificationChannel: %v", err)
	}
	channel, err := st.NotificationChannelByID(ctx, channelID)
	if err != nil || channel.Language != model.NotificationLanguageZH {
		t.Fatalf("channel language = %q err=%v", channel.Language, err)
	}
	if channel.ResolvedWebhookFormat() != model.WebhookFormatGeneric {
		t.Fatalf("default webhook format = %q", channel.WebhookFormat)
	}
	if _, err := st.CreateNotificationChannel(ctx, model.NotificationChannel{
		Name: "ops hook", Type: model.NotificationChannelWebhook, Enabled: true,
		WebhookURL: "https://example.com/other",
	}, "", now); !errors.Is(err, ErrNotificationChannelNameTaken) {
		t.Fatalf("duplicate channel error = %v, want ErrNotificationChannelNameTaken", err)
	}
	if _, err := st.CreateNotificationChannel(ctx, model.NotificationChannel{
		Name: "invalid hook", Type: model.NotificationChannelWebhook, Enabled: true,
		WebhookURL: "https://example.com/invalid", WebhookFormat: "slack",
	}, "", now); !errors.Is(err, model.ErrChannelWebhookFormat) {
		t.Fatalf("invalid webhook format error = %v, want ErrChannelWebhookFormat", err)
	}
	dingID, err := st.CreateNotificationChannel(ctx, model.NotificationChannel{
		Name: "DingTalk hook", Type: model.NotificationChannelWebhook, Enabled: true,
		WebhookURL: "https://example.com/ding", WebhookFormat: model.WebhookFormatDingTalk,
	}, "", now)
	if err != nil {
		t.Fatalf("CreateNotificationChannel with format: %v", err)
	}
	dingChannel, err := st.NotificationChannelByID(ctx, dingID)
	if err != nil || dingChannel.WebhookFormat != model.WebhookFormatDingTalk {
		t.Fatalf("webhook format round trip = %q err=%v", dingChannel.WebhookFormat, err)
	}

	monitorID, err := st.CreateMonitor(ctx, model.Monitor{
		Name: "Example", Type: model.MonitorTypeHTTP,
		HTTP:     &model.HTTPConfig{URL: "https://example.com", Method: "GET", ExpectedStatus: "200-299"},
		Interval: time.Minute, Timeout: 10 * time.Second,
		FailThreshold: 1, RecoverThreshold: 1, Enabled: true, NotifyEnabled: true,
		ProxyID:                &firstProxy,
		NotificationChannelIDs: []int64{channelID},
	}, now)
	if err != nil {
		t.Fatalf("CreateMonitor: %v", err)
	}
	monitor, err := st.MonitorByID(ctx, monitorID)
	if err != nil {
		t.Fatalf("MonitorByID: %v", err)
	}
	if monitor.ProxyID == nil || *monitor.ProxyID != firstProxy ||
		len(monitor.NotificationChannelIDs) != 1 || monitor.NotificationChannelIDs[0] != channelID {
		t.Fatalf("monitor relations = %+v", monitor)
	}

	if err := st.DeleteNotificationChannel(ctx, channelID); err != nil {
		t.Fatalf("DeleteNotificationChannel: %v", err)
	}
	monitor, err = st.MonitorByID(ctx, monitorID)
	if err != nil {
		t.Fatalf("MonitorByID after channel delete: %v", err)
	}
	if len(monitor.NotificationChannelIDs) != 0 {
		t.Fatalf("monitor channel links survived delete: %v", monitor.NotificationChannelIDs)
	}

	if err := st.DeleteProxy(ctx, firstProxy); err != nil {
		t.Fatalf("DeleteProxy: %v", err)
	}
	monitor, err = st.MonitorByID(ctx, monitorID)
	if err != nil {
		t.Fatalf("MonitorByID after proxy delete: %v", err)
	}
	if monitor.ProxyID != nil {
		t.Fatalf("monitor proxy reference survived delete: %v", monitor.ProxyID)
	}

	var foreignKeys int
	if err := st.db.QueryRowContext(ctx, "PRAGMA foreign_keys").Scan(&foreignKeys); err != nil {
		t.Fatalf("foreign_keys pragma: %v", err)
	}
	if foreignKeys != 1 {
		t.Fatal("foreign keys are not enabled")
	}
}

func TestMigrateAddsNotificationRetryColumns(t *testing.T) {
	ctx := t.Context()
	path := filepath.Join(t.TempDir(), "upgrade.db")

	db, err := sql.Open("sqlite", path)
	if err != nil {
		t.Fatalf("open v1 database: %v", err)
	}
	script, err := migrationFS.ReadFile("migrations/0001_init.sql")
	if err != nil {
		db.Close()
		t.Fatalf("read 0001 migration: %v", err)
	}
	if _, err := db.ExecContext(ctx, string(script)); err != nil {
		db.Close()
		t.Fatalf("apply 0001 migration: %v", err)
	}
	if _, err := db.ExecContext(ctx, "CREATE TABLE schema_migrations (version INTEGER PRIMARY KEY, applied_at_ms INTEGER NOT NULL)"); err != nil {
		db.Close()
		t.Fatalf("create schema_migrations: %v", err)
	}
	if _, err := db.ExecContext(ctx, "INSERT INTO schema_migrations (version, applied_at_ms) VALUES (1, ?)", time.Now().UTC().UnixMilli()); err != nil {
		db.Close()
		t.Fatalf("record v1 migration: %v", err)
	}
	if err := db.Close(); err != nil {
		t.Fatalf("close v1 database: %v", err)
	}

	st, err := Open(path)
	if err != nil {
		t.Fatalf("Open upgraded database: %v", err)
	}
	defer st.Close()
	if err := st.Migrate(ctx); err != nil {
		t.Fatalf("Migrate v1 database: %v", err)
	}

	var retryColumns int
	if err := st.db.QueryRowContext(ctx, `
		SELECT COUNT(*) FROM pragma_table_info('notify_log') WHERE name IN ('attempts', 'next_attempt_at_ms')
	`).Scan(&retryColumns); err != nil {
		t.Fatalf("check upgraded notify_log columns: %v", err)
	}
	if retryColumns != 2 {
		t.Fatalf("upgraded notify_log retry columns = %d, want 2", retryColumns)
	}
	var guardColumns int
	if err := st.db.QueryRowContext(ctx, `
		SELECT
			(SELECT COUNT(*) FROM pragma_table_info('monitors') WHERE name = 'config_revision') +
			(SELECT COUNT(*) FROM pragma_table_info('monitor_state') WHERE name = 'failure_started_at_ms')
	`).Scan(&guardColumns); err != nil {
		t.Fatalf("check upgraded guard columns: %v", err)
	}
	if guardColumns != 2 {
		t.Fatalf("upgraded guard columns = %d, want 2", guardColumns)
	}
	assertNotifyLogContextSchema(t, st)
	var versions int
	if err := st.db.QueryRowContext(ctx, "SELECT COUNT(*) FROM schema_migrations").Scan(&versions); err != nil {
		t.Fatalf("count upgraded migrations: %v", err)
	}
	if versions != expectedMigrationCount(t) {
		t.Fatalf("upgraded schema versions = %d, want %d", versions, expectedMigrationCount(t))
	}
}

func TestMigrateAddsNotifyLogContextToSchemaEight(t *testing.T) {
	ctx := t.Context()
	path := filepath.Join(t.TempDir(), "notify-log-context.db")

	db, err := sql.Open("sqlite", path)
	if err != nil {
		t.Fatalf("open schema 8 database: %v", err)
	}
	for _, name := range []string{
		"0001_init.sql",
		"0002_notification_retry.sql",
		"0003_cleanup_indexes.sql",
		"0004_warning_context.sql",
		"0005_notification_outbox.sql",
		"0006_drop_domain_info.sql",
		"0007_result_guards.sql",
		"0008_outbox_monitor_order.sql",
	} {
		script, err := migrationFS.ReadFile("migrations/" + name)
		if err != nil {
			db.Close()
			t.Fatalf("read %s: %v", name, err)
		}
		if _, err := db.ExecContext(ctx, string(script)); err != nil {
			db.Close()
			t.Fatalf("apply %s: %v", name, err)
		}
	}
	if _, err := db.ExecContext(ctx, "CREATE TABLE schema_migrations (version INTEGER PRIMARY KEY, applied_at_ms INTEGER NOT NULL)"); err != nil {
		db.Close()
		t.Fatalf("create schema_migrations: %v", err)
	}
	nowMS := time.Now().UTC().UnixMilli()
	for version := 1; version <= 8; version++ {
		if _, err := db.ExecContext(ctx, "INSERT INTO schema_migrations (version, applied_at_ms) VALUES (?, ?)", version, nowMS); err != nil {
			db.Close()
			t.Fatalf("record migration %d: %v", version, err)
		}
	}
	if _, err := db.ExecContext(ctx, `
		INSERT INTO notify_log (
			dedupe_key, channel, channel_id, channel_name, monitor_name, target,
			status, error, payload, created_at_ms, sent_at_ms, attempts, next_attempt_at_ms
		) VALUES ('legacy-row', 'webhook', 1, 'Legacy hook', 'Legacy monitor', 'legacy-target',
			'sent', '', '{}', 1000, 2000, 1, NULL)
	`); err != nil {
		db.Close()
		t.Fatalf("seed legacy notify_log row: %v", err)
	}
	if err := db.Close(); err != nil {
		t.Fatalf("close schema 8 database: %v", err)
	}

	st, err := Open(path)
	if err != nil {
		t.Fatalf("Open upgraded database: %v", err)
	}
	defer st.Close()
	if err := st.Migrate(ctx); err != nil {
		t.Fatalf("Migrate schema 8 database: %v", err)
	}
	assertNotifyLogContextSchema(t, st)

	var monitorID int64
	var kind, status string
	if err := st.db.QueryRowContext(ctx, `
		SELECT monitor_id, kind, status FROM notify_log WHERE dedupe_key = 'legacy-row'
	`).Scan(&monitorID, &kind, &status); err != nil {
		t.Fatalf("read upgraded legacy notify_log row: %v", err)
	}
	if monitorID != 0 || kind != "" || status != "sent" {
		t.Fatalf("upgraded legacy row = monitor_id %d kind %q status %q, want 0, \"\", \"sent\"", monitorID, kind, status)
	}

	if _, err := st.db.ExecContext(ctx, `
		INSERT INTO notify_log (dedupe_key, channel, target, status, created_at_ms)
		VALUES ('post-migration-row', 'webhook', 'new-target', 'pending', 3000)
	`); err != nil {
		t.Fatalf("insert notify_log row with default context columns: %v", err)
	}
	if err := st.db.QueryRowContext(ctx, `
		SELECT monitor_id, kind FROM notify_log WHERE dedupe_key = 'post-migration-row'
	`).Scan(&monitorID, &kind); err != nil {
		t.Fatalf("read default context columns: %v", err)
	}
	if monitorID != 0 || kind != "" {
		t.Fatalf("default context columns = monitor_id %d kind %q, want 0, \"\"", monitorID, kind)
	}

	var versions int
	if err := st.db.QueryRowContext(ctx, "SELECT COUNT(*) FROM schema_migrations").Scan(&versions); err != nil {
		t.Fatalf("count upgraded migrations: %v", err)
	}
	if versions != expectedMigrationCount(t) {
		t.Fatalf("upgraded schema versions = %d, want %d", versions, expectedMigrationCount(t))
	}
	var versionNine int
	if err := st.db.QueryRowContext(ctx, "SELECT COUNT(*) FROM schema_migrations WHERE version = 9").Scan(&versionNine); err != nil {
		t.Fatalf("check migration 0009 version: %v", err)
	}
	if versionNine != 1 {
		t.Fatalf("migration 0009 records = %d, want 1", versionNine)
	}
}
