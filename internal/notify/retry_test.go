package notify

import (
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"net/url"
	"reflect"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/fynhq/windwatch/internal/model"
	"github.com/fynhq/windwatch/internal/store"
)

func TestTransportErrorKeepsCauseWithoutURL(t *testing.T) {
	err := transportError("webhook request failed", &url.Error{
		Op:  http.MethodPost,
		URL: "https://oapi.dingtalk.com/robot/send?access_token=secret-token",
		Err: errors.New("dial tcp 127.0.0.1:1: connect: connection refused"),
	})
	text := err.Error()
	if !strings.Contains(text, "connection refused") {
		t.Fatalf("transport error lost cause: %q", text)
	}
	if strings.Contains(text, "secret-token") || strings.Contains(text, "access_token") {
		t.Fatalf("transport error leaked request URL: %q", text)
	}
}

func TestStateNotificationMonitorID(t *testing.T) {
	tests := []struct {
		key string
		id  int64
		ok  bool
	}{
		{key: "down:12:34", id: 12, ok: true},
		{key: "up:3:4", id: 3, ok: true},
		{key: "remind_down:7:8:1", id: 7, ok: true},
		{key: "remind_warning:7:8:1", ok: false},
		{key: "warn_cert:1:fp:14", ok: false},
		{key: "warn_domain:example.com:1:30", ok: false},
		{key: "down::1", ok: false},
	}
	for _, test := range tests {
		id, ok := model.StateNotificationMonitorID(test.key)
		if ok != test.ok || id != test.id {
			t.Fatalf("StateNotificationMonitorID(%q) = %d,%v; want %d,%v", test.key, id, ok, test.id, test.ok)
		}
	}
}

func TestAttemptEntryRejectsChangedChannelType(t *testing.T) {
	service, st := testNotifyService(t)
	var hits atomic.Int32
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		hits.Add(1)
		w.WriteHeader(http.StatusNoContent)
	}))
	defer server.Close()

	channel := createTestChannel(t, st, "Switchable", model.NotificationChannelTelegram, "123", "", "token", true)
	monitorID := createTestMonitor(t, st, channel.ID)
	now := time.Now().UTC()
	id := claimNotification(t, st, store.NotificationClaim{
		DedupeKey: "down:type-change:1", Kind: string(model.EventDown), MonitorID: monitorID,
		Channel: "telegram", ChannelID: channel.ID, ChannelName: channel.Name,
		MonitorName: "Example", Target: "123", Payload: "old telegram text",
	}, now)
	entry := model.NotificationLog{
		ID: id, DedupeKey: "down:type-change:1", Kind: string(model.EventDown), MonitorID: monitorID,
		Channel: "telegram", ChannelID: channel.ID, ChannelName: channel.Name, MonitorName: "Example", Target: "123",
		Status: "pending", Payload: "old telegram text", CreatedAt: now,
	}
	channel.Type = model.NotificationChannelWebhook
	channel.WebhookURL = server.URL
	channel.WebhookFormat = model.WebhookFormatGeneric
	channel.TelegramChatIDs = ""
	if err := st.UpdateNotificationChannel(t.Context(), channel, nil, now.Add(time.Minute)); err != nil {
		t.Fatalf("UpdateNotificationChannel: %v", err)
	}

	err := service.attemptEntry(t.Context(), entry)
	if err == nil || !strings.Contains(err.Error(), "channel type changed") {
		t.Fatalf("attemptEntry error = %v, want channel type change", err)
	}
	if hits.Load() != 0 {
		t.Fatalf("changed channel received %d webhook requests", hits.Load())
	}
}

func TestAttemptEntryRejectsChangedWebhookTarget(t *testing.T) {
	service, st := testNotifyService(t)
	var oldHits, newHits atomic.Int32
	oldServer := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		oldHits.Add(1)
		w.WriteHeader(http.StatusNoContent)
	}))
	defer oldServer.Close()
	newServer := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		newHits.Add(1)
		w.WriteHeader(http.StatusNoContent)
	}))
	defer newServer.Close()

	channel := createTestChannel(t, st, "Moveable hook", model.NotificationChannelWebhook, "", oldServer.URL, "", true)
	now := time.Now().UTC()
	entry := model.NotificationLog{
		DedupeKey: "down:target-change:1", Channel: string(channel.Type), ChannelID: channel.ID,
		ChannelName: channel.Name, MonitorName: "Example", Target: channel.WebhookRetryTarget(),
		Status: "pending", Payload: `{"event":"down"}`, CreatedAt: now,
	}

	channel.WebhookURL = newServer.URL
	if err := st.UpdateNotificationChannel(t.Context(), channel, nil, now.Add(time.Minute)); err != nil {
		t.Fatalf("UpdateNotificationChannel: %v", err)
	}
	err := service.attemptEntry(t.Context(), entry)
	if err == nil || !strings.Contains(err.Error(), "webhook target") {
		t.Fatalf("attemptEntry error = %v, want target change", err)
	}
	if oldHits.Load() != 0 || newHits.Load() != 0 {
		t.Fatalf("changed target received requests: old=%d new=%d", oldHits.Load(), newHits.Load())
	}

	channel.WebhookURL = oldServer.URL
	channel.WebhookFormat = model.WebhookFormatDingTalk
	if err := st.UpdateNotificationChannel(t.Context(), channel, nil, now.Add(2*time.Minute)); err != nil {
		t.Fatalf("UpdateNotificationChannel format: %v", err)
	}
	if err := service.attemptEntry(t.Context(), entry); err == nil || !strings.Contains(err.Error(), "webhook target") {
		t.Fatalf("format change error = %v, want target change", err)
	}
	if oldHits.Load() != 0 || newHits.Load() != 0 {
		t.Fatalf("format change received requests: old=%d new=%d", oldHits.Load(), newHits.Load())
	}
}

func TestRetryDueSendsDifferentTargetsConcurrently(t *testing.T) {
	service, st := testNotifyService(t)
	started := make(chan struct{}, 2)
	release := make(chan struct{})
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		started <- struct{}{}
		<-release
		w.WriteHeader(http.StatusNoContent)
	}))
	defer server.Close()

	now := time.Now().UTC()
	channels := make([]model.NotificationChannel, 2)
	for i := range channels {
		channels[i] = createTestChannel(t, st, fmt.Sprintf("Concurrent %d", i), model.NotificationChannelWebhook, "", server.URL, "", true)
	}
	monitorID := createTestMonitor(t, st, channels[0].ID, channels[1].ID)
	for i, channel := range channels {
		claimNotification(t, st, store.NotificationClaim{
			DedupeKey: fmt.Sprintf("concurrent:%d", i), Kind: string(model.EventDown), MonitorID: monitorID,
			Channel: string(channel.Type), ChannelID: channel.ID, ChannelName: channel.Name,
			MonitorName: "Example", Target: channel.WebhookRetryTarget(), Payload: `{"event":"down"}`,
		}, now)
		if err := st.DeferNotification(t.Context(), fmt.Sprintf("concurrent:%d", i), string(channel.Type), channel.ID, channel.WebhookRetryTarget(), now); err != nil {
			t.Fatalf("DeferNotification: %v", err)
		}
	}
	done := make(chan struct{})
	go func() {
		service.retryDue(t.Context())
		close(done)
	}()
	for i := 0; i < 2; i++ {
		select {
		case <-started:
		case <-time.After(2 * time.Second):
			close(release)
			<-done
			t.Fatal("retry worker did not send different targets concurrently")
		}
	}
	close(release)
	<-done
}

func TestFailedNotificationIsScheduledAndRetried(t *testing.T) {
	service, st := testNotifyService(t)
	service.retrySchedule = func(int) time.Duration { return 0 }
	service.retryMaxAttempts = 3
	service.retryMaxAge = time.Hour

	var fail atomic.Bool
	fail.Store(true)
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		if fail.Load() {
			http.Error(w, "boom", http.StatusInternalServerError)
			return
		}
		w.WriteHeader(http.StatusNoContent)
	}))
	defer server.Close()

	channel := createTestChannel(t, st, "Retry hook", model.NotificationChannelWebhook, "", server.URL, "", true)
	monitorID := createTestMonitor(t, st, channel.ID)
	notification := model.Notification{
		Key:           fmt.Sprintf("down:%d:100", monitorID),
		Kind:          model.EventDown,
		MonitorID:     monitorID,
		MonitorName:   "Example",
		MonitorTarget: "https://example.com",
		MonitorType:   model.MonitorTypeHTTP,
		Status:        model.StatusDown,
		Message:       "connection refused",
		OccurredAt:    time.Now().UTC(),
	}
	deliverTestNotification(t, service, notification)

	entry := latestNotification(t, st)
	if entry.Status != "pending" || entry.Attempts != 1 {
		t.Fatalf("notification after failure = status %q attempts %d", entry.Status, entry.Attempts)
	}
	if !strings.Contains(entry.Error, "webhook returned HTTP 500") {
		t.Fatalf("stored error = %q", entry.Error)
	}
	if entry.NextAttemptAt.IsZero() {
		t.Fatal("retry was not scheduled")
	}

	fail.Store(false)
	service.retryDue(t.Context())
	entry = latestNotification(t, st)
	if entry.Status != "sent" || entry.Error != "" {
		t.Fatalf("notification after retry = status %q error %q", entry.Status, entry.Error)
	}
}

func TestFailedDownRetainsOrderBeforeUp(t *testing.T) {
	service, st := testNotifyService(t)
	service.retrySchedule = func(int) time.Duration { return 0 }
	service.retryMaxAttempts = 3
	service.retryMaxAge = time.Hour

	var failDown atomic.Bool
	failDown.Store(true)
	var mu sync.Mutex
	var events []string
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		body, _ := io.ReadAll(r.Body)
		var payload struct {
			Event string `json:"event"`
		}
		_ = json.Unmarshal(body, &payload)
		mu.Lock()
		events = append(events, payload.Event)
		mu.Unlock()
		if payload.Event == "down" && failDown.Load() {
			http.Error(w, "boom", http.StatusInternalServerError)
			return
		}
		w.WriteHeader(http.StatusNoContent)
	}))
	defer server.Close()

	channel := createTestChannel(t, st, "Ordering hook", model.NotificationChannelWebhook, "", server.URL, "", true)
	monitorID := createTestMonitor(t, st, channel.ID)
	now := time.Now().UTC()
	down := model.Notification{
		Key: fmt.Sprintf("down:%d:100", monitorID), Kind: model.EventDown, MonitorID: monitorID,
		MonitorName: "Example", MonitorTarget: "https://example.com", MonitorType: model.MonitorTypeHTTP,
		Status: model.StatusDown, Message: "connection refused", OccurredAt: now,
	}
	up := model.Notification{
		Key: fmt.Sprintf("up:%d:200", monitorID), Kind: model.EventUp, MonitorID: monitorID,
		MonitorName: "Example", MonitorTarget: "https://example.com", MonitorType: model.MonitorTypeHTTP,
		Status: model.StatusUp, OccurredAt: now, Downtime: time.Minute, DowntimeStart: now.Add(-time.Minute), DowntimeCycles: 1,
	}
	deliverTestNotification(t, service, down)
	expandTestNotification(t, service, up)

	mu.Lock()
	sent := append([]string(nil), events...)
	mu.Unlock()
	if !reflect.DeepEqual(sent, []string{"down"}) {
		t.Fatalf("events before retry = %v, want [down]", sent)
	}
	upEntry := notificationByKey(t, st, up.Key)
	if upEntry.Status != "pending" || upEntry.Attempts != 0 {
		t.Fatalf("up entry before retry = status %q attempts %d, want pending with no attempt", upEntry.Status, upEntry.Attempts)
	}

	failDown.Store(false)
	service.retryDue(t.Context())

	mu.Lock()
	sent = append([]string(nil), events...)
	mu.Unlock()
	if !reflect.DeepEqual(sent, []string{"down", "down", "up"}) {
		t.Fatalf("events after retry = %v, want [down down up]", sent)
	}
	if entry := notificationByKey(t, st, down.Key); entry.Status != "sent" {
		t.Fatalf("down status = %q, want sent", entry.Status)
	}
	if entry := notificationByKey(t, st, up.Key); entry.Status != "sent" {
		t.Fatalf("up status = %q, want sent", entry.Status)
	}
}

func TestNotificationRetryStopsAtAttemptLimit(t *testing.T) {
	service, st := testNotifyService(t)
	service.retrySchedule = func(int) time.Duration { return 0 }
	service.retryMaxAttempts = 2
	service.retryMaxAge = time.Hour

	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		http.Error(w, "boom", http.StatusInternalServerError)
	}))
	defer server.Close()

	channel := createTestChannel(t, st, "Limit hook", model.NotificationChannelWebhook, "", server.URL, "", true)
	monitorID := createTestMonitor(t, st, channel.ID)
	deliverTestNotification(t, service, notificationForMonitor(monitorID, time.Now().UTC()))

	entry := latestNotification(t, st)
	if entry.Status != "pending" || entry.Attempts != 1 {
		t.Fatalf("notification after first failure = status %q attempts %d", entry.Status, entry.Attempts)
	}
	service.retryDue(t.Context())
	entry = latestNotification(t, st)
	if entry.Status != "failed" || entry.Attempts != 2 {
		t.Fatalf("notification after limit = status %q attempts %d", entry.Status, entry.Attempts)
	}
	if !strings.Contains(entry.Error, "webhook returned HTTP 500") {
		t.Fatalf("stored error = %q", entry.Error)
	}
}

func TestPermanentNotificationFailureIsNotRetried(t *testing.T) {
	service, st := testNotifyService(t)
	service.retrySchedule = func(int) time.Duration { return 0 }
	service.retryMaxAttempts = 3
	service.retryMaxAge = time.Hour

	var hits atomic.Int32
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		hits.Add(1)
		http.Error(w, "bad request", http.StatusBadRequest)
	}))
	defer server.Close()

	channel := createTestChannel(t, st, "Permanent hook", model.NotificationChannelWebhook, "", server.URL, "", true)
	monitorID := createTestMonitor(t, st, channel.ID)
	deliverTestNotification(t, service, notificationForMonitor(monitorID, time.Now().UTC()))

	entry := latestNotification(t, st)
	if entry.Status != "failed" || entry.Attempts != 1 {
		t.Fatalf("notification after permanent failure = status %q attempts %d", entry.Status, entry.Attempts)
	}
	if hits.Load() != 1 {
		t.Fatalf("permanent failure hits = %d, want 1", hits.Load())
	}
	service.retryDue(t.Context())
	if hits.Load() != 1 {
		t.Fatalf("permanent failure was retried: hits = %d", hits.Load())
	}
}

func TestRetryAfterSchedulesNotificationBackoff(t *testing.T) {
	service, st := testNotifyService(t)
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		w.Header().Set("Retry-After", "20")
		http.Error(w, "too many requests", http.StatusTooManyRequests)
	}))
	defer server.Close()

	channel := createTestChannel(t, st, "RetryAfter hook", model.NotificationChannelWebhook, "", server.URL, "", true)
	monitorID := createTestMonitor(t, st, channel.ID)
	deliverTestNotification(t, service, notificationForMonitor(monitorID, time.Now().UTC()))

	entry := latestNotification(t, st)
	if entry.Status != "pending" || entry.Attempts != 1 {
		t.Fatalf("notification after 429 = status %q attempts %d", entry.Status, entry.Attempts)
	}
	if gap := entry.NextAttemptAt.Sub(entry.CreatedAt); gap < 19*time.Second || gap > 21*time.Second {
		t.Fatalf("retry after gap = %s, want about 20s", gap)
	}
}

func TestBlockedRetryYieldsBatchToDueRows(t *testing.T) {
	service, st := testNotifyService(t)
	service.retrySchedule = func(int) time.Duration { return 10 * time.Second }
	service.retryMaxAttempts = 3
	service.retryMaxAge = time.Hour

	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		http.Error(w, "boom", http.StatusInternalServerError)
	}))
	defer server.Close()

	channel := createTestChannel(t, st, "Starvation hook", model.NotificationChannelWebhook, "", server.URL, "", true)
	monitorID := createTestMonitor(t, st, channel.ID)
	target := channel.WebhookRetryTarget()
	claimedAt := time.Now().UTC().Add(-3 * time.Minute)
	downKey := fmt.Sprintf("down:%d:100", monitorID)
	upKey := fmt.Sprintf("up:%d:200", monitorID)
	for _, key := range []string{downKey, upKey} {
		kind := model.EventDown
		if key == upKey {
			kind = model.EventUp
		}
		claimNotification(t, st, store.NotificationClaim{
			DedupeKey: key, Kind: string(kind), MonitorID: monitorID,
			Channel: string(model.NotificationChannelWebhook), ChannelID: channel.ID, ChannelName: channel.Name,
			MonitorName: "Example", Target: target, Payload: `{"event":"` + string(kind) + `"}`,
		}, claimedAt)
	}

	service.retryDue(t.Context())

	upEntry := notificationByKey(t, st, upKey)
	if upEntry.Status != "pending" {
		t.Fatalf("blocked row status = %q, want pending", upEntry.Status)
	}
	if upEntry.NextAttemptAt.Before(time.Now().Add(blockedRetryDefer / 2)) {
		t.Fatalf("blocked row next attempt = %v, want about %v from now", upEntry.NextAttemptAt, blockedRetryDefer)
	}
	if upEntry.Attempts != 0 {
		t.Fatalf("deferring a blocked row must not count as a send attempt: %d", upEntry.Attempts)
	}
}

func TestClaimNotificationSkipsDeletedOrMissingMonitor(t *testing.T) {
	_, st := testNotifyService(t)
	channel := createTestChannel(t, st, "Claim guard hook", model.NotificationChannelWebhook, "", "https://example.com/hook", "", true)
	deletedMonitorID := createTestMonitor(t, st, channel.ID)
	if err := st.DeleteMonitor(t.Context(), deletedMonitorID); err != nil {
		t.Fatalf("DeleteMonitor: %v", err)
	}
	now := time.Now().UTC()
	claims := []store.NotificationClaim{
		{
			DedupeKey: fmt.Sprintf("down:%d:100", deletedMonitorID), Kind: string(model.EventDown), MonitorID: deletedMonitorID,
			Channel: string(channel.Type), ChannelID: channel.ID, ChannelName: channel.Name,
			MonitorName: "Deleted", Target: channel.WebhookRetryTarget(), Payload: `{"event":"down"}`,
		},
		{
			DedupeKey: "down:999999:100", Kind: string(model.EventDown), MonitorID: deletedMonitorID + 1000,
			Channel: string(channel.Type), ChannelID: channel.ID, ChannelName: channel.Name,
			MonitorName: "Missing", Target: channel.WebhookRetryTarget(), Payload: `{"event":"down"}`,
		},
	}
	for _, claim := range claims {
		claimed, id, err := st.ClaimNotificationID(t.Context(), claim, now)
		if err != nil {
			t.Fatalf("ClaimNotificationID(%q): %v", claim.DedupeKey, err)
		}
		if claimed || id != 0 {
			t.Fatalf("ClaimNotificationID(%q) = claimed %v id %d, want skipped", claim.DedupeKey, claimed, id)
		}
	}
	logs, err := st.RecentNotifications(t.Context(), 10)
	if err != nil || len(logs) != 0 {
		t.Fatalf("notification logs=%+v err=%v", logs, err)
	}
	pending, err := st.PendingNotifications(t.Context(), 10)
	if err != nil || len(pending) != 0 {
		t.Fatalf("pending notifications=%+v err=%v", pending, err)
	}
}

func notificationForMonitor(monitorID int64, now time.Time) model.Notification {
	return model.Notification{
		Key: fmt.Sprintf("down:%d:%d", monitorID, now.UnixMilli()), Kind: model.EventDown, MonitorID: monitorID,
		MonitorName: "Example", MonitorTarget: "https://example.com", MonitorType: model.MonitorTypeHTTP,
		Status: model.StatusDown, Message: "connection refused", OccurredAt: now,
	}
}

func latestNotification(t *testing.T, st *store.Store) model.NotificationLog {
	t.Helper()
	logs, err := st.RecentNotifications(t.Context(), 10)
	if err != nil {
		t.Fatalf("RecentNotifications: %v", err)
	}
	if len(logs) == 0 {
		t.Fatal("no notification logs")
	}
	return logs[0]
}

func notificationByKey(t *testing.T, st *store.Store, key string) model.NotificationLog {
	t.Helper()
	logs, err := st.RecentNotifications(t.Context(), 10)
	if err != nil {
		t.Fatalf("RecentNotifications: %v", err)
	}
	for _, entry := range logs {
		if entry.DedupeKey == key {
			return entry
		}
	}
	t.Fatalf("notification %q not found", key)
	return model.NotificationLog{}
}
