package notify

import (
	"context"
	"net/http"
	"net/http/httptest"
	"strconv"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/fynhq/windwatch/internal/model"
	"github.com/fynhq/windwatch/internal/secret"
	"github.com/fynhq/windwatch/internal/store"
)

func TestTelegramSecretFailureLeavesFailedLog(t *testing.T) {
	service, st := testNotifyService(t)
	channel := createTestChannel(t, st, "Broken secret", model.NotificationChannelTelegram, "111", "", "token", true)
	monitorID := createTestMonitor(t, st, channel.ID)
	replacement, err := secret.NewCipher([]byte("fedcba9876543210fedcba9876543210"))
	if err != nil {
		t.Fatalf("NewCipher: %v", err)
	}
	st.SetCipher(replacement)
	notification := model.Notification{
		Key: "down:" + strconv.FormatInt(monitorID, 10) + ":1", Kind: model.EventDown, MonitorID: monitorID,
		MonitorName: "Broken", MonitorTarget: "https://example.com", MonitorType: model.MonitorTypeHTTP,
		Status: model.StatusDown, Message: "boom", OccurredAt: time.Now().UTC(),
	}
	deliverTestNotification(t, service, notification)
	logs, err := st.RecentNotifications(t.Context(), 10)
	if err != nil {
		t.Fatalf("RecentNotifications: %v", err)
	}
	if len(logs) != 1 {
		t.Fatalf("notify_log rows = %d, want 1 durable failed row", len(logs))
	}
	if logs[0].Status != "failed" || logs[0].Attempts != 1 || !strings.Contains(logs[0].Error, "secret") {
		t.Fatalf("failed log = %+v", logs[0])
	}
}

func TestRecoveryEmptyTelegramTokenFailsWithoutNetwork(t *testing.T) {
	service, st := testNotifyService(t)
	var hits atomic.Int32
	telegram := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		hits.Add(1)
		w.WriteHeader(http.StatusOK)
	}))
	defer telegram.Close()
	service.telegramBaseURL = telegram.URL
	channel := createTestChannel(t, st, "Empty token", model.NotificationChannelTelegram, "111", "", "", true)
	monitorID := createTestMonitor(t, st, channel.ID)
	now := time.Now().UTC()
	claimNotification(t, st, store.NotificationClaim{
		DedupeKey: model.StateNotificationKey(model.NotificationKindDown, monitorID, now),
		Kind:      string(model.EventDown), MonitorID: monitorID,
		Channel: string(channel.Type), ChannelID: channel.ID, ChannelName: channel.Name,
		MonitorName: "Empty token", Target: "111", Payload: "pending telegram text",
	}, now.Add(-time.Minute))

	ctx, cancel := context.WithCancel(context.Background())
	service.Start(ctx)
	t.Cleanup(func() {
		cancel()
		service.Wait()
	})
	select {
	case <-service.recoveryDone:
	case <-time.After(2 * time.Second):
		t.Fatal("recovery did not complete")
	}
	if hits.Load() != 0 {
		t.Fatalf("empty Telegram token performed %d HTTP requests", hits.Load())
	}
	logs, err := st.RecentNotifications(t.Context(), 10)
	if err != nil || len(logs) != 1 {
		t.Fatalf("notification logs=%+v err=%v", logs, err)
	}
	if logs[0].Status != "failed" || logs[0].Attempts != 1 || !strings.Contains(logs[0].Error, "telegram token is not configured") {
		t.Fatalf("recovery failed log = %+v", logs[0])
	}
	service.retryDue(t.Context())
	if hits.Load() != 0 {
		t.Fatalf("empty Telegram token retried network requests: %d", hits.Load())
	}
	pending, err := st.PendingNotifications(t.Context(), 10)
	if err != nil || len(pending) != 0 {
		t.Fatalf("pending after recovery = %+v err=%v", pending, err)
	}
}
