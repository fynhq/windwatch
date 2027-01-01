package app

import (
	"bytes"
	"context"
	"database/sql"
	"errors"
	"io"
	"log/slog"
	"net"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	_ "modernc.org/sqlite"

	"github.com/fynhq/windwatch/internal/config"
	"github.com/fynhq/windwatch/internal/model"
	"github.com/fynhq/windwatch/internal/secret"
	"github.com/fynhq/windwatch/internal/store"
)

func testConfig(dataDir string) config.Config {
	return config.Config{
		Addr:     "127.0.0.1:0",
		DataDir:  dataDir,
		LogLevel: slog.LevelError,
	}
}

func testLogger() *slog.Logger {
	return slog.New(slog.NewTextHandler(io.Discard, nil))
}

func TestRunServesAndShutsDown(t *testing.T) {
	dataDir := t.TempDir()
	reservation, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatalf("reserve address: %v", err)
	}
	addr := reservation.Addr().String()
	_ = reservation.Close()

	cfg := testConfig(dataDir)
	cfg.Addr = addr
	application, err := New(cfg, testLogger())
	if err != nil {
		t.Fatalf("New: %v", err)
	}

	ctx, cancel := context.WithCancel(context.Background())
	done := make(chan error, 1)
	go func() { done <- application.Run(ctx) }()

	client := &http.Client{Timeout: 500 * time.Millisecond}
	deadline := time.Now().Add(5 * time.Second)
	for {
		response, err := client.Get("http://" + addr + "/healthz")
		if err == nil {
			_ = response.Body.Close()
			if response.StatusCode == http.StatusOK {
				break
			}
		}
		if time.Now().After(deadline) {
			cancel()
			t.Fatalf("health endpoint did not become ready: %v", err)
		}
		time.Sleep(20 * time.Millisecond)
	}

	cancel()
	select {
	case err := <-done:
		if err != nil {
			t.Fatalf("Run: %v", err)
		}
	case <-time.After(5 * time.Second):
		t.Fatal("Run did not return after cancellation")
	}

	for _, name := range []string{"windwatch.db", "secret.key", "secret.state"} {
		if _, err := os.Stat(filepath.Join(dataDir, name)); err != nil {
			t.Fatalf("%s was not created: %v", name, err)
		}
	}
	info, err := os.Stat(filepath.Join(dataDir, "secret.key"))
	if err != nil {
		t.Fatalf("stat secret.key: %v", err)
	}
	if perm := info.Mode().Perm(); perm != 0o600 {
		t.Fatalf("secret.key mode = %o, want 600", perm)
	}
	key, err := os.ReadFile(filepath.Join(dataDir, "secret.key"))
	if err != nil {
		t.Fatalf("read secret.key: %v", err)
	}
	status, err := secret.ReadStorageMarker(filepath.Join(dataDir, "secret.state"), key)
	if err != nil || status != secret.StorageMarkerValid {
		t.Fatalf("secret.state status = %v err=%v, want valid", status, err)
	}
	markerInfo, err := os.Stat(filepath.Join(dataDir, "secret.state"))
	if err != nil {
		t.Fatalf("stat secret.state: %v", err)
	}
	if perm := markerInfo.Mode().Perm(); perm != 0o600 {
		t.Fatalf("secret.state mode = %o, want 600", perm)
	}
}

func TestRunReportsListenFailure(t *testing.T) {
	application, err := New(testConfig(t.TempDir()), testLogger())
	if err != nil {
		t.Fatalf("New: %v", err)
	}
	application.cfg.Addr = "127.0.0.1:-1"
	err = application.Run(context.Background())
	if err == nil || !strings.Contains(err.Error(), "listen") {
		t.Fatalf("Run error = %v, want listen failure", err)
	}
}

func TestRunBindsBeforeStartingBackgroundTasks(t *testing.T) {
	dataDir := t.TempDir()
	key, cipher := createAppTestKey(t, dataDir)
	if err := secret.WriteStorageMarker(filepath.Join(dataDir, "secret.state"), key); err != nil {
		t.Fatalf("WriteStorageMarker: %v", err)
	}
	st, _ := openAppTestStore(t, dataDir, cipher)
	var hits atomic.Int32
	receiver := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		hits.Add(1)
		w.WriteHeader(http.StatusNoContent)
	}))
	defer receiver.Close()
	now := time.Now().UTC()
	channel := model.NotificationChannel{
		Name: "Startup hook", Type: model.NotificationChannelWebhook, Enabled: true,
		WebhookURL: receiver.URL,
	}
	channelID, err := st.CreateNotificationChannel(t.Context(), channel, "", now)
	if err != nil {
		t.Fatalf("CreateNotificationChannel: %v", err)
	}
	channel.ID = channelID
	monitorID, err := st.CreateMonitor(t.Context(), model.Monitor{
		Name: "Example", Type: model.MonitorTypeHTTP,
		HTTP:     &model.HTTPConfig{URL: "https://example.com", Method: http.MethodGet, ExpectedStatus: "200-299"},
		Interval: time.Minute, Timeout: 10 * time.Second,
		FailThreshold: 1, RecoverThreshold: 1, Enabled: false, NotifyEnabled: true,
		NotificationChannelIDs: []int64{channelID},
	}, now)
	if err != nil {
		t.Fatalf("CreateMonitor: %v", err)
	}
	claimed, _, err := st.ClaimNotificationID(t.Context(), store.NotificationClaim{
		DedupeKey: "startup:pending", Kind: string(model.EventDown), MonitorID: monitorID,
		Channel: string(channel.Type), ChannelID: channel.ID, ChannelName: channel.Name,
		MonitorName: "Example", Target: channel.WebhookRetryTarget(), Payload: `{"event":"down"}`,
	}, now)
	if err != nil || !claimed {
		t.Fatalf("ClaimNotificationID claimed=%v err=%v", claimed, err)
	}
	logs, err := st.RecentNotifications(t.Context(), 10)
	if err != nil || len(logs) != 1 || logs[0].Kind != string(model.EventDown) || logs[0].MonitorID != monitorID {
		t.Fatalf("RecentNotifications=%+v err=%v", logs, err)
	}
	closeAppTestStore(t, st)

	reservation, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatalf("reserve address: %v", err)
	}
	defer reservation.Close()
	cfg := testConfig(dataDir)
	cfg.Addr = reservation.Addr().String()
	application, err := New(cfg, testLogger())
	if err != nil {
		t.Fatalf("New: %v", err)
	}
	if err := application.Run(context.Background()); err == nil {
		t.Fatal("Run accepted an occupied address")
	}
	time.Sleep(200 * time.Millisecond)
	if hits.Load() != 0 {
		t.Fatalf("background tasks sent %d notifications before listen failure", hits.Load())
	}
}

func TestNewWarnsWhenSecretKeyIsRecreated(t *testing.T) {
	dataDir := t.TempDir()
	st, err := store.Open(filepath.Join(dataDir, "windwatch.db"))
	if err != nil {
		t.Fatalf("store.Open: %v", err)
	}
	if err := st.Migrate(t.Context()); err != nil {
		t.Fatalf("Migrate: %v", err)
	}
	if _, err := st.CreateFirstAdmin(t.Context(), "admin", "hash", time.Now().UTC()); err != nil {
		t.Fatalf("CreateFirstAdmin: %v", err)
	}
	if err := st.Close(); err != nil {
		t.Fatalf("Close: %v", err)
	}

	var logs bytes.Buffer
	logger := slog.New(slog.NewTextHandler(&logs, nil))
	application, err := New(testConfig(dataDir), logger)
	if err != nil {
		t.Fatalf("New: %v", err)
	}
	defer func() { _ = application.store.Close() }()
	if !strings.Contains(logs.String(), "secret key was missing") {
		t.Fatalf("logs did not warn about recreated secret key: %s", logs.String())
	}
}

func TestNewRejectsUnusableDataDirectory(t *testing.T) {
	file := filepath.Join(t.TempDir(), "not-a-directory")
	if err := os.WriteFile(file, []byte("x"), 0o600); err != nil {
		t.Fatalf("write file: %v", err)
	}
	if _, err := New(testConfig(file), testLogger()); err == nil {
		t.Fatal("New accepted a file as the data directory")
	}
}

func createAppTestKey(t *testing.T, dataDir string) ([]byte, *secret.Cipher) {
	t.Helper()
	key, _, err := secret.LoadOrCreateKeyWithStatus(filepath.Join(dataDir, "secret.key"))
	if err != nil {
		t.Fatalf("LoadOrCreateKeyWithStatus: %v", err)
	}
	cipher, err := secret.NewCipher(key)
	if err != nil {
		t.Fatalf("NewCipher: %v", err)
	}
	return key, cipher
}

func openAppTestStore(t *testing.T, dataDir string, cipher *secret.Cipher) (*store.Store, string) {
	t.Helper()
	dbPath := filepath.Join(dataDir, "windwatch.db")
	st, err := store.Open(dbPath)
	if err != nil {
		t.Fatalf("store.Open: %v", err)
	}
	if err := st.Migrate(t.Context()); err != nil {
		_ = st.Close()
		t.Fatalf("Migrate: %v", err)
	}
	st.SetCipher(cipher)
	return st, dbPath
}

func execAppTestSQL(t *testing.T, dbPath, query string, args ...any) {
	t.Helper()
	db, err := sql.Open("sqlite", dbPath)
	if err != nil {
		t.Fatalf("open test database: %v", err)
	}
	defer func() { _ = db.Close() }()
	if _, err := db.ExecContext(t.Context(), query, args...); err != nil {
		t.Fatalf("exec test database: %v", err)
	}
}

func closeAppTestStore(t *testing.T, st *store.Store) {
	t.Helper()
	if err := st.Close(); err != nil {
		t.Fatalf("store.Close: %v", err)
	}
}

func TestNewFreshStartWritesSecretStorageMarker(t *testing.T) {
	dataDir := t.TempDir()
	var logs bytes.Buffer
	logger := slog.New(slog.NewTextHandler(&logs, nil))
	application, err := New(testConfig(dataDir), logger)
	if err != nil {
		t.Fatalf("New: %v", err)
	}
	defer func() { _ = application.store.Close() }()

	key, created, err := secret.LoadOrCreateKeyWithStatus(filepath.Join(dataDir, "secret.key"))
	if err != nil {
		t.Fatalf("LoadOrCreateKeyWithStatus: %v", err)
	}
	if created {
		t.Fatal("New did not create secret.key before returning")
	}
	status, err := secret.ReadStorageMarker(filepath.Join(dataDir, "secret.state"), key)
	if err != nil || status != secret.StorageMarkerValid {
		t.Fatalf("secret.state status = %v err=%v, want valid", status, err)
	}
	hasV3, err := application.store.HasV3Secrets(t.Context())
	if err != nil || hasV3 {
		t.Fatalf("HasV3Secrets = %v err=%v, want false for a fresh database", hasV3, err)
	}
	if strings.Contains(logs.String(), "migrated stored secrets") || strings.Contains(logs.String(), "must be re-entered") {
		t.Fatalf("fresh startup logged secret migration: %s", logs.String())
	}
}

func TestNewMigratesLegacySecretsToV3AndWritesMarker(t *testing.T) {
	dataDir := t.TempDir()
	key, cipher := createAppTestKey(t, dataDir)
	st, dbPath := openAppTestStore(t, dataDir, cipher)
	now := time.Now().UTC()
	proxyID, err := st.CreateProxy(t.Context(), model.Proxy{
		Name: "Legacy proxy", Type: model.ProxyHTTP, Address: "127.0.0.1:7890", Username: "user",
	}, "proxy-password", now)
	if err != nil {
		t.Fatalf("CreateProxy: %v", err)
	}
	channelID, err := st.CreateNotificationChannel(t.Context(), model.NotificationChannel{
		Name: "Legacy hook", Type: model.NotificationChannelWebhook, Enabled: true,
		WebhookURL: "https://example.com/legacy-hook",
	}, "webhook-secret", now)
	if err != nil {
		t.Fatalf("CreateNotificationChannel: %v", err)
	}
	pushID, err := st.CreateMonitorWithPushToken(t.Context(), model.Monitor{
		Name: "Legacy push", Type: model.MonitorTypePush,
		Interval: time.Minute, Timeout: 5 * time.Second,
		FailThreshold: 1, RecoverThreshold: 1, NotifyEnabled: true, Enabled: true,
	}, "push-token-plaintext", now)
	if err != nil {
		t.Fatalf("CreateMonitorWithPushToken: %v", err)
	}
	legacyProxy, err := cipher.EncryptLegacyV1("proxy-password")
	if err != nil {
		t.Fatalf("EncryptLegacyV1 proxy: %v", err)
	}
	legacyURL, err := cipher.EncryptLegacyV1("https://example.com/legacy-hook")
	if err != nil {
		t.Fatalf("EncryptLegacyV1 URL: %v", err)
	}
	legacySecret, err := cipher.EncryptLegacyV1("webhook-secret")
	if err != nil {
		t.Fatalf("EncryptLegacyV1 secret: %v", err)
	}
	legacyToken, err := cipher.EncryptLegacyV1("push-token-plaintext")
	if err != nil {
		t.Fatalf("EncryptLegacyV1 token: %v", err)
	}
	execAppTestSQL(t, dbPath, "UPDATE proxies SET password_enc = ? WHERE id = ?", legacyProxy, proxyID)
	execAppTestSQL(t, dbPath, "UPDATE notification_channels SET webhook_url = ?, secret_enc = ? WHERE id = ?", legacyURL, legacySecret, channelID)
	execAppTestSQL(t, dbPath, "UPDATE push_tokens SET token_enc = ? WHERE monitor_id = ?", legacyToken, pushID)
	hasV3, err := st.HasV3Secrets(t.Context())
	if err != nil || hasV3 {
		t.Fatalf("HasV3Secrets before migration = %v err=%v, want false", hasV3, err)
	}
	closeAppTestStore(t, st)
	if _, err := os.Stat(filepath.Join(dataDir, "secret.state")); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("secret.state unexpectedly exists before startup: %v", err)
	}

	var logs bytes.Buffer
	logger := slog.New(slog.NewTextHandler(&logs, nil))
	application, err := New(testConfig(dataDir), logger)
	if err != nil {
		t.Fatalf("New: %v", err)
	}
	defer func() { _ = application.store.Close() }()
	if !strings.Contains(logs.String(), "migrated stored secrets") || strings.Contains(logs.String(), "must be re-entered") {
		t.Fatalf("migration logs = %s", logs.String())
	}
	status, err := secret.ReadStorageMarker(filepath.Join(dataDir, "secret.state"), key)
	if err != nil || status != secret.StorageMarkerValid {
		t.Fatalf("secret.state status = %v err=%v, want valid", status, err)
	}
	proxy, password, err := application.store.ProxyConnection(t.Context(), proxyID)
	if err != nil || proxy.ID != proxyID || password != "proxy-password" {
		t.Fatalf("ProxyConnection=%+v password=%q err=%v", proxy, password, err)
	}
	storedProxy, err := application.store.ProxyByID(t.Context(), proxyID)
	if err != nil || !strings.HasPrefix(storedProxy.PasswordEnc, "v3:") || storedProxy.PasswordEnc == legacyProxy {
		t.Fatalf("migrated proxy password = %+v err=%v", storedProxy, err)
	}
	channel, err := application.store.NotificationChannelByID(t.Context(), channelID)
	if err != nil || channel.WebhookURL != "https://example.com/legacy-hook" {
		t.Fatalf("NotificationChannelByID=%+v err=%v", channel, err)
	}
	if !strings.HasPrefix(channel.SecretEnc, "v3:") || channel.SecretEnc == legacySecret {
		t.Fatalf("migrated channel secret = %+v", channel)
	}
	channelSecret, err := application.store.NotificationChannelSecret(channel)
	if err != nil || channelSecret != "webhook-secret" {
		t.Fatalf("NotificationChannelSecret=%q err=%v", channelSecret, err)
	}
	token, err := application.store.PushTokenByHash(t.Context(), secret.HashToken("push-token-plaintext"))
	if err != nil || token.MonitorID != pushID || !strings.HasPrefix(token.TokenEnc, "v3:") || token.TokenEnc == legacyToken {
		t.Fatalf("PushTokenByHash=%+v err=%v", token, err)
	}
	tokenPlain, err := application.store.PushTokenPlaintext(t.Context(), pushID)
	if err != nil || tokenPlain != "push-token-plaintext" {
		t.Fatalf("PushTokenPlaintext=%q err=%v", tokenPlain, err)
	}
}

func TestNewDoesNotMigrateLegacySecretsWhenMarkerExists(t *testing.T) {
	dataDir := t.TempDir()
	key, cipher := createAppTestKey(t, dataDir)
	if err := secret.WriteStorageMarker(filepath.Join(dataDir, "secret.state"), key); err != nil {
		t.Fatalf("WriteStorageMarker: %v", err)
	}
	st, dbPath := openAppTestStore(t, dataDir, cipher)
	now := time.Now().UTC()
	proxyID, err := st.CreateProxy(t.Context(), model.Proxy{
		Name: "Marker proxy", Type: model.ProxyHTTP, Address: "127.0.0.1:7890",
	}, "stored-password", now)
	if err != nil {
		t.Fatalf("CreateProxy: %v", err)
	}
	legacy, err := cipher.EncryptLegacyV1("stored-password")
	if err != nil {
		t.Fatalf("EncryptLegacyV1: %v", err)
	}
	execAppTestSQL(t, dbPath, "UPDATE proxies SET password_enc = ? WHERE id = ?", legacy, proxyID)
	closeAppTestStore(t, st)

	var logs bytes.Buffer
	logger := slog.New(slog.NewTextHandler(&logs, nil))
	application, err := New(testConfig(dataDir), logger)
	if err != nil {
		t.Fatalf("New: %v", err)
	}
	defer func() { _ = application.store.Close() }()
	stored, err := application.store.ProxyByID(t.Context(), proxyID)
	if err != nil || stored.PasswordEnc != legacy || !strings.HasPrefix(stored.PasswordEnc, "v1:") {
		t.Fatalf("legacy value was migrated despite marker: %+v err=%v", stored, err)
	}
	if _, _, err := application.store.ProxyConnection(t.Context(), proxyID); err == nil {
		t.Fatal("runtime accepted a legacy value in a marked v3 database")
	}
	if strings.Contains(logs.String(), "migrated stored secrets") {
		t.Fatalf("marked startup migrated legacy secrets: %s", logs.String())
	}
}

func TestNewRejectsV3SecretsWithoutMarker(t *testing.T) {
	dataDir := t.TempDir()
	_, cipher := createAppTestKey(t, dataDir)
	st, _ := openAppTestStore(t, dataDir, cipher)
	now := time.Now().UTC()
	if _, err := st.CreateProxy(t.Context(), model.Proxy{
		Name: "Sealed proxy", Type: model.ProxyHTTP, Address: "127.0.0.1:7890",
	}, "password", now); err != nil {
		t.Fatalf("CreateProxy: %v", err)
	}
	hasV3, err := st.HasV3Secrets(t.Context())
	if err != nil || !hasV3 {
		t.Fatalf("HasV3Secrets = %v err=%v, want true", hasV3, err)
	}
	closeAppTestStore(t, st)
	if _, err := New(testConfig(dataDir), testLogger()); err == nil || !strings.Contains(err.Error(), "marker is missing") {
		t.Fatalf("New error = %v, want missing marker error", err)
	}
	if _, err := os.Stat(filepath.Join(dataDir, "secret.state")); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("failed startup wrote secret.state: %v", err)
	}
}

func TestNewRewritesMismatchedMarkerWithoutMigratingLegacySecrets(t *testing.T) {
	dataDir := t.TempDir()
	key, cipher := createAppTestKey(t, dataDir)
	st, dbPath := openAppTestStore(t, dataDir, cipher)
	now := time.Now().UTC()
	proxyID, err := st.CreateProxy(t.Context(), model.Proxy{
		Name: "Mismatch proxy", Type: model.ProxyHTTP, Address: "127.0.0.1:7890",
	}, "password", now)
	if err != nil {
		t.Fatalf("CreateProxy: %v", err)
	}
	legacy, err := cipher.EncryptLegacyV1("password")
	if err != nil {
		t.Fatalf("EncryptLegacyV1: %v", err)
	}
	execAppTestSQL(t, dbPath, "UPDATE proxies SET password_enc = ? WHERE id = ?", legacy, proxyID)
	closeAppTestStore(t, st)
	otherKey := append([]byte(nil), key...)
	otherKey[0] ^= 0xff
	markerPath := filepath.Join(dataDir, "secret.state")
	if err := secret.WriteStorageMarker(markerPath, otherKey); err != nil {
		t.Fatalf("WriteStorageMarker: %v", err)
	}
	if status, err := secret.ReadStorageMarker(markerPath, key); err != nil || status != secret.StorageMarkerMismatch {
		t.Fatalf("setup marker status = %v err=%v, want mismatch", status, err)
	}
	var logs bytes.Buffer
	logger := slog.New(slog.NewTextHandler(&logs, nil))
	application, err := New(testConfig(dataDir), logger)
	if err != nil {
		t.Fatalf("New: %v", err)
	}
	defer func() { _ = application.store.Close() }()
	if !strings.Contains(logs.String(), "secret storage marker does not match") {
		t.Fatalf("mismatch warning missing from logs: %s", logs.String())
	}
	if strings.Contains(logs.String(), "migrated stored secrets") {
		t.Fatalf("mismatched startup migrated legacy secrets: %s", logs.String())
	}
	if status, err := secret.ReadStorageMarker(markerPath, key); err != nil || status != secret.StorageMarkerValid {
		t.Fatalf("rewritten marker status = %v err=%v, want valid", status, err)
	}
	if status, err := secret.ReadStorageMarker(markerPath, otherKey); err != nil || status != secret.StorageMarkerMismatch {
		t.Fatalf("old key marker status = %v err=%v, want mismatch", status, err)
	}
	stored, err := application.store.ProxyByID(t.Context(), proxyID)
	if err != nil || stored.PasswordEnc != legacy {
		t.Fatalf("legacy value changed on marker mismatch: %+v err=%v", stored, err)
	}
	if _, _, err := application.store.ProxyConnection(t.Context(), proxyID); err == nil {
		t.Fatal("runtime accepted a legacy value after marker mismatch startup")
	}
}

func TestNewWarnsForFailedLegacyRowsAndStillWritesMarker(t *testing.T) {
	dataDir := t.TempDir()
	key, cipher := createAppTestKey(t, dataDir)
	st, dbPath := openAppTestStore(t, dataDir, cipher)
	now := time.Now().UTC()
	goodID, err := st.CreateProxy(t.Context(), model.Proxy{
		Name: "Good legacy proxy", Type: model.ProxyHTTP, Address: "127.0.0.1:7890",
	}, "good-password", now)
	if err != nil {
		t.Fatalf("CreateProxy good: %v", err)
	}
	badID, err := st.CreateProxy(t.Context(), model.Proxy{
		Name: "Bad legacy proxy", Type: model.ProxyHTTP, Address: "127.0.0.1:7891",
	}, "bad-password", now)
	if err != nil {
		t.Fatalf("CreateProxy bad: %v", err)
	}
	goodLegacy, err := cipher.EncryptLegacyV1("good-password")
	if err != nil {
		t.Fatalf("EncryptLegacyV1 good: %v", err)
	}
	otherKey := append([]byte(nil), key...)
	otherKey[0] ^= 0xff
	otherCipher, err := secret.NewCipher(otherKey)
	if err != nil {
		t.Fatalf("NewCipher other: %v", err)
	}
	badLegacy, err := otherCipher.EncryptLegacyV1("bad-password")
	if err != nil {
		t.Fatalf("EncryptLegacyV1 bad: %v", err)
	}
	execAppTestSQL(t, dbPath, "UPDATE proxies SET password_enc = ? WHERE id = ?", goodLegacy, goodID)
	execAppTestSQL(t, dbPath, "UPDATE proxies SET password_enc = ? WHERE id = ?", badLegacy, badID)
	closeAppTestStore(t, st)

	var logs bytes.Buffer
	logger := slog.New(slog.NewTextHandler(&logs, nil))
	application, err := New(testConfig(dataDir), logger)
	if err != nil {
		t.Fatalf("New: %v", err)
	}
	defer func() { _ = application.store.Close() }()
	if !strings.Contains(logs.String(), "stored secret was not migrated and must be re-entered") {
		t.Fatalf("failed-row warning missing from logs: %s", logs.String())
	}
	if status, err := secret.ReadStorageMarker(filepath.Join(dataDir, "secret.state"), key); err != nil || status != secret.StorageMarkerValid {
		t.Fatalf("marker status = %v err=%v, want valid", status, err)
	}
	storedGood, err := application.store.ProxyByID(t.Context(), goodID)
	if err != nil || !strings.HasPrefix(storedGood.PasswordEnc, "v3:") || storedGood.PasswordEnc == goodLegacy {
		t.Fatalf("good row was not migrated: %+v err=%v", storedGood, err)
	}
	_, goodPassword, err := application.store.ProxyConnection(t.Context(), goodID)
	if err != nil || goodPassword != "good-password" {
		t.Fatalf("good ProxyConnection password=%q err=%v", goodPassword, err)
	}
	storedBad, err := application.store.ProxyByID(t.Context(), badID)
	if err != nil || storedBad.PasswordEnc != badLegacy || strings.HasPrefix(storedBad.PasswordEnc, "v3:") {
		t.Fatalf("bad row changed unexpectedly: %+v err=%v", storedBad, err)
	}
	if _, _, err := application.store.ProxyConnection(t.Context(), badID); err == nil {
		t.Fatal("runtime accepted the failed legacy row")
	}
}
