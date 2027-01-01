package store

import (
	"testing"
	"time"

	"github.com/fynhq/windwatch/internal/model"
)

func TestCreateNotificationChannelWithAutoLinkOnlyLinksFirstChannel(t *testing.T) {
	st, err := Open(t.TempDir() + "/autolink.db")
	if err != nil {
		t.Fatalf("Open: %v", err)
	}
	defer st.Close()
	if err := st.Migrate(t.Context()); err != nil {
		t.Fatalf("Migrate: %v", err)
	}
	setTestCipher(t, st)

	now := time.Now().UTC()
	monitorID, err := st.CreateMonitor(t.Context(), model.Monitor{
		Name: "Auto link", Type: model.MonitorTypeHTTP,
		HTTP:     &model.HTTPConfig{URL: "https://example.com", Method: "GET", ExpectedStatus: "200-299"},
		Interval: time.Minute, Timeout: 10 * time.Second,
		FailThreshold: 1, RecoverThreshold: 1, Enabled: true, NotifyEnabled: true,
	}, now)
	if err != nil {
		t.Fatalf("CreateMonitor: %v", err)
	}

	firstID, err := st.CreateNotificationChannelWithAutoLink(t.Context(), model.NotificationChannel{
		Name: "First", Type: model.NotificationChannelWebhook, Enabled: true,
		WebhookURL: "https://example.com/first",
	}, "", now)
	if err != nil {
		t.Fatalf("CreateNotificationChannelWithAutoLink first: %v", err)
	}
	ids, err := st.EnabledNotificationChannelIDsForMonitor(t.Context(), monitorID)
	if err != nil {
		t.Fatalf("EnabledNotificationChannelIDsForMonitor: %v", err)
	}
	if len(ids) != 1 || ids[0] != firstID {
		t.Fatalf("first channel links = %v, want [%d]", ids, firstID)
	}

	secondID, err := st.CreateNotificationChannelWithAutoLink(t.Context(), model.NotificationChannel{
		Name: "Second", Type: model.NotificationChannelWebhook, Enabled: true,
		WebhookURL: "https://example.com/second",
	}, "", now)
	if err != nil {
		t.Fatalf("CreateNotificationChannelWithAutoLink second: %v", err)
	}
	ids, err = st.EnabledNotificationChannelIDsForMonitor(t.Context(), monitorID)
	if err != nil {
		t.Fatalf("EnabledNotificationChannelIDsForMonitor second: %v", err)
	}
	if len(ids) != 1 || ids[0] != firstID {
		t.Fatalf("second channel links = %v, want [%d] not [%d]", ids, firstID, secondID)
	}
}
