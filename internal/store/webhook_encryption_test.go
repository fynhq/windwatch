package store

import (
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/fynhq/windwatch/internal/model"
	"github.com/fynhq/windwatch/internal/secret"
)

func rawWebhookURL(t *testing.T, st *Store, id int64) string {
	t.Helper()
	var value string
	if err := st.db.QueryRowContext(t.Context(),
		"SELECT webhook_url FROM notification_channels WHERE id = ?", id).Scan(&value); err != nil {
		t.Fatalf("read raw webhook_url: %v", err)
	}
	return value
}

func rawChannelSecret(t *testing.T, st *Store, id int64) string {
	t.Helper()
	var value string
	if err := st.db.QueryRowContext(t.Context(),
		"SELECT secret_enc FROM notification_channels WHERE id = ?", id).Scan(&value); err != nil {
		t.Fatalf("read raw secret_enc: %v", err)
	}
	return value
}

func rawProxyPassword(t *testing.T, st *Store, id int64) string {
	t.Helper()
	var value string
	if err := st.db.QueryRowContext(t.Context(),
		"SELECT password_enc FROM proxies WHERE id = ?", id).Scan(&value); err != nil {
		t.Fatalf("read raw password_enc: %v", err)
	}
	return value
}

func rawPushTokenEnc(t *testing.T, st *Store, monitorID int64) string {
	t.Helper()
	var value string
	if err := st.db.QueryRowContext(t.Context(),
		"SELECT token_enc FROM push_tokens WHERE monitor_id = ?", monitorID).Scan(&value); err != nil {
		t.Fatalf("read raw token_enc: %v", err)
	}
	return value
}

func execTestSQL(t *testing.T, st *Store, query string, args ...any) {
	t.Helper()
	if _, err := st.db.ExecContext(t.Context(), query, args...); err != nil {
		t.Fatalf("exec %q: %v", query, err)
	}
}

func TestNotificationWebhookURLStoredEncrypted(t *testing.T) {
	st := newStoreTest(t)
	cipher := setTestCipher(t, st)
	const webhookURL = "https://hooks.example.com/services/SECRET?token=SECRET"
	id, err := st.CreateNotificationChannel(t.Context(), model.NotificationChannel{
		Name: "Encrypted hook", Type: model.NotificationChannelWebhook, Enabled: true,
		WebhookURL: webhookURL,
	}, "", time.Now().UTC())
	if err != nil {
		t.Fatalf("CreateNotificationChannel: %v", err)
	}
	raw := rawWebhookURL(t, st, id)
	if raw == webhookURL || !strings.HasPrefix(raw, "v3:") || !secret.IsCiphertext(raw) {
		t.Fatalf("stored webhook URL is not v3 ciphertext: %q", raw)
	}
	opened, err := cipher.Open(secret.StorageWebhookURL, id, raw)
	if err != nil || opened != webhookURL {
		t.Fatalf("Open webhook URL = %q err=%v", opened, err)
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
	if err := st.UpdateNotificationChannel(t.Context(), updated, nil, time.Now().UTC()); err != nil {
		t.Fatalf("UpdateNotificationChannel: %v", err)
	}
	rawUpdated := rawWebhookURL(t, st, id)
	if rawUpdated == updated.WebhookURL || !strings.HasPrefix(rawUpdated, "v3:") {
		t.Fatalf("updated webhook URL is not v3 ciphertext: %q", rawUpdated)
	}
	opened, err = cipher.Open(secret.StorageWebhookURL, id, rawUpdated)
	if err != nil || opened != updated.WebhookURL {
		t.Fatalf("Open updated webhook URL = %q err=%v", opened, err)
	}
	channel, err = st.NotificationChannelByID(t.Context(), id)
	if err != nil {
		t.Fatalf("NotificationChannelByID after update: %v", err)
	}
	if channel.WebhookURL != updated.WebhookURL {
		t.Fatalf("decrypted updated webhook URL = %q", channel.WebhookURL)
	}
}

func TestNotificationChannelSecretStoredEncryptedAndUpdated(t *testing.T) {
	st := newStoreTest(t)
	cipher := setTestCipher(t, st)
	now := time.Date(2026, 12, 1, 10, 0, 0, 0, time.UTC)
	const telegramSecret = "telegram-bot-token-secret"
	telegramID, err := st.CreateNotificationChannel(t.Context(), model.NotificationChannel{
		Name: "Telegram hook", Type: model.NotificationChannelTelegram, Enabled: true,
		TelegramChatIDs: "12345",
	}, telegramSecret, now)
	if err != nil {
		t.Fatalf("CreateNotificationChannel telegram: %v", err)
	}
	rawTelegramSecret := rawChannelSecret(t, st, telegramID)
	if rawTelegramSecret == telegramSecret || !strings.HasPrefix(rawTelegramSecret, "v3:") {
		t.Fatalf("stored telegram secret is not v3 ciphertext: %q", rawTelegramSecret)
	}
	if opened, err := cipher.Open(secret.StorageTelegramToken, telegramID, rawTelegramSecret); err != nil || opened != telegramSecret {
		t.Fatalf("Open telegram secret = %q err=%v", opened, err)
	}
	telegram, err := st.NotificationChannelByID(t.Context(), telegramID)
	if err != nil {
		t.Fatalf("NotificationChannelByID telegram: %v", err)
	}
	if telegram.SecretEnc != rawTelegramSecret || telegram.SecretEnc == telegramSecret {
		t.Fatalf("scanned SecretEnc = %q, want raw v3 ciphertext", telegram.SecretEnc)
	}
	if got, err := st.NotificationChannelSecret(telegram); err != nil || got != telegramSecret {
		t.Fatalf("NotificationChannelSecret = %q err=%v", got, err)
	}

	telegram.Name = "Telegram renamed"
	if err := st.UpdateNotificationChannel(t.Context(), telegram, nil, now.Add(time.Minute)); err != nil {
		t.Fatalf("UpdateNotificationChannel preserving secret: %v", err)
	}
	if raw := rawChannelSecret(t, st, telegramID); raw != rawTelegramSecret {
		t.Fatalf("nil secret update changed secret_enc: %q -> %q", rawTelegramSecret, raw)
	}
	telegram, err = st.NotificationChannelByID(t.Context(), telegramID)
	if err != nil || telegram.Name != "Telegram renamed" {
		t.Fatalf("NotificationChannelByID after rename = %+v err=%v", telegram, err)
	}
	if got, err := st.NotificationChannelSecret(telegram); err != nil || got != telegramSecret {
		t.Fatalf("NotificationChannelSecret after unchanged update = %q err=%v", got, err)
	}

	rotatedSecret := "telegram-rotated-token-secret"
	if err := st.UpdateNotificationChannel(t.Context(), telegram, &rotatedSecret, now.Add(2*time.Minute)); err != nil {
		t.Fatalf("UpdateNotificationChannel rotating secret: %v", err)
	}
	rawRotated := rawChannelSecret(t, st, telegramID)
	if rawRotated == rawTelegramSecret || rawRotated == rotatedSecret || !strings.HasPrefix(rawRotated, "v3:") {
		t.Fatalf("rotated telegram secret is not fresh v3 ciphertext: %q", rawRotated)
	}
	if opened, err := cipher.Open(secret.StorageTelegramToken, telegramID, rawRotated); err != nil || opened != rotatedSecret {
		t.Fatalf("Open rotated telegram secret = %q err=%v", opened, err)
	}
	telegram, err = st.NotificationChannelByID(t.Context(), telegramID)
	if err != nil {
		t.Fatalf("NotificationChannelByID after rotation: %v", err)
	}
	if got, err := st.NotificationChannelSecret(telegram); err != nil || got != rotatedSecret {
		t.Fatalf("NotificationChannelSecret after rotation = %q err=%v", got, err)
	}

	emptySecret := ""
	if err := st.UpdateNotificationChannel(t.Context(), telegram, &emptySecret, now.Add(3*time.Minute)); err != nil {
		t.Fatalf("UpdateNotificationChannel clearing secret: %v", err)
	}
	if raw := rawChannelSecret(t, st, telegramID); raw != "" {
		t.Fatalf("cleared secret_enc = %q, want empty", raw)
	}
	telegram, err = st.NotificationChannelByID(t.Context(), telegramID)
	if err != nil {
		t.Fatalf("NotificationChannelByID after clear: %v", err)
	}
	if telegram.SecretEnc != "" {
		t.Fatalf("SecretEnc after clear = %q", telegram.SecretEnc)
	}
	if got, err := st.NotificationChannelSecret(telegram); err != nil || got != "" {
		t.Fatalf("NotificationChannelSecret after clear = %q err=%v", got, err)
	}

	const webhookURL = "https://hooks.example.com/secret-hook"
	const webhookSecret = "webhook-signing-secret"
	webhookID, err := st.CreateNotificationChannel(t.Context(), model.NotificationChannel{
		Name: "Signing hook", Type: model.NotificationChannelWebhook, Enabled: true,
		WebhookURL: webhookURL,
	}, webhookSecret, now)
	if err != nil {
		t.Fatalf("CreateNotificationChannel webhook: %v", err)
	}
	rawWebhookSecret := rawChannelSecret(t, st, webhookID)
	rawWebhookURLValue := rawWebhookURL(t, st, webhookID)
	if rawWebhookSecret == webhookSecret || !strings.HasPrefix(rawWebhookSecret, "v3:") {
		t.Fatalf("stored webhook secret is not v3 ciphertext: %q", rawWebhookSecret)
	}
	if rawWebhookURLValue == webhookURL || !strings.HasPrefix(rawWebhookURLValue, "v3:") {
		t.Fatalf("stored webhook URL is not v3 ciphertext: %q", rawWebhookURLValue)
	}
	if opened, err := cipher.Open(secret.StorageWebhookSecret, webhookID, rawWebhookSecret); err != nil || opened != webhookSecret {
		t.Fatalf("Open webhook secret = %q err=%v", opened, err)
	}
	if opened, err := cipher.Open(secret.StorageWebhookURL, webhookID, rawWebhookURLValue); err != nil || opened != webhookURL {
		t.Fatalf("Open webhook URL = %q err=%v", opened, err)
	}
	if _, err := cipher.Open(secret.StorageTelegramToken, webhookID, rawWebhookSecret); err == nil {
		t.Fatal("webhook secret opened with telegram purpose")
	}
	if _, err := cipher.Open(secret.StorageWebhookSecret, webhookID, rawWebhookURLValue); err == nil {
		t.Fatal("webhook URL opened with webhook secret purpose")
	}
	webhook, err := st.NotificationChannelByID(t.Context(), webhookID)
	if err != nil {
		t.Fatalf("NotificationChannelByID webhook: %v", err)
	}
	if webhook.SecretEnc != rawWebhookSecret || webhook.WebhookURL != webhookURL {
		t.Fatalf("webhook channel = SecretEnc %q WebhookURL %q", webhook.SecretEnc, webhook.WebhookURL)
	}
	if got, err := st.NotificationChannelSecret(webhook); err != nil || got != webhookSecret {
		t.Fatalf("NotificationChannelSecret webhook = %q err=%v", got, err)
	}

	webhook.WebhookURL = "https://hooks.example.com/secret-hook-2"
	if err := st.UpdateNotificationChannel(t.Context(), webhook, nil, now.Add(4*time.Minute)); err != nil {
		t.Fatalf("UpdateNotificationChannel webhook URL: %v", err)
	}
	if raw := rawChannelSecret(t, st, webhookID); raw != rawWebhookSecret {
		t.Fatalf("webhook URL update changed secret_enc: %q -> %q", rawWebhookSecret, raw)
	}
	webhook, err = st.NotificationChannelByID(t.Context(), webhookID)
	if err != nil {
		t.Fatalf("NotificationChannelByID webhook after update: %v", err)
	}
	if webhook.WebhookURL != "https://hooks.example.com/secret-hook-2" {
		t.Fatalf("updated webhook URL = %q", webhook.WebhookURL)
	}
	if got, err := st.NotificationChannelSecret(webhook); err != nil || got != webhookSecret {
		t.Fatalf("NotificationChannelSecret after URL update = %q err=%v", got, err)
	}
}

func TestSecretWritesRequireCipher(t *testing.T) {
	ctx := t.Context()
	st, err := Open(filepath.Join(t.TempDir(), "no-cipher.db"))
	if err != nil {
		t.Fatalf("Open: %v", err)
	}
	t.Cleanup(func() { _ = st.Close() })
	if err := st.Migrate(ctx); err != nil {
		t.Fatalf("Migrate: %v", err)
	}
	now := time.Date(2026, 12, 1, 12, 0, 0, 0, time.UTC)

	if _, err := st.CreateProxy(ctx, model.Proxy{
		Name: "Cipherless proxy", Type: model.ProxyHTTP, Address: "127.0.0.1:7890",
	}, "proxy-secret", now); err == nil {
		t.Fatal("CreateProxy with password accepted a missing cipher")
	}
	var proxyCount int
	if err := st.db.QueryRowContext(ctx, "SELECT COUNT(*) FROM proxies").Scan(&proxyCount); err != nil {
		t.Fatalf("count proxies: %v", err)
	}
	if proxyCount != 0 {
		t.Fatalf("failed proxy creation left %d rows", proxyCount)
	}
	proxyID, err := st.CreateProxy(ctx, model.Proxy{
		Name: "No password proxy", Type: model.ProxyHTTP, Address: "127.0.0.1:7891",
	}, "", now)
	if err != nil {
		t.Fatalf("CreateProxy without password: %v", err)
	}
	proxy, err := st.ProxyByID(ctx, proxyID)
	if err != nil {
		t.Fatalf("ProxyByID: %v", err)
	}
	newPassword := "proxy-secret"
	if err := st.UpdateProxy(ctx, proxy, &newPassword, now.Add(time.Minute)); err == nil {
		t.Fatal("UpdateProxy with password accepted a missing cipher")
	}
	proxy, err = st.ProxyByID(ctx, proxyID)
	if err != nil || proxy.PasswordEnc != "" {
		t.Fatalf("failed proxy password update changed row: %+v err=%v", proxy, err)
	}

	if _, err := st.CreateNotificationChannel(ctx, model.NotificationChannel{
		Name: "Cipherless hook", Type: model.NotificationChannelWebhook, Enabled: true,
		WebhookURL: "https://example.com/hook",
	}, "", now); err == nil {
		t.Fatal("CreateNotificationChannel with webhook URL accepted a missing cipher")
	}
	if _, err := st.CreateNotificationChannel(ctx, model.NotificationChannel{
		Name: "Cipherless telegram", Type: model.NotificationChannelTelegram, Enabled: true,
		TelegramChatIDs: "12345",
	}, "telegram-token", now); err == nil {
		t.Fatal("CreateNotificationChannel with secret accepted a missing cipher")
	}
	var channelCount int
	if err := st.db.QueryRowContext(ctx, "SELECT COUNT(*) FROM notification_channels").Scan(&channelCount); err != nil {
		t.Fatalf("count channels: %v", err)
	}
	if channelCount != 0 {
		t.Fatalf("failed channel creation left %d rows", channelCount)
	}
	telegramID, err := st.CreateNotificationChannel(ctx, model.NotificationChannel{
		Name: "Secretless telegram", Type: model.NotificationChannelTelegram, Enabled: true,
		TelegramChatIDs: "12345",
	}, "", now)
	if err != nil {
		t.Fatalf("CreateNotificationChannel without secret: %v", err)
	}
	telegram, err := st.NotificationChannelByID(ctx, telegramID)
	if err != nil {
		t.Fatalf("NotificationChannelByID: %v", err)
	}
	telegramSecret := "telegram-token"
	if err := st.UpdateNotificationChannel(ctx, telegram, &telegramSecret, now.Add(2*time.Minute)); err == nil {
		t.Fatal("UpdateNotificationChannel with secret accepted a missing cipher")
	}

	if _, err := st.CreateMonitorWithPushToken(ctx, model.Monitor{
		Name: "Cipherless push", Type: model.MonitorTypePush,
		Interval: time.Minute, Timeout: 5 * time.Second,
		FailThreshold: 1, RecoverThreshold: 1, Enabled: true,
	}, "push-token", now); err == nil {
		t.Fatal("CreateMonitorWithPushToken accepted a missing cipher")
	}
	var monitorCount int
	if err := st.db.QueryRowContext(ctx, "SELECT COUNT(*) FROM monitors").Scan(&monitorCount); err != nil {
		t.Fatalf("count monitors: %v", err)
	}
	if monitorCount != 0 {
		t.Fatalf("failed push monitor creation left %d rows", monitorCount)
	}
	monitorID, err := st.CreateMonitor(ctx, testHTTPMonitor("https://example.com"), now)
	if err != nil {
		t.Fatalf("CreateMonitor without cipher: %v", err)
	}
	if err := st.ReplacePushToken(ctx, monitorID, "push-token", now.Add(3*time.Minute)); err == nil {
		t.Fatal("ReplacePushToken accepted a missing cipher")
	}
	if _, err := st.MigrateStoredSecrets(ctx, now); err == nil {
		t.Fatal("MigrateStoredSecrets accepted a missing cipher")
	}
}

func TestMigrateStoredSecretsMigratesLegacyAndBindsV3(t *testing.T) {
	ctx := t.Context()
	st := newStoreTest(t)
	cipher := setTestCipher(t, st)
	now := time.Date(2026, 12, 1, 12, 0, 0, 0, time.UTC)

	const proxyPassword = "legacy-proxy-password"
	proxyID, err := st.CreateProxy(ctx, model.Proxy{
		Name: "Legacy proxy", Type: model.ProxyHTTP, Address: "127.0.0.1:8080", Username: "user",
	}, proxyPassword, now)
	if err != nil {
		t.Fatalf("CreateProxy: %v", err)
	}
	legacyProxyPassword, err := cipher.EncryptLegacyV1(proxyPassword)
	if err != nil {
		t.Fatalf("EncryptLegacyV1 proxy: %v", err)
	}
	execTestSQL(t, st, "UPDATE proxies SET password_enc = ? WHERE id = ?", legacyProxyPassword, proxyID)

	const telegramToken = "legacy-telegram-token"
	telegramID, err := st.CreateNotificationChannel(ctx, model.NotificationChannel{
		Name: "Legacy Telegram", Type: model.NotificationChannelTelegram, Enabled: true, TelegramChatIDs: "12345",
	}, telegramToken, now)
	if err != nil {
		t.Fatalf("CreateNotificationChannel telegram: %v", err)
	}
	legacyTelegramToken, err := cipher.EncryptLegacyV1(telegramToken)
	if err != nil {
		t.Fatalf("EncryptLegacyV1 telegram: %v", err)
	}
	execTestSQL(t, st, "UPDATE notification_channels SET secret_enc = ? WHERE id = ?", legacyTelegramToken, telegramID)

	const plainWebhookURL = "https://hooks.example.com/legacy-plain"
	const webhookSecret = "legacy-webhook-secret"
	plainHookID, err := st.CreateNotificationChannel(ctx, model.NotificationChannel{
		Name: "Legacy plain hook", Type: model.NotificationChannelWebhook, Enabled: true,
		WebhookURL: plainWebhookURL, WebhookFormat: model.WebhookFormatGeneric,
	}, webhookSecret, now)
	if err != nil {
		t.Fatalf("CreateNotificationChannel plain hook: %v", err)
	}
	legacyWebhookSecret, err := cipher.EncryptLegacyV1(webhookSecret)
	if err != nil {
		t.Fatalf("EncryptLegacyV1 webhook secret: %v", err)
	}
	execTestSQL(t, st, "UPDATE notification_channels SET webhook_url = ?, secret_enc = ? WHERE id = ?",
		plainWebhookURL, legacyWebhookSecret, plainHookID)

	const v1WebhookURL = "https://hooks.example.com/legacy-v1"
	v1HookID, err := st.CreateNotificationChannel(ctx, model.NotificationChannel{
		Name: "Legacy v1 hook", Type: model.NotificationChannelWebhook, Enabled: true,
		WebhookURL: v1WebhookURL,
	}, "", now)
	if err != nil {
		t.Fatalf("CreateNotificationChannel v1 hook: %v", err)
	}
	legacyURL, err := cipher.EncryptLegacyV1(v1WebhookURL)
	if err != nil {
		t.Fatalf("EncryptLegacyV1 webhook URL: %v", err)
	}
	execTestSQL(t, st, "UPDATE notification_channels SET webhook_url = ? WHERE id = ?", legacyURL, v1HookID)

	const pushToken = "legacy-push-token"
	pushMonitorID, err := st.CreateMonitorWithPushToken(ctx, model.Monitor{
		Name: "Legacy push", Type: model.MonitorTypePush,
		Interval: time.Minute, Timeout: 5 * time.Second,
		FailThreshold: 1, RecoverThreshold: 1, Enabled: true,
	}, pushToken, now)
	if err != nil {
		t.Fatalf("CreateMonitorWithPushToken: %v", err)
	}
	legacyPushToken, err := cipher.EncryptLegacyV1(pushToken)
	if err != nil {
		t.Fatalf("EncryptLegacyV1 push token: %v", err)
	}
	execTestSQL(t, st, "UPDATE push_tokens SET token_enc = ? WHERE monitor_id = ?", legacyPushToken, pushMonitorID)

	if hasV3, err := st.HasV3Secrets(ctx); err != nil || hasV3 {
		t.Fatalf("HasV3Secrets before migration = %v err=%v, want false", hasV3, err)
	}
	proxy, err := st.ProxyByID(ctx, proxyID)
	if err != nil {
		t.Fatalf("ProxyByID: %v", err)
	}
	if _, err := st.ProxyPassword(ctx, proxy); err == nil {
		t.Fatal("ProxyPassword accepted v1 ciphertext")
	}
	if _, _, err := st.ProxyConnection(ctx, proxyID); err == nil {
		t.Fatal("ProxyConnection accepted v1 ciphertext")
	}
	if _, err := st.NotificationChannelByID(ctx, plainHookID); err == nil {
		t.Fatal("NotificationChannelByID accepted plaintext webhook URL")
	}
	if _, err := st.NotificationChannelByID(ctx, v1HookID); err == nil {
		t.Fatal("NotificationChannelByID accepted v1 webhook URL")
	}
	telegramChannel, err := st.NotificationChannelByID(ctx, telegramID)
	if err != nil {
		t.Fatalf("NotificationChannelByID telegram: %v", err)
	}
	if _, err := st.NotificationChannelSecret(telegramChannel); err == nil {
		t.Fatal("NotificationChannelSecret accepted v1 secret")
	}
	if _, err := st.PushTokenPlaintext(ctx, pushMonitorID); err == nil {
		t.Fatal("PushTokenPlaintext accepted v1 push token")
	}

	result, err := st.MigrateStoredSecrets(ctx, now.Add(time.Minute))
	if err != nil {
		t.Fatalf("MigrateStoredSecrets: %v", err)
	}
	if result.Migrated != 6 {
		t.Fatalf("MigrateStoredSecrets migrated = %d, want 6", result.Migrated)
	}
	if len(result.Warnings) != 0 {
		t.Fatalf("MigrateStoredSecrets warnings = %v, want none", result.Warnings)
	}

	checkV3 := func(label, raw string, purpose secret.StoragePurpose, recordID int64, want string) {
		t.Helper()
		if raw == "" || raw == want || !strings.HasPrefix(raw, "v3:") || !secret.IsCiphertext(raw) {
			t.Fatalf("%s was not stored as v3 ciphertext: %q", label, raw)
		}
		got, err := cipher.Open(purpose, recordID, raw)
		if err != nil || got != want {
			t.Fatalf("%s Open = %q err=%v, want %q", label, got, err, want)
		}
	}

	before := map[string]string{
		"proxy password":  rawProxyPassword(t, st, proxyID),
		"plain hook URL":  rawWebhookURL(t, st, plainHookID),
		"webhook secret":  rawChannelSecret(t, st, plainHookID),
		"v1 hook URL":     rawWebhookURL(t, st, v1HookID),
		"telegram secret": rawChannelSecret(t, st, telegramID),
		"push token":      rawPushTokenEnc(t, st, pushMonitorID),
	}
	checkV3("proxy password", before["proxy password"], secret.StorageProxyPassword, proxyID, proxyPassword)
	checkV3("plain hook URL", before["plain hook URL"], secret.StorageWebhookURL, plainHookID, plainWebhookURL)
	checkV3("webhook secret", before["webhook secret"], secret.StorageWebhookSecret, plainHookID, webhookSecret)
	checkV3("v1 hook URL", before["v1 hook URL"], secret.StorageWebhookURL, v1HookID, v1WebhookURL)
	checkV3("telegram secret", before["telegram secret"], secret.StorageTelegramToken, telegramID, telegramToken)
	checkV3("push token", before["push token"], secret.StoragePushToken, pushMonitorID, pushToken)

	if hasV3, err := st.HasV3Secrets(ctx); err != nil || !hasV3 {
		t.Fatalf("HasV3Secrets after migration = %v err=%v, want true", hasV3, err)
	}
	if _, password, err := st.ProxyConnection(ctx, proxyID); err != nil || password != proxyPassword {
		t.Fatalf("ProxyConnection password = %q err=%v", password, err)
	}
	plainHook, err := st.NotificationChannelByID(ctx, plainHookID)
	if err != nil || plainHook.WebhookURL != plainWebhookURL {
		t.Fatalf("plain webhook channel = %q err=%v", plainHook.WebhookURL, err)
	}
	if got, err := st.NotificationChannelSecret(plainHook); err != nil || got != webhookSecret {
		t.Fatalf("plain webhook secret = %q err=%v", got, err)
	}
	v1Hook, err := st.NotificationChannelByID(ctx, v1HookID)
	if err != nil || v1Hook.WebhookURL != v1WebhookURL {
		t.Fatalf("v1 webhook channel = %q err=%v", v1Hook.WebhookURL, err)
	}
	telegramChannel, err = st.NotificationChannelByID(ctx, telegramID)
	if err != nil {
		t.Fatalf("NotificationChannelByID telegram after migration: %v", err)
	}
	if got, err := st.NotificationChannelSecret(telegramChannel); err != nil || got != telegramToken {
		t.Fatalf("telegram secret = %q err=%v", got, err)
	}
	if plain, err := st.PushTokenPlaintext(ctx, pushMonitorID); err != nil || plain != pushToken {
		t.Fatalf("PushTokenPlaintext = %q err=%v", plain, err)
	}

	wrongOpen := []struct {
		label   string
		purpose secret.StoragePurpose
		id      int64
		raw     string
	}{
		{"proxy wrong id", secret.StorageProxyPassword, proxyID + 100, before["proxy password"]},
		{"proxy wrong purpose", secret.StoragePushToken, proxyID, before["proxy password"]},
		{"webhook URL wrong id", secret.StorageWebhookURL, plainHookID + 100, before["plain hook URL"]},
		{"webhook URL wrong purpose", secret.StorageWebhookSecret, plainHookID, before["plain hook URL"]},
		{"webhook secret wrong id", secret.StorageWebhookSecret, plainHookID + 100, before["webhook secret"]},
		{"webhook secret wrong purpose", secret.StorageTelegramToken, plainHookID, before["webhook secret"]},
		{"telegram wrong id", secret.StorageTelegramToken, telegramID + 100, before["telegram secret"]},
		{"telegram wrong purpose", secret.StorageWebhookSecret, telegramID, before["telegram secret"]},
		{"push wrong id", secret.StoragePushToken, pushMonitorID + 100, before["push token"]},
		{"push wrong purpose", secret.StorageProxyPassword, pushMonitorID, before["push token"]},
	}
	for _, tc := range wrongOpen {
		if _, err := cipher.Open(tc.purpose, tc.id, tc.raw); err == nil {
			t.Fatalf("%s accepted ciphertext", tc.label)
		}
	}
	if _, err := st.ProxyPassword(ctx, model.Proxy{ID: proxyID + 100, PasswordEnc: before["proxy password"]}); err == nil {
		t.Fatal("ProxyPassword accepted ciphertext bound to another record")
	}
	if _, err := st.NotificationChannelSecret(model.NotificationChannel{
		ID: plainHookID + 100, Type: model.NotificationChannelWebhook, SecretEnc: before["webhook secret"],
	}); err == nil {
		t.Fatal("NotificationChannelSecret accepted ciphertext bound to another record")
	}
	if _, err := st.NotificationChannelSecret(model.NotificationChannel{
		ID: telegramID, Type: model.NotificationChannelWebhook, SecretEnc: before["telegram secret"],
	}); err == nil {
		t.Fatal("NotificationChannelSecret accepted ciphertext bound to another purpose")
	}

	second, err := st.MigrateStoredSecrets(ctx, now.Add(2*time.Minute))
	if err != nil {
		t.Fatalf("second MigrateStoredSecrets: %v", err)
	}
	if second.Migrated != 0 || len(second.Warnings) != 0 {
		t.Fatalf("second MigrateStoredSecrets = %+v, want no changes or warnings", second)
	}
	after := map[string]string{
		"proxy password":  rawProxyPassword(t, st, proxyID),
		"plain hook URL":  rawWebhookURL(t, st, plainHookID),
		"webhook secret":  rawChannelSecret(t, st, plainHookID),
		"v1 hook URL":     rawWebhookURL(t, st, v1HookID),
		"telegram secret": rawChannelSecret(t, st, telegramID),
		"push token":      rawPushTokenEnc(t, st, pushMonitorID),
	}
	for label, raw := range before {
		if after[label] != raw {
			t.Fatalf("%s ciphertext changed on second migration: %q -> %q", label, raw, after[label])
		}
	}
}

func TestMigrateStoredSecretsKeepsV3Ciphertext(t *testing.T) {
	ctx := t.Context()
	st := newStoreTest(t)
	setTestCipher(t, st)
	now := time.Date(2026, 12, 1, 12, 0, 0, 0, time.UTC)

	proxyID, err := st.CreateProxy(ctx, model.Proxy{
		Name: "V3 proxy", Type: model.ProxyHTTP, Address: "127.0.0.1:8080",
	}, "v3-proxy-password", now)
	if err != nil {
		t.Fatalf("CreateProxy: %v", err)
	}
	telegramID, err := st.CreateNotificationChannel(ctx, model.NotificationChannel{
		Name: "V3 Telegram", Type: model.NotificationChannelTelegram, Enabled: true, TelegramChatIDs: "12345",
	}, "v3-telegram-token", now)
	if err != nil {
		t.Fatalf("CreateNotificationChannel telegram: %v", err)
	}
	webhookID, err := st.CreateNotificationChannel(ctx, model.NotificationChannel{
		Name: "V3 webhook", Type: model.NotificationChannelWebhook, Enabled: true,
		WebhookURL: "https://hooks.example.com/v3",
	}, "v3-webhook-secret", now)
	if err != nil {
		t.Fatalf("CreateNotificationChannel webhook: %v", err)
	}
	pushMonitorID, err := st.CreateMonitorWithPushToken(ctx, model.Monitor{
		Name: "V3 push", Type: model.MonitorTypePush,
		Interval: time.Minute, Timeout: 5 * time.Second,
		FailThreshold: 1, RecoverThreshold: 1, Enabled: true,
	}, "v3-push-token", now)
	if err != nil {
		t.Fatalf("CreateMonitorWithPushToken: %v", err)
	}

	rawRows := []struct {
		label string
		get   func() string
	}{
		{"proxy password", func() string { return rawProxyPassword(t, st, proxyID) }},
		{"telegram secret", func() string { return rawChannelSecret(t, st, telegramID) }},
		{"webhook URL", func() string { return rawWebhookURL(t, st, webhookID) }},
		{"webhook secret", func() string { return rawChannelSecret(t, st, webhookID) }},
		{"push token", func() string { return rawPushTokenEnc(t, st, pushMonitorID) }},
	}
	before := make(map[string]string, len(rawRows))
	for _, row := range rawRows {
		raw := row.get()
		if !strings.HasPrefix(raw, "v3:") {
			t.Fatalf("%s is not v3 ciphertext: %q", row.label, raw)
		}
		before[row.label] = raw
	}
	if hasV3, err := st.HasV3Secrets(ctx); err != nil || !hasV3 {
		t.Fatalf("HasV3Secrets = %v err=%v, want true", hasV3, err)
	}

	for round := 1; round <= 2; round++ {
		result, err := st.MigrateStoredSecrets(ctx, now.Add(time.Duration(round)*time.Minute))
		if err != nil {
			t.Fatalf("MigrateStoredSecrets round %d: %v", round, err)
		}
		if result.Migrated != 0 || len(result.Warnings) != 0 {
			t.Fatalf("MigrateStoredSecrets round %d = %+v, want no changes or warnings", round, result)
		}
		for _, row := range rawRows {
			if current := row.get(); current != before[row.label] {
				t.Fatalf("%s changed on migration round %d: %q -> %q", row.label, round, before[row.label], current)
			}
		}
	}
}

func TestMigrateStoredSecretsWarnsOnV2AndKeepsValues(t *testing.T) {
	ctx := t.Context()
	st := newStoreTest(t)
	cipher := setTestCipher(t, st)
	now := time.Date(2026, 12, 1, 12, 0, 0, 0, time.UTC)

	proxyV2ID, err := st.CreateProxy(ctx, model.Proxy{
		Name: "V2 proxy", Type: model.ProxyHTTP, Address: "127.0.0.1:8080",
	}, "placeholder", now)
	if err != nil {
		t.Fatalf("CreateProxy v2: %v", err)
	}
	v2Proxy, err := cipher.EncryptWithPurpose("proxy-form", "stale-v2-proxy")
	if err != nil {
		t.Fatalf("EncryptWithPurpose v2 proxy: %v", err)
	}
	execTestSQL(t, st, "UPDATE proxies SET password_enc = ? WHERE id = ?", v2Proxy, proxyV2ID)

	proxyUnknownID, err := st.CreateProxy(ctx, model.Proxy{
		Name: "Unknown proxy", Type: model.ProxyHTTP, Address: "127.0.0.1:8081",
	}, "placeholder", now)
	if err != nil {
		t.Fatalf("CreateProxy unknown: %v", err)
	}
	execTestSQL(t, st, "UPDATE proxies SET password_enc = ? WHERE id = ?", "unrecognized-legacy-envelope", proxyUnknownID)

	telegramID, err := st.CreateNotificationChannel(ctx, model.NotificationChannel{
		Name: "V2 Telegram", Type: model.NotificationChannelTelegram, Enabled: true, TelegramChatIDs: "12345",
	}, "placeholder", now)
	if err != nil {
		t.Fatalf("CreateNotificationChannel telegram: %v", err)
	}
	v2Telegram, err := cipher.EncryptWithPurpose("proxy-form", "stale-v2-telegram")
	if err != nil {
		t.Fatalf("EncryptWithPurpose v2 telegram: %v", err)
	}
	execTestSQL(t, st, "UPDATE notification_channels SET secret_enc = ? WHERE id = ?", v2Telegram, telegramID)

	webhookID, err := st.CreateNotificationChannel(ctx, model.NotificationChannel{
		Name: "V2 webhook", Type: model.NotificationChannelWebhook, Enabled: true,
		WebhookURL: "https://hooks.example.com/v3-stable",
	}, "placeholder", now)
	if err != nil {
		t.Fatalf("CreateNotificationChannel webhook: %v", err)
	}
	v2WebhookSecret, err := cipher.EncryptWithPurpose("proxy-form", "stale-v2-webhook")
	if err != nil {
		t.Fatalf("EncryptWithPurpose v2 webhook: %v", err)
	}
	execTestSQL(t, st, "UPDATE notification_channels SET secret_enc = ? WHERE id = ?", v2WebhookSecret, webhookID)

	pushMonitorID, err := st.CreateMonitorWithPushToken(ctx, model.Monitor{
		Name: "V2 push", Type: model.MonitorTypePush,
		Interval: time.Minute, Timeout: 5 * time.Second,
		FailThreshold: 1, RecoverThreshold: 1, Enabled: true,
	}, "placeholder-token", now)
	if err != nil {
		t.Fatalf("CreateMonitorWithPushToken: %v", err)
	}
	v2Push, err := cipher.EncryptWithPurpose("proxy-form", "stale-v2-push")
	if err != nil {
		t.Fatalf("EncryptWithPurpose v2 push: %v", err)
	}
	execTestSQL(t, st, "UPDATE push_tokens SET token_enc = ? WHERE monitor_id = ?", v2Push, pushMonitorID)

	before := map[string]string{
		"proxy v2":        rawProxyPassword(t, st, proxyV2ID),
		"proxy unknown":   rawProxyPassword(t, st, proxyUnknownID),
		"telegram secret": rawChannelSecret(t, st, telegramID),
		"webhook URL":     rawWebhookURL(t, st, webhookID),
		"webhook secret":  rawChannelSecret(t, st, webhookID),
		"push token":      rawPushTokenEnc(t, st, pushMonitorID),
	}
	if !strings.HasPrefix(before["webhook URL"], "v3:") {
		t.Fatalf("sibling webhook URL is not v3 ciphertext: %q", before["webhook URL"])
	}

	for round := 1; round <= 2; round++ {
		result, err := st.MigrateStoredSecrets(ctx, now.Add(time.Duration(round)*time.Minute))
		if err != nil {
			t.Fatalf("MigrateStoredSecrets round %d: %v", round, err)
		}
		if result.Migrated != 0 {
			t.Fatalf("MigrateStoredSecrets round %d migrated = %d, want 0", round, result.Migrated)
		}
		if len(result.Warnings) != 5 {
			t.Fatalf("MigrateStoredSecrets round %d warnings = %d (%v), want 5", round, len(result.Warnings), result.Warnings)
		}
		current := map[string]string{
			"proxy v2":        rawProxyPassword(t, st, proxyV2ID),
			"proxy unknown":   rawProxyPassword(t, st, proxyUnknownID),
			"telegram secret": rawChannelSecret(t, st, telegramID),
			"webhook URL":     rawWebhookURL(t, st, webhookID),
			"webhook secret":  rawChannelSecret(t, st, webhookID),
			"push token":      rawPushTokenEnc(t, st, pushMonitorID),
		}
		for label, raw := range before {
			if current[label] != raw {
				t.Fatalf("%s changed on migration round %d: %q -> %q", label, round, raw, current[label])
			}
		}
	}

	proxyV2, err := st.ProxyByID(ctx, proxyV2ID)
	if err != nil {
		t.Fatalf("ProxyByID: %v", err)
	}
	if _, err := st.ProxyPassword(ctx, proxyV2); err == nil {
		t.Fatal("ProxyPassword accepted v2 ciphertext")
	}
	telegram, err := st.NotificationChannelByID(ctx, telegramID)
	if err != nil {
		t.Fatalf("NotificationChannelByID telegram: %v", err)
	}
	if _, err := st.NotificationChannelSecret(telegram); err == nil {
		t.Fatal("NotificationChannelSecret accepted v2 ciphertext")
	}
	webhook, err := st.NotificationChannelByID(ctx, webhookID)
	if err != nil {
		t.Fatalf("NotificationChannelByID webhook: %v", err)
	}
	if _, err := st.NotificationChannelSecret(webhook); err == nil {
		t.Fatal("NotificationChannelSecret accepted v2 webhook secret")
	}
	if _, err := st.PushTokenPlaintext(ctx, pushMonitorID); err == nil {
		t.Fatal("PushTokenPlaintext accepted v2 ciphertext")
	}
}
