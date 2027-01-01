package store

import (
	"context"
	"errors"
	"fmt"
	"testing"
	"time"

	"github.com/fynhq/windwatch/internal/model"
)

func testHTTPMonitor(url string) model.Monitor {
	return model.Monitor{
		Name:             "Example HTTP",
		Type:             model.MonitorTypeHTTP,
		HTTP:             &model.HTTPConfig{URL: url, Method: "GET", ExpectedStatus: "200-299", FollowRedirects: true},
		Interval:         60 * time.Second,
		Timeout:          10 * time.Second,
		FailThreshold:    2,
		RecoverThreshold: 1,
		NotifyEnabled:    true,
		Enabled:          true,
	}
}

func TestMonitorCRUD(t *testing.T) {
	ctx := context.Background()
	st := openTestStore(t)
	if err := st.Migrate(ctx); err != nil {
		t.Fatalf("Migrate: %v", err)
	}

	now := time.Date(2026, 10, 24, 12, 0, 0, 0, time.UTC)
	id, err := st.CreateMonitor(ctx, testHTTPMonitor("https://example.com"), now)
	if err != nil {
		t.Fatalf("CreateMonitor: %v", err)
	}
	if id <= 0 {
		t.Fatalf("monitor id = %d", id)
	}

	monitor, err := st.MonitorByID(ctx, id)
	if err != nil {
		t.Fatalf("MonitorByID: %v", err)
	}
	if monitor.Name != "Example HTTP" || monitor.HTTP == nil || monitor.HTTP.URL != "https://example.com" {
		t.Fatalf("unexpected monitor: %+v", monitor)
	}
	if monitor.State.Status != model.StatusPending {
		t.Fatalf("initial status = %q", monitor.State.Status)
	}

	monitor.Name = "Renamed HTTP"
	monitor.Interval = 120 * time.Second
	if err := st.UpdateMonitor(ctx, monitor, now.Add(time.Minute)); err != nil {
		t.Fatalf("UpdateMonitor: %v", err)
	}
	updated, err := st.MonitorByID(ctx, id)
	if err != nil {
		t.Fatalf("MonitorByID after update: %v", err)
	}
	if updated.Name != "Renamed HTTP" || updated.Interval != 120*time.Second {
		t.Fatalf("update was not persisted: %+v", updated)
	}

	if err := st.SetMonitorEnabledWithReset(ctx, id, false, now.Add(2*time.Minute)); err != nil {
		t.Fatalf("SetMonitorEnabledWithReset: %v", err)
	}
	monitors, err := st.ListMonitors(ctx)
	if err != nil {
		t.Fatalf("ListMonitors: %v", err)
	}
	if len(monitors) != 1 || monitors[0].Enabled {
		t.Fatalf("unexpected monitors: %+v", monitors)
	}

	if err := st.DeleteMonitor(ctx, id); err != nil {
		t.Fatalf("DeleteMonitor: %v", err)
	}
	if _, err := st.MonitorByID(ctx, id); !errors.Is(err, ErrNotFound) {
		t.Fatalf("deleted monitor error = %v, want ErrNotFound", err)
	}
	if err := st.DeleteMonitor(ctx, id); !errors.Is(err, ErrNotFound) {
		t.Fatalf("second delete error = %v, want ErrNotFound", err)
	}
}

func TestRecordCheckAndHistory(t *testing.T) {
	ctx := context.Background()
	st := openTestStore(t)
	if err := st.Migrate(ctx); err != nil {
		t.Fatalf("Migrate: %v", err)
	}

	now := time.Date(2026, 10, 24, 12, 0, 0, 0, time.UTC)
	id, err := st.CreateMonitor(ctx, testHTTPMonitor("https://example.com"), now)
	if err != nil {
		t.Fatalf("CreateMonitor: %v", err)
	}

	upState := model.MonitorState{
		Status:               model.StatusUp,
		StatusSince:          now,
		LastCheck:            now,
		ConsecutiveSuccesses: 1,
		UpdatedAt:            now,
	}
	if err := st.RecordCheck(ctx, model.Check{
		MonitorID:  id,
		CheckedAt:  now,
		Status:     model.CheckUp,
		Latency:    42 * time.Millisecond,
		HTTPStatus: 200,
		MetaJSON:   `{"final_url":"https://example.com"}`,
	}, upState, nil, false); err != nil {
		t.Fatalf("RecordCheck up: %v", err)
	}

	downAt := now.Add(time.Minute)
	downState := model.MonitorState{
		Status:              model.StatusDown,
		StatusSince:         downAt,
		LastCheck:           downAt,
		LastError:           "connection refused",
		ConsecutiveFailures: 2,
		UpdatedAt:           downAt,
	}
	if err := st.RecordCheck(ctx, model.Check{
		MonitorID:    id,
		CheckedAt:    downAt,
		Status:       model.CheckDown,
		Latency:      80 * time.Millisecond,
		ErrorKind:    model.ErrorKindConnectionRefused,
		ErrorMessage: "connection refused",
		MetaJSON:     "{}",
	}, downState, &model.Event{
		MonitorID: id,
		Type:      model.EventDown,
		Message:   "connection refused",
		StartedAt: downAt,
		MetaJSON:  "{}",
	}, false); err != nil {
		t.Fatalf("RecordCheck down: %v", err)
	}
	openStart, open, err := st.OpenDownEventStart(ctx, id)
	if err != nil || !open || !openStart.Equal(downAt) {
		t.Fatalf("OpenDownEventStart = %s, %v, %v", openStart, open, err)
	}

	recoveryAt := now.Add(2 * time.Minute)
	recoveredState := model.MonitorState{
		Status:               model.StatusUp,
		StatusSince:          recoveryAt,
		LastCheck:            recoveryAt,
		ConsecutiveSuccesses: 1,
		UpdatedAt:            recoveryAt,
	}
	if err := st.RecordCheck(ctx, model.Check{
		MonitorID:  id,
		CheckedAt:  recoveryAt,
		Status:     model.CheckUp,
		Latency:    20 * time.Millisecond,
		HTTPStatus: 200,
		MetaJSON:   "{}",
	}, recoveredState, &model.Event{
		MonitorID: id,
		Type:      model.EventUp,
		StartedAt: recoveryAt,
		MetaJSON:  "{}",
	}, true); err != nil {
		t.Fatalf("RecordCheck recovery: %v", err)
	}
	if _, open, err := st.OpenDownEventStart(ctx, id); err != nil || open {
		t.Fatalf("open down event after recovery = %v, %v", open, err)
	}

	stored, err := st.MonitorByID(ctx, id)
	if err != nil {
		t.Fatalf("MonitorByID: %v", err)
	}
	if stored.State.Status != model.StatusUp || stored.State.LastError != "" {
		t.Fatalf("unexpected state: %+v", stored.State)
	}
	if stored.State.ConsecutiveSuccesses != 1 {
		t.Fatalf("consecutive successes = %d", stored.State.ConsecutiveSuccesses)
	}

	checks, err := st.RecentCheckSummaries(ctx, id, 10)
	if err != nil {
		t.Fatalf("RecentCheckSummaries: %v", err)
	}
	if len(checks) != 3 || checks[0].Status != model.CheckUp || checks[1].Status != model.CheckDown {
		t.Fatalf("unexpected checks: %+v", checks)
	}
	byMonitor, err := st.RecentCheckSummariesByMonitor(ctx, []int64{id}, 2)
	if err != nil {
		t.Fatalf("RecentCheckSummariesByMonitor: %v", err)
	}
	recent := byMonitor[id]
	if len(recent) != 2 || recent[0].Status != model.CheckUp || recent[1].Status != model.CheckDown {
		t.Fatalf("unexpected recent checks: %+v", recent)
	}

	stats, err := st.UptimeStats(ctx, id, now.Add(-time.Hour))
	if err != nil {
		t.Fatalf("UptimeStats: %v", err)
	}
	if stats.Total != 3 || stats.Up != 2 || stats.Down != 1 {
		t.Fatalf("unexpected stats: %+v", stats)
	}
	if stats.AvgLatency <= 0 {
		t.Fatalf("avg latency = %s", stats.AvgLatency)
	}

	events, err := st.RecentEvents(ctx, id, 10)
	if err != nil {
		t.Fatalf("RecentEvents: %v", err)
	}
	if len(events) != 2 {
		t.Fatalf("events = %+v", events)
	}
	if events[0].Type != model.EventUp || events[1].Type != model.EventDown || events[1].EndedAt == nil {
		t.Fatalf("unexpected events: %+v", events)
	}
}

func TestRecentCheckSummariesByMonitorGroupsAndLimits(t *testing.T) {
	ctx := context.Background()
	st := openTestStore(t)
	if err := st.Migrate(ctx); err != nil {
		t.Fatalf("Migrate: %v", err)
	}
	now := time.Date(2026, 10, 24, 12, 0, 0, 0, time.UTC)
	ids := make([]int64, 0, 2)
	for index := 0; index < 2; index++ {
		id, err := st.CreateMonitor(ctx, testHTTPMonitor("https://example.com"), now)
		if err != nil {
			t.Fatalf("CreateMonitor: %v", err)
		}
		ids = append(ids, id)
		for step := 0; step < 3; step++ {
			checkedAt := now.Add(time.Duration(step) * time.Minute)
			if err := st.RecordCheck(ctx, model.Check{
				MonitorID: id,
				CheckedAt: checkedAt,
				Status:    model.CheckUp,
				Latency:   time.Duration(step+1) * time.Millisecond,
				MetaJSON:  "{}",
			}, model.MonitorState{
				Status:      model.StatusUp,
				StatusSince: checkedAt,
				LastCheck:   checkedAt,
				UpdatedAt:   checkedAt,
			}, nil, false); err != nil {
				t.Fatalf("RecordCheck: %v", err)
			}
		}
	}

	byMonitor, err := st.RecentCheckSummariesByMonitor(ctx, ids, 2)
	if err != nil {
		t.Fatalf("RecentCheckSummariesByMonitor: %v", err)
	}
	for _, id := range ids {
		checks := byMonitor[id]
		if len(checks) != 2 {
			t.Fatalf("monitor %d checks = %d, want 2", id, len(checks))
		}
		if checks[0].CheckedAt != now.Add(2*time.Minute) || checks[1].CheckedAt != now.Add(time.Minute) {
			t.Fatalf("monitor %d checks are not newest-first: %+v", id, checks)
		}
	}
}

func TestMonitorDeleteCascadesHistory(t *testing.T) {
	ctx := context.Background()
	st := openTestStore(t)
	if err := st.Migrate(ctx); err != nil {
		t.Fatalf("Migrate: %v", err)
	}
	now := time.Date(2026, 10, 24, 12, 0, 0, 0, time.UTC)
	id, err := st.CreateMonitor(ctx, testHTTPMonitor("https://example.com"), now)
	if err != nil {
		t.Fatalf("CreateMonitor: %v", err)
	}
	if err := st.RecordCheck(ctx, model.Check{
		MonitorID: id,
		CheckedAt: now,
		Status:    model.CheckUp,
		Latency:   time.Millisecond,
		MetaJSON:  "{}",
	}, model.MonitorState{
		Status:      model.StatusUp,
		StatusSince: now,
		LastCheck:   now,
		UpdatedAt:   now,
	}, nil, false); err != nil {
		t.Fatalf("RecordCheck: %v", err)
	}
	if err := st.DeleteMonitor(ctx, id); err != nil {
		t.Fatalf("DeleteMonitor: %v", err)
	}
	checks, err := st.RecentCheckSummaries(ctx, id, 10)
	if err != nil {
		t.Fatalf("RecentCheckSummaries: %v", err)
	}
	if len(checks) != 0 {
		t.Fatalf("checks were not cascaded: %+v", checks)
	}
	events, err := st.RecentEvents(ctx, id, 10)
	if err != nil {
		t.Fatalf("RecentEvents: %v", err)
	}
	if len(events) != 0 {
		t.Fatalf("events were not cascaded: %+v", events)
	}
}

func TestDeleteMonitorCleansStructuredAndLegacyPendingNotifications(t *testing.T) {
	ctx := t.Context()
	st := newStoreTest(t)
	setTestCipher(t, st)
	now := time.Date(2026, 12, 1, 12, 0, 0, 0, time.UTC)

	channelID, err := st.CreateNotificationChannel(ctx, model.NotificationChannel{
		Name: "Cleanup hook", Type: model.NotificationChannelWebhook, Enabled: true,
		WebhookURL: "https://example.com/cleanup-hook",
	}, "", now)
	if err != nil {
		t.Fatalf("CreateNotificationChannel: %v", err)
	}
	channel, err := st.NotificationChannelByID(ctx, channelID)
	if err != nil {
		t.Fatalf("NotificationChannelByID: %v", err)
	}
	target := channel.WebhookRetryTarget()
	channelType := string(channel.Type)

	monitorID := createStoreHTTPMonitor(t, st, "Delete cleanup")
	otherID := createStoreHTTPMonitor(t, st, "Delete cleanup other")
	claim := func(key, kind string, ownerID int64) {
		t.Helper()
		ok, id, err := st.ClaimNotificationID(ctx, NotificationClaim{
			DedupeKey: key, Kind: kind, MonitorID: ownerID,
			Channel: channelType, ChannelID: channel.ID, ChannelName: channel.Name,
			MonitorName: "Delete cleanup", Target: target, Payload: "payload",
		}, now)
		if err != nil || !ok || id <= 0 {
			t.Fatalf("ClaimNotificationID(%q): ok=%v id=%d err=%v", key, ok, id, err)
		}
	}
	const (
		pendingDownKey  = "structured-pending-down"
		pendingWarnKey  = "structured-pending-warn"
		sentKey         = "structured-sent-down"
		failedKey       = "structured-failed-up"
		otherPendingKey = "structured-other-pending"
	)
	claim(pendingDownKey, model.NotificationKindDown, monitorID)
	claim(pendingWarnKey, model.NotificationKindWarnCert, monitorID)
	claim(sentKey, model.NotificationKindDown, monitorID)
	if err := st.CompleteNotification(ctx, sentKey, channelType, channel.ID, target, "sent", "", now); err != nil {
		t.Fatalf("CompleteNotification: %v", err)
	}
	claim(failedKey, model.NotificationKindUp, monitorID)
	if err := st.FailNotification(ctx, failedKey, channelType, channel.ID, target, "failed", 1, now); err != nil {
		t.Fatalf("FailNotification: %v", err)
	}
	claim(otherPendingKey, model.NotificationKindDown, otherID)

	legacyChannelID := channel.ID + 1000
	const legacyTarget = "legacy-target"
	insertLegacy := func(key, status string) {
		t.Helper()
		if _, err := st.db.ExecContext(ctx, `
			INSERT INTO notify_log (
				dedupe_key, channel, channel_id, channel_name, monitor_name, target, status, payload, created_at_ms
			) VALUES (?, ?, ?, 'Legacy hook', 'Legacy monitor', ?, ?, '', ?)
		`, key, channelType, legacyChannelID, legacyTarget, status, now.UnixMilli()); err != nil {
			t.Fatalf("insert legacy notification %q: %v", key, err)
		}
	}
	legacyPendingKeys := []string{
		fmt.Sprintf("down:%d:legacy-pending", monitorID),
		fmt.Sprintf("up:%d:legacy-pending", monitorID),
		fmt.Sprintf("remind_down:%d:legacy-pending", monitorID),
		fmt.Sprintf("warn_cert:%d:legacy-pending", monitorID),
		fmt.Sprintf("remind_warning:%d:legacy-pending", monitorID),
	}
	for _, key := range legacyPendingKeys {
		insertLegacy(key, "pending")
	}
	legacySentKey := fmt.Sprintf("down:%d:legacy-sent", monitorID)
	legacyFailedKey := fmt.Sprintf("down:%d:legacy-failed", monitorID)
	legacyOtherKey := fmt.Sprintf("down:%d:legacy-other-pending", otherID)
	insertLegacy(legacySentKey, "sent")
	insertLegacy(legacyFailedKey, "failed")
	insertLegacy(legacyOtherKey, "pending")

	if err := st.DeleteMonitor(ctx, monitorID); err != nil {
		t.Fatalf("DeleteMonitor: %v", err)
	}

	want := map[string]string{
		sentKey:         "sent",
		failedKey:       "failed",
		otherPendingKey: "pending",
		legacySentKey:   "sent",
		legacyFailedKey: "failed",
		legacyOtherKey:  "pending",
	}
	rows, err := st.db.QueryContext(ctx, "SELECT dedupe_key, status FROM notify_log ORDER BY dedupe_key")
	if err != nil {
		t.Fatalf("query remaining notifications: %v", err)
	}
	got := make(map[string]string)
	for rows.Next() {
		var key, status string
		if err := rows.Scan(&key, &status); err != nil {
			rows.Close()
			t.Fatalf("scan remaining notification: %v", err)
		}
		if _, exists := got[key]; exists {
			rows.Close()
			t.Fatalf("duplicate notify_log dedupe key %q", key)
		}
		got[key] = status
	}
	if err := rows.Err(); err != nil {
		rows.Close()
		t.Fatalf("iterate remaining notifications: %v", err)
	}
	if err := rows.Close(); err != nil {
		t.Fatalf("close remaining notifications: %v", err)
	}
	if len(got) != len(want) {
		t.Fatalf("remaining notifications = %v, want %v", got, want)
	}
	for key, status := range want {
		if got[key] != status {
			t.Fatalf("remaining notification %q status = %q, want %q", key, got[key], status)
		}
	}
	var sentMonitorID int64
	var sentKind string
	if err := st.db.QueryRowContext(ctx, `
		SELECT monitor_id, kind FROM notify_log WHERE dedupe_key = ?
	`, sentKey).Scan(&sentMonitorID, &sentKind); err != nil {
		t.Fatalf("read preserved structured notification: %v", err)
	}
	if sentMonitorID != monitorID || sentKind != model.NotificationKindDown {
		t.Fatalf("preserved structured notification = monitor_id %d kind %q", sentMonitorID, sentKind)
	}
}
