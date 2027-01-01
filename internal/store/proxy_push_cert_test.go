package store

import (
	"context"
	"errors"
	"strings"
	"testing"
	"time"

	"github.com/fynhq/windwatch/internal/model"
	"github.com/fynhq/windwatch/internal/secret"
)

func TestProxyCRUD(t *testing.T) {
	ctx := context.Background()
	st := openTestStore(t)
	if err := st.Migrate(ctx); err != nil {
		t.Fatalf("Migrate: %v", err)
	}
	cipher := setTestCipher(t, st)
	now := time.Date(2026, 10, 24, 12, 0, 0, 0, time.UTC)
	const proxyPassword = "socks-secret"
	proxy := model.Proxy{
		Name:     "Clash",
		Type:     model.ProxyHTTP,
		Address:  "127.0.0.1:7890",
		Username: "user",
	}
	id, err := st.CreateProxy(ctx, proxy, proxyPassword, now)
	if err != nil {
		t.Fatalf("CreateProxy: %v", err)
	}
	stored, err := st.ProxyByID(ctx, id)
	if err != nil {
		t.Fatalf("ProxyByID: %v", err)
	}
	if stored.Name != "Clash" || stored.Username != "user" || stored.Address != "127.0.0.1:7890" {
		t.Fatalf("unexpected proxy: %+v", stored)
	}
	if stored.PasswordEnc == "" || stored.PasswordEnc == proxyPassword || !strings.HasPrefix(stored.PasswordEnc, "v3:") || !secret.IsCiphertext(stored.PasswordEnc) {
		t.Fatalf("stored proxy password is not v3 ciphertext: %q", stored.PasswordEnc)
	}
	if opened, err := cipher.Open(secret.StorageProxyPassword, id, stored.PasswordEnc); err != nil || opened != proxyPassword {
		t.Fatalf("Open proxy password = %q err=%v", opened, err)
	}
	if password, err := st.ProxyPassword(ctx, stored); err != nil || password != proxyPassword {
		t.Fatalf("ProxyPassword = %q err=%v", password, err)
	}
	connectionProxy, password, err := st.ProxyConnection(ctx, id)
	if err != nil || connectionProxy.ID != id || password != proxyPassword {
		t.Fatalf("ProxyConnection proxy=%+v password=%q err=%v", connectionProxy, password, err)
	}

	stored.Address = "127.0.0.1:7891"
	if err := st.UpdateProxy(ctx, stored, nil, now.Add(time.Minute)); err != nil {
		t.Fatalf("UpdateProxy preserving password: %v", err)
	}
	updated, err := st.ProxyByID(ctx, id)
	if err != nil || updated.Address != "127.0.0.1:7891" {
		t.Fatalf("updated proxy=%+v err=%v", updated, err)
	}
	if updated.PasswordEnc != stored.PasswordEnc {
		t.Fatalf("nil password update changed password_enc: %q -> %q", stored.PasswordEnc, updated.PasswordEnc)
	}
	if password, err := st.ProxyPassword(ctx, updated); err != nil || password != proxyPassword {
		t.Fatalf("ProxyPassword after preserve = %q err=%v", password, err)
	}

	rotatedPassword := "socks-rotated-secret"
	if err := st.UpdateProxy(ctx, updated, &rotatedPassword, now.Add(2*time.Minute)); err != nil {
		t.Fatalf("UpdateProxy rotating password: %v", err)
	}
	rotated, err := st.ProxyByID(ctx, id)
	if err != nil {
		t.Fatalf("ProxyByID after rotation: %v", err)
	}
	if rotated.PasswordEnc == updated.PasswordEnc || rotated.PasswordEnc == rotatedPassword || !strings.HasPrefix(rotated.PasswordEnc, "v3:") {
		t.Fatalf("rotated proxy password is not fresh v3 ciphertext: %q", rotated.PasswordEnc)
	}
	if opened, err := cipher.Open(secret.StorageProxyPassword, id, rotated.PasswordEnc); err != nil || opened != rotatedPassword {
		t.Fatalf("Open rotated proxy password = %q err=%v", opened, err)
	}
	if connectionProxy, password, err := st.ProxyConnection(ctx, id); err != nil || connectionProxy.ID != id || password != rotatedPassword {
		t.Fatalf("ProxyConnection after rotation proxy=%+v password=%q err=%v", connectionProxy, password, err)
	}

	emptyPassword := ""
	if err := st.UpdateProxy(ctx, rotated, &emptyPassword, now.Add(3*time.Minute)); err != nil {
		t.Fatalf("UpdateProxy clearing password: %v", err)
	}
	cleared, err := st.ProxyByID(ctx, id)
	if err != nil {
		t.Fatalf("ProxyByID after clear: %v", err)
	}
	if cleared.PasswordEnc != "" {
		t.Fatalf("cleared password_enc = %q, want empty", cleared.PasswordEnc)
	}
	if password, err := st.ProxyPassword(ctx, cleared); err != nil || password != "" {
		t.Fatalf("ProxyPassword after clear = %q err=%v", password, err)
	}
	if err := st.DeleteProxy(ctx, id); err != nil {
		t.Fatalf("DeleteProxy: %v", err)
	}
	if _, err := st.ProxyByID(ctx, id); !errors.Is(err, ErrNotFound) {
		t.Fatalf("deleted proxy error = %v", err)
	}
}

func TestProxyChangesInvalidateMonitorResults(t *testing.T) {
	st := newStoreTest(t)
	now := time.Date(2026, 11, 20, 12, 0, 0, 0, time.UTC)
	proxyID, err := st.CreateProxy(t.Context(), model.Proxy{
		Name: "egress", Type: model.ProxyHTTP, Address: "127.0.0.1:7890",
	}, "", now)
	if err != nil {
		t.Fatalf("CreateProxy: %v", err)
	}
	monitor := testHTTPMonitor("https://example.com")
	monitor.ProxyID = &proxyID
	id, err := st.CreateMonitor(t.Context(), monitor, now)
	if err != nil {
		t.Fatalf("CreateMonitor: %v", err)
	}
	before, err := st.MonitorConfigByID(t.Context(), id)
	if err != nil {
		t.Fatalf("MonitorConfigByID: %v", err)
	}
	stored, err := st.ProxyByID(t.Context(), proxyID)
	if err != nil {
		t.Fatalf("ProxyByID: %v", err)
	}
	stored.Address = "127.0.0.1:7891"
	if err := st.UpdateProxy(t.Context(), stored, nil, now.Add(time.Minute)); err != nil {
		t.Fatalf("UpdateProxy: %v", err)
	}
	updated, err := st.MonitorConfigByID(t.Context(), id)
	if err != nil {
		t.Fatalf("MonitorConfigByID after update: %v", err)
	}
	if updated.ConfigRevision != before.ConfigRevision+1 {
		t.Fatalf("revision after proxy update = %d, want %d", updated.ConfigRevision, before.ConfigRevision+1)
	}
	if err := st.DeleteProxy(t.Context(), proxyID); err != nil {
		t.Fatalf("DeleteProxy: %v", err)
	}
	deleted, err := st.MonitorConfigByID(t.Context(), id)
	if err != nil {
		t.Fatalf("MonitorConfigByID after delete: %v", err)
	}
	if deleted.ConfigRevision != updated.ConfigRevision+1 || deleted.ProxyID != nil {
		t.Fatalf("monitor after proxy delete = %+v", deleted)
	}
}

func TestPushHeartbeatNeverMovesBackward(t *testing.T) {
	st := newStoreTest(t)
	setTestCipher(t, st)
	now := time.Date(2026, 11, 20, 12, 0, 0, 0, time.UTC)
	const tokenValue = "push-monotonic-token"
	id, err := st.CreateMonitorWithPushToken(t.Context(), model.Monitor{
		Name: "Push monotonic", Type: model.MonitorTypePush,
		Interval: time.Minute, Timeout: 5 * time.Second,
		FailThreshold: 1, RecoverThreshold: 1, Enabled: true,
	}, tokenValue, now)
	if err != nil {
		t.Fatalf("CreateMonitorWithPushToken: %v", err)
	}
	tokenHash := secret.HashToken(tokenValue)
	newer := now.Add(2 * time.Minute)
	older := now.Add(time.Minute)
	if err := st.RecordHeartbeatByTokenHash(t.Context(), tokenHash, newer); err != nil {
		t.Fatalf("newer heartbeat: %v", err)
	}
	if err := st.RecordHeartbeatByTokenHash(t.Context(), tokenHash, older); err != nil {
		t.Fatalf("older heartbeat: %v", err)
	}
	if err := st.RecordHeartbeatByTokenHash(t.Context(), tokenHash, newer); err != nil {
		t.Fatalf("equal heartbeat: %v", err)
	}
	token, err := st.PushTokenByMonitorID(t.Context(), id)
	if err != nil {
		t.Fatalf("PushTokenByMonitorID: %v", err)
	}
	if !token.LastHeartbeat.Equal(newer) || token.TokenHash != tokenHash {
		t.Fatalf("stored token = %+v, want heartbeat %s hash %q", token, newer, tokenHash)
	}
	if plaintext, err := st.PushTokenPlaintext(t.Context(), id); err != nil || plaintext != tokenValue {
		t.Fatalf("PushTokenPlaintext = %q err=%v", plaintext, err)
	}
}

func TestPushHeartbeatRequiresCurrentTokenAndEnabledMonitor(t *testing.T) {
	st := newStoreTest(t)
	setTestCipher(t, st)
	now := time.Date(2026, 11, 20, 12, 0, 0, 0, time.UTC)
	const oldToken = "old-push-token"
	const newToken = "new-push-token"
	oldHash := secret.HashToken(oldToken)
	newHash := secret.HashToken(newToken)
	id, err := st.CreateMonitorWithPushToken(t.Context(), model.Monitor{
		Name: "Push auth", Type: model.MonitorTypePush,
		Interval: time.Minute, Timeout: 5 * time.Second,
		FailThreshold: 1, RecoverThreshold: 1, Enabled: true,
	}, oldToken, now)
	if err != nil {
		t.Fatalf("CreateMonitorWithPushToken: %v", err)
	}
	if err := st.ReplacePushToken(t.Context(), id, newToken, now.Add(time.Minute)); err != nil {
		t.Fatalf("ReplacePushToken: %v", err)
	}
	if err := st.RecordHeartbeatByTokenHash(t.Context(), oldHash, now.Add(2*time.Minute)); !errors.Is(err, ErrNotFound) {
		t.Fatalf("old token heartbeat error = %v, want ErrNotFound", err)
	}
	if err := st.RecordHeartbeatByTokenHash(t.Context(), newHash, now.Add(2*time.Minute)); err != nil {
		t.Fatalf("new token heartbeat: %v", err)
	}
	if err := st.SetMonitorEnabledWithReset(t.Context(), id, false, now.Add(3*time.Minute)); err != nil {
		t.Fatalf("SetMonitorEnabledWithReset: %v", err)
	}
	if err := st.RecordHeartbeatByTokenHash(t.Context(), newHash, now.Add(4*time.Minute)); !errors.Is(err, ErrNotFound) {
		t.Fatalf("paused monitor heartbeat error = %v, want ErrNotFound", err)
	}
	token, err := st.PushTokenByMonitorID(t.Context(), id)
	if err != nil {
		t.Fatalf("PushTokenByMonitorID: %v", err)
	}
	if !token.LastHeartbeat.Equal(now.Add(2*time.Minute)) || token.TokenHash != newHash {
		t.Fatalf("heartbeat after paused update = %s hash=%q, want %s %q", token.LastHeartbeat, token.TokenHash, now.Add(2*time.Minute), newHash)
	}
	if plaintext, err := st.PushTokenPlaintext(t.Context(), id); err != nil || plaintext != newToken {
		t.Fatalf("PushTokenPlaintext = %q err=%v", plaintext, err)
	}
}

func TestPushTokenAndHeartbeat(t *testing.T) {
	ctx := context.Background()
	st := openTestStore(t)
	if err := st.Migrate(ctx); err != nil {
		t.Fatalf("Migrate: %v", err)
	}
	setTestCipher(t, st)
	now := time.Date(2026, 10, 24, 12, 0, 0, 0, time.UTC)
	monitor := model.Monitor{
		Name:             "Backup",
		Type:             model.MonitorTypePush,
		Interval:         5 * time.Minute,
		Timeout:          time.Minute,
		FailThreshold:    2,
		RecoverThreshold: 1,
		Enabled:          true,
	}
	const tokenValue = "token-plain"
	if _, err := st.CreateMonitorWithPushToken(ctx, monitor, "", now); err == nil {
		t.Fatal("CreateMonitorWithPushToken accepted an empty token")
	}
	if _, err := st.CreateMonitorWithPushToken(ctx, testHTTPMonitor("https://example.com"), tokenValue, now); err == nil {
		t.Fatal("CreateMonitorWithPushToken accepted a non-push monitor")
	}
	id, err := st.CreateMonitorWithPushToken(ctx, monitor, tokenValue, now)
	if err != nil {
		t.Fatalf("CreateMonitorWithPushToken: %v", err)
	}
	tokenHash := secret.HashToken(tokenValue)
	token, err := st.PushTokenByHash(ctx, tokenHash)
	if err != nil || token.MonitorID != id || !token.LastHeartbeat.IsZero() || token.TokenHash != tokenHash {
		t.Fatalf("PushTokenByHash=%+v err=%v", token, err)
	}
	if plaintext, err := st.PushTokenPlaintext(ctx, id); err != nil || plaintext != tokenValue {
		t.Fatalf("PushTokenPlaintext = %q err=%v", plaintext, err)
	}
	heartbeatAt := now.Add(10 * time.Minute)
	if err := st.RecordHeartbeatByTokenHash(ctx, tokenHash, heartbeatAt); err != nil {
		t.Fatalf("RecordHeartbeat: %v", err)
	}
	token, err = st.PushTokenByMonitorID(ctx, id)
	if err != nil || !token.LastHeartbeat.Equal(heartbeatAt) {
		t.Fatalf("after heartbeat token=%+v err=%v", token, err)
	}
	if err := st.DeleteMonitor(ctx, id); err != nil {
		t.Fatalf("DeleteMonitor: %v", err)
	}
	if _, err := st.PushTokenByMonitorID(ctx, id); !errors.Is(err, ErrNotFound) {
		t.Fatalf("push token was not cascaded: %v", err)
	}
}

func TestReplacePushTokenResetsHeartbeatAndState(t *testing.T) {
	st := newStoreTest(t)
	setTestCipher(t, st)
	now := time.Date(2026, 10, 24, 12, 0, 0, 0, time.UTC)
	const oldToken = "old-reset-token"
	const newToken = "new-reset-token"
	oldHash := secret.HashToken(oldToken)
	newHash := secret.HashToken(newToken)
	id, err := st.CreateMonitorWithPushToken(t.Context(), model.Monitor{
		Name: "Push reset", Type: model.MonitorTypePush,
		Interval: 5 * time.Minute, Timeout: time.Minute,
		FailThreshold: 1, RecoverThreshold: 1, Enabled: true,
	}, oldToken, now)
	if err != nil {
		t.Fatalf("CreateMonitorWithPushToken: %v", err)
	}
	if err := st.RecordHeartbeatByTokenHash(t.Context(), oldHash, now.Add(time.Minute)); err != nil {
		t.Fatalf("RecordHeartbeat: %v", err)
	}
	downAt := now.Add(2 * time.Minute)
	if err := st.RecordCheck(t.Context(), model.Check{
		MonitorID: id, CheckedAt: downAt, Status: model.CheckDown,
		ErrorKind: model.ErrorKindNetwork, ErrorMessage: "down", MetaJSON: "{}",
	}, model.MonitorState{
		Status: model.StatusDown, StatusSince: downAt, LastCheck: downAt,
		LastError: "down", UpdatedAt: downAt,
	}, &model.Event{MonitorID: id, Type: model.EventDown, StartedAt: downAt, MetaJSON: "{}"}, false); err != nil {
		t.Fatalf("RecordCheck: %v", err)
	}

	replaceAt := now.Add(3 * time.Minute)
	if err := st.ReplacePushToken(t.Context(), id, newToken, replaceAt); err != nil {
		t.Fatalf("ReplacePushToken: %v", err)
	}
	token, err := st.PushTokenByMonitorID(t.Context(), id)
	if err != nil {
		t.Fatalf("PushTokenByMonitorID: %v", err)
	}
	if !token.LastHeartbeat.IsZero() || !token.CreatedAt.Equal(replaceAt) || token.TokenHash != newHash {
		t.Fatalf("token after rotation = %+v", token)
	}
	if plaintext, err := st.PushTokenPlaintext(t.Context(), id); err != nil || plaintext != newToken {
		t.Fatalf("PushTokenPlaintext = %q err=%v", plaintext, err)
	}
	monitor, err := st.MonitorByID(t.Context(), id)
	if err != nil {
		t.Fatalf("MonitorByID: %v", err)
	}
	if monitor.State.Status != model.StatusPending {
		t.Fatalf("status after rotation = %q, want pending", monitor.State.Status)
	}
	if _, open, err := st.OpenDownEventStart(t.Context(), id); err != nil {
		t.Fatalf("OpenDownEventStart: %v", err)
	} else if open {
		t.Fatal("token rotation left an open DOWN event")
	}
	if _, err := st.PushTokenByHash(t.Context(), oldHash); !errors.Is(err, ErrNotFound) {
		t.Fatalf("old token lookup error = %v, want ErrNotFound", err)
	}
	if _, err := st.PushTokenByHash(t.Context(), newHash); err != nil {
		t.Fatalf("new token lookup error = %v", err)
	}
}

func TestCertificateInfo(t *testing.T) {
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
	cert := model.CertificateInfo{
		Fingerprint: "fp",
		Subject:     "CN=example.com",
		Issuer:      "CN=Test CA",
		SANs:        []string{"example.com"},
		NotBefore:   now,
		NotAfter:    now.Add(90 * 24 * time.Hour),
	}
	if err := st.RecordCheck(ctx, model.Check{
		MonitorID:       id,
		CheckedAt:       now,
		Status:          model.CheckUp,
		Latency:         time.Millisecond,
		MetaJSON:        "{}",
		CertFingerprint: "fp",
		Certificate:     &cert,
	}, model.MonitorState{
		Status:      model.StatusUp,
		StatusSince: now,
		LastCheck:   now,
		UpdatedAt:   now,
	}, nil, false); err != nil {
		t.Fatalf("RecordCheck: %v", err)
	}
	latest, err := st.LatestCertificate(ctx, id)
	if err != nil || latest.Fingerprint != "fp" || latest.NotAfter.IsZero() {
		t.Fatalf("LatestCertificate=%+v err=%v", latest, err)
	}
	if _, err := st.db.ExecContext(ctx, `UPDATE cert_info SET sans_json = 'not-json' WHERE fingerprint = 'fp'`); err != nil {
		t.Fatalf("corrupt certificate SANs: %v", err)
	}
	if _, err := st.LatestCertificate(ctx, id); err == nil {
		t.Fatal("LatestCertificate accepted corrupt SAN data")
	}
}
