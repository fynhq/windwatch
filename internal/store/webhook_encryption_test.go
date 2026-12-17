package store

import (
	"strings"
	"testing"
	"time"

	"github.com/fynhq/windwatch/internal/model"
	"github.com/fynhq/windwatch/internal/secret"
)

func testStoreCipher(t *testing.T) *secret.Cipher {
	t.Helper()
	cipher, err := secret.NewCipher([]byte("0123456789abcdef0123456789abcdef"))
	if err != nil {
		t.Fatalf("NewCipher: %v", err)
	}
	return cipher
}

func rawWebhookURL(t *testing.T, st *Store, id int64) string {
	t.Helper()
	var value string
	if err := st.db.QueryRowContext(t.Context(),
		"SELECT webhook_url FROM notification_channels WHERE id = ?", id).Scan(&value); err != nil {
		t.Fatalf("read raw webhook_url: %v", err)
	}
	return value
}

func TestNotificationWebhookURLStoredEncrypted(t *testing.T) {
	st := newStoreTest(t)
	st.SetCipher(testStoreCipher(t))
	const webhookURL = "https://hooks.example.com/services/SECRET?token=SECRET"
	id, err := st.CreateNotificationChannel(t.Context(), model.NotificationChannel{
		Name: "Encrypted hook", Type: model.NotificationChannelWebhook, Enabled: true,
		WebhookURL: webhookURL,
	}, time.Now().UTC())
	if err != nil {
		t.Fatalf("CreateNotificationChannel: %v", err)
	}
	raw := rawWebhookURL(t, st, id)
	if raw == webhookURL || !secret.IsCiphertext(raw) {
		t.Fatalf("stored webhook URL is not encrypted: %q", raw)
	}
	channel, err := st.NotificationChannelByID(t.Context(), id)
	if err != nil {
		t.Fatalf("NotificationChannelByID: %v", err)
	}
	if channel.WebhookURL != webhookURL {
		t.Fatalf("decrypted webhook URL = %q", channel.WebhookURL)
	}

	updated := channel
	updated.WebhookURL = "https://hooks.example.com/services/OTHER?token=SECRET"
	if err := st.UpdateNotificationChannel(t.Context(), updated, time.Now().UTC()); err != nil {
		t.Fatalf("UpdateNotificationChannel: %v", err)
	}
	if raw := rawWebhookURL(t, st, id); raw == updated.WebhookURL || !secret.IsCiphertext(raw) {
		t.Fatalf("updated webhook URL is not encrypted: %q", raw)
	}
	channel, err = st.NotificationChannelByID(t.Context(), id)
	if err != nil {
		t.Fatalf("NotificationChannelByID after update: %v", err)
	}
	if channel.WebhookURL != updated.WebhookURL {
		t.Fatalf("decrypted updated webhook URL = %q", channel.WebhookURL)
	}
}

func TestEncryptLegacyWebhookURLs(t *testing.T) {
	st := newStoreTest(t)
	const webhookURL = "https://hooks.example.com/services/LEGACY"
	id, err := st.CreateNotificationChannel(t.Context(), model.NotificationChannel{
		Name: "Legacy hook", Type: model.NotificationChannelWebhook, Enabled: true,
		WebhookURL: webhookURL,
	}, time.Now().UTC())
	if err != nil {
		t.Fatalf("CreateNotificationChannel: %v", err)
	}
	if raw := rawWebhookURL(t, st, id); raw != webhookURL {
		t.Fatalf("cipherless store should keep plaintext, got %q", raw)
	}

	st.SetCipher(testStoreCipher(t))
	if err := st.EncryptLegacyWebhookURLs(t.Context()); err != nil {
		t.Fatalf("EncryptLegacyWebhookURLs: %v", err)
	}
	raw := rawWebhookURL(t, st, id)
	if raw == webhookURL || !strings.HasPrefix(raw, "v1:") {
		t.Fatalf("legacy webhook URL was not encrypted: %q", raw)
	}
	if err := st.EncryptLegacyWebhookURLs(t.Context()); err != nil {
		t.Fatalf("second EncryptLegacyWebhookURLs: %v", err)
	}
	if second := rawWebhookURL(t, st, id); second != raw {
		t.Fatal("migration re-encrypted an already encrypted value")
	}
	channel, err := st.NotificationChannelByID(t.Context(), id)
	if err != nil {
		t.Fatalf("NotificationChannelByID: %v", err)
	}
	if channel.WebhookURL != webhookURL {
		t.Fatalf("decrypted webhook URL = %q", channel.WebhookURL)
	}
}
