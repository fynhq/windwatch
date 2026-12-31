package notify

import (
	"context"
	"io"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"sync/atomic"
	"testing"
	"time"

	"github.com/fynhq/windwatch/internal/model"
	"github.com/fynhq/windwatch/internal/store"
)

func TestOutboxDispatchesAndClears(t *testing.T) {
	service, st := testNotifyService(t)
	hits := make(chan struct{}, 1)
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		hits <- struct{}{}
		w.WriteHeader(http.StatusNoContent)
	}))
	defer server.Close()
	channel := createTestChannel(t, service, st, "Outbox hook", model.NotificationChannelWebhook, "", server.URL, "", true)
	monitorID := createTestMonitor(t, st, channel.ID)

	ctx, cancel := context.WithCancel(context.Background())
	service.Start(ctx)
	t.Cleanup(func() {
		cancel()
		service.Wait()
	})

	if !service.Enqueue(model.Notification{
		Key: "outbox:dispatch", Kind: model.EventDown, MonitorID: monitorID,
		MonitorName: "Outbox", MonitorTarget: "https://example.com", MonitorType: model.MonitorTypeHTTP,
		Status: model.StatusDown, Message: "boom", OccurredAt: time.Now().UTC(),
	}) {
		t.Fatal("Enqueue returned false")
	}
	select {
	case <-hits:
	case <-time.After(2 * time.Second):
		t.Fatal("outbox notification was not dispatched")
	}
	waitOutboxEmpty(t, st)
}

func TestOutboxExpansionDefersDeliveryToSender(t *testing.T) {
	service, st := testNotifyService(t)
	var hits atomic.Int32
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		hits.Add(1)
		w.WriteHeader(http.StatusNoContent)
	}))
	defer server.Close()
	channel := createTestChannel(t, service, st, "Expansion hook", model.NotificationChannelWebhook, "", server.URL, "", true)
	monitorID := createTestMonitor(t, st, channel.ID)
	notification := model.Notification{
		Key: "outbox:expand", Kind: model.EventDown, MonitorID: monitorID,
		MonitorName: "Outbox", MonitorTarget: "https://example.com", MonitorType: model.MonitorTypeHTTP,
		Status: model.StatusDown, Message: "boom", OccurredAt: time.Now().UTC(),
	}
	if err := service.dispatch(t.Context(), notification, true); err != nil {
		t.Fatalf("expand dispatch: %v", err)
	}
	if hits.Load() != 0 {
		t.Fatalf("expansion performed %d HTTP requests", hits.Load())
	}
	due, err := st.DuePendingNotifications(t.Context(), time.Now().UTC(), 10)
	if err != nil {
		t.Fatalf("DuePendingNotifications: %v", err)
	}
	if len(due) != 1 {
		t.Fatalf("due pending notifications = %d, want 1", len(due))
	}
	service.retryDue(t.Context())
	if hits.Load() != 1 {
		t.Fatalf("sender HTTP requests = %d, want 1", hits.Load())
	}
}

func TestOutboxSurvivesServiceRestart(t *testing.T) {
	service, st := testNotifyService(t)
	hits := make(chan struct{}, 1)
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		hits <- struct{}{}
		w.WriteHeader(http.StatusNoContent)
	}))
	defer server.Close()
	channel := createTestChannel(t, service, st, "Restart hook", model.NotificationChannelWebhook, "", server.URL, "", true)
	monitorID := createTestMonitor(t, st, channel.ID)

	if !service.Enqueue(model.Notification{
		Key: "outbox:restart", Kind: model.EventDown, MonitorID: monitorID,
		MonitorName: "Outbox", MonitorTarget: "https://example.com", MonitorType: model.MonitorTypeHTTP,
		Status: model.StatusDown, Message: "boom", OccurredAt: time.Now().UTC(),
	}) {
		t.Fatal("Enqueue returned false")
	}

	restarted := New(st, service.cipher, service.catalogs, slog.New(slog.NewTextHandler(io.Discard, nil)))
	ctx, cancel := context.WithCancel(context.Background())
	restarted.Start(ctx)
	t.Cleanup(func() {
		cancel()
		restarted.Wait()
	})
	select {
	case <-hits:
	case <-time.After(2 * time.Second):
		t.Fatal("outbox notification did not survive service restart")
	}
	waitOutboxEmpty(t, st)
}

func TestOutboxDeduplicatesSameKey(t *testing.T) {
	service, st := testNotifyService(t)
	var hits atomic.Int32
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		hits.Add(1)
		w.WriteHeader(http.StatusNoContent)
	}))
	defer server.Close()
	channel := createTestChannel(t, service, st, "Dedupe hook", model.NotificationChannelWebhook, "", server.URL, "", true)
	monitorID := createTestMonitor(t, st, channel.ID)

	ctx, cancel := context.WithCancel(context.Background())
	service.Start(ctx)
	t.Cleanup(func() {
		cancel()
		service.Wait()
	})

	notification := model.Notification{
		Key: "outbox:duplicate", Kind: model.EventDown, MonitorID: monitorID,
		MonitorName: "Outbox", MonitorTarget: "https://example.com", MonitorType: model.MonitorTypeHTTP,
		Status: model.StatusDown, Message: "boom", OccurredAt: time.Now().UTC(),
	}
	service.Enqueue(notification)
	service.Enqueue(notification)
	deadline := time.Now().Add(2 * time.Second)
	for time.Now().Before(deadline) {
		waitUntilOutboxEmpty(t, st)
		if hits.Load() == 1 {
			return
		}
		time.Sleep(10 * time.Millisecond)
	}
	if hits.Load() != 1 {
		t.Fatalf("webhook hits = %d, want 1", hits.Load())
	}
}

func TestOutboxDoesNotExpandLaterStateBeforeEarlierMonitorIntent(t *testing.T) {
	service, st := testNotifyService(t)
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		w.WriteHeader(http.StatusNoContent)
	}))
	defer server.Close()
	channel := createTestChannel(t, service, st, "Ordered hook", model.NotificationChannelWebhook, "", server.URL, "", true)
	monitorID := createTestMonitor(t, st, channel.ID)
	now := time.Now().UTC()
	down := model.Notification{
		Key: "down:outbox-order", Kind: model.EventDown, MonitorID: monitorID,
		MonitorName: "Ordered", MonitorTarget: "https://example.com", MonitorType: model.MonitorTypeHTTP,
		Status: model.StatusDown, Message: "boom", OccurredAt: now,
	}
	up := model.Notification{
		Key: "up:outbox-order", Kind: model.EventUp, MonitorID: monitorID,
		MonitorName: "Ordered", MonitorTarget: "https://example.com", MonitorType: model.MonitorTypeHTTP,
		Status: model.StatusUp, OccurredAt: now.Add(time.Second), Downtime: time.Second, DowntimeStart: now, DowntimeCycles: 1,
	}
	if err := st.EnqueueNotificationOutbox(t.Context(), down, down.OccurredAt); err != nil {
		t.Fatalf("enqueue down: %v", err)
	}
	if err := st.EnqueueNotificationOutbox(t.Context(), up, up.OccurredAt); err != nil {
		t.Fatalf("enqueue up: %v", err)
	}
	entries, err := st.DueNotificationOutbox(t.Context(), now.Add(2*time.Second), 10)
	if err != nil || len(entries) != 1 || entries[0].DedupeKey != down.Key {
		t.Fatalf("initial due outbox = %+v err=%v", entries, err)
	}
	if err := st.RescheduleNotificationOutbox(t.Context(), entries[0].ID, "simulated expansion failure", 1, now.Add(time.Minute)); err != nil {
		t.Fatalf("reschedule down: %v", err)
	}

	service.processOutbox(t.Context())
	logs, err := st.RecentNotifications(t.Context(), 10)
	if err != nil {
		t.Fatalf("RecentNotifications: %v", err)
	}
	if len(logs) != 0 {
		t.Fatalf("later UP expanded while earlier DOWN was waiting: %+v", logs)
	}

	if err := st.RescheduleNotificationOutbox(t.Context(), entries[0].ID, "", 1, now); err != nil {
		t.Fatalf("release down: %v", err)
	}
	service.processOutbox(t.Context())
	logs, err = st.RecentNotifications(t.Context(), 10)
	if err != nil || len(logs) != 1 || logs[0].DedupeKey != down.Key {
		t.Fatalf("after releasing down: logs=%+v err=%v", logs, err)
	}

	service.processOutbox(t.Context())
	logs, err = st.RecentNotifications(t.Context(), 10)
	if err != nil || len(logs) != 2 {
		t.Fatalf("after expanding up: logs=%+v err=%v", logs, err)
	}
	if logs[0].DedupeKey != up.Key || logs[1].DedupeKey != down.Key || logs[1].ID >= logs[0].ID {
		t.Fatalf("notification order = [%s:%d, %s:%d], want down before up", logs[1].DedupeKey, logs[1].ID, logs[0].DedupeKey, logs[0].ID)
	}
}

func TestStartupRecoveryRespectsPendingBackoff(t *testing.T) {
	service, st := testNotifyService(t)
	var hits atomic.Int32
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		hits.Add(1)
		w.WriteHeader(http.StatusNoContent)
	}))
	defer server.Close()
	channel := createTestChannel(t, service, st, "Backoff hook", model.NotificationChannelWebhook, "", server.URL, "", true)
	now := time.Now().UTC()
	_, _, err := st.ClaimNotificationID(t.Context(), "backoff:pending", string(channel.Type), channel.ID, channel.Name, channel.WebhookRetryTarget(), `{"event":"down"}`, "Example", now.Add(-5*time.Minute))
	if err != nil {
		t.Fatalf("ClaimNotificationID: %v", err)
	}
	if err := st.ScheduleNotificationRetry(t.Context(), "backoff:pending", string(channel.Type), channel.ID, channel.WebhookRetryTarget(), "retry later", 1, now.Add(time.Hour)); err != nil {
		t.Fatalf("ScheduleNotificationRetry: %v", err)
	}
	entries, err := st.PendingNotifications(t.Context(), pendingRecoveryCap)
	if err != nil {
		t.Fatalf("PendingNotifications: %v", err)
	}
	service.recoverPendingEntries(t.Context(), entries)
	if hits.Load() != 0 {
		t.Fatalf("recovery bypassed pending backoff: hits=%d", hits.Load())
	}
}

func waitOutboxEmpty(t *testing.T, st *store.Store) {
	t.Helper()
	deadline := time.Now().Add(2 * time.Second)
	for time.Now().Before(deadline) {
		if waitUntilOutboxEmpty(t, st) {
			return
		}
		time.Sleep(10 * time.Millisecond)
	}
	t.Fatal("notification outbox was not cleared")
}

func waitUntilOutboxEmpty(t *testing.T, st *store.Store) bool {
	t.Helper()
	entries, err := st.DueNotificationOutbox(context.Background(), time.Now().UTC().Add(time.Hour), 10)
	if err != nil {
		t.Fatalf("DueNotificationOutbox: %v", err)
	}
	return len(entries) == 0
}
