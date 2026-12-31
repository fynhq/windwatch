package store

import (
	"context"
	"errors"
	"testing"
	"time"

	"github.com/fynhq/windwatch/internal/model"
)

func TestProxyCRUD(t *testing.T) {
	ctx := context.Background()
	st := openTestStore(t)
	if err := st.Migrate(ctx); err != nil {
		t.Fatalf("Migrate: %v", err)
	}
	now := time.Date(2026, 10, 24, 12, 0, 0, 0, time.UTC)
	proxy := model.Proxy{
		Name:        "Clash",
		Type:        model.ProxyHTTP,
		Address:     "127.0.0.1:7890",
		Username:    "user",
		PasswordEnc: "encrypted",
	}
	id, err := st.CreateProxy(ctx, proxy, now)
	if err != nil {
		t.Fatalf("CreateProxy: %v", err)
	}
	stored, err := st.ProxyByID(ctx, id)
	if err != nil {
		t.Fatalf("ProxyByID: %v", err)
	}
	if stored.Name != "Clash" || stored.PasswordEnc != "encrypted" {
		t.Fatalf("unexpected proxy: %+v", stored)
	}
	stored.Address = "127.0.0.1:7891"
	if err := st.UpdateProxy(ctx, stored, now.Add(time.Minute)); err != nil {
		t.Fatalf("UpdateProxy: %v", err)
	}
	updated, err := st.ProxyByID(ctx, id)
	if err != nil || updated.Address != "127.0.0.1:7891" {
		t.Fatalf("updated proxy=%+v err=%v", updated, err)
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
	}, now)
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
	if err := st.UpdateProxy(t.Context(), stored, now.Add(time.Minute)); err != nil {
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
	now := time.Date(2026, 11, 20, 12, 0, 0, 0, time.UTC)
	id, err := st.CreateMonitorWithPushToken(t.Context(), model.Monitor{
		Name: "Push monotonic", Type: model.MonitorTypePush,
		Interval: time.Minute, Timeout: 5 * time.Second,
		FailThreshold: 1, RecoverThreshold: 1, Enabled: true,
	}, now, "hash", "enc")
	if err != nil {
		t.Fatalf("CreateMonitorWithPushToken: %v", err)
	}
	newer := now.Add(2 * time.Minute)
	older := now.Add(time.Minute)
	if err := st.RecordHeartbeatByTokenHash(t.Context(), "hash", newer); err != nil {
		t.Fatalf("newer heartbeat: %v", err)
	}
	if err := st.RecordHeartbeatByTokenHash(t.Context(), "hash", older); err != nil {
		t.Fatalf("older heartbeat: %v", err)
	}
	if err := st.RecordHeartbeatByTokenHash(t.Context(), "hash", newer); err != nil {
		t.Fatalf("equal heartbeat: %v", err)
	}
	token, err := st.PushTokenByMonitorID(t.Context(), id)
	if err != nil {
		t.Fatalf("PushTokenByMonitorID: %v", err)
	}
	if !token.LastHeartbeat.Equal(newer) {
		t.Fatalf("stored heartbeat = %s, want %s", token.LastHeartbeat, newer)
	}
}

func TestPushHeartbeatRequiresCurrentTokenAndEnabledMonitor(t *testing.T) {
	st := newStoreTest(t)
	now := time.Date(2026, 11, 20, 12, 0, 0, 0, time.UTC)
	id, err := st.CreateMonitorWithPushToken(t.Context(), model.Monitor{
		Name: "Push auth", Type: model.MonitorTypePush,
		Interval: time.Minute, Timeout: 5 * time.Second,
		FailThreshold: 1, RecoverThreshold: 1, Enabled: true,
	}, now, "old-hash", "old-enc")
	if err != nil {
		t.Fatalf("CreateMonitorWithPushToken: %v", err)
	}
	if err := st.ReplacePushToken(t.Context(), id, "new-hash", "new-enc", now.Add(time.Minute)); err != nil {
		t.Fatalf("ReplacePushToken: %v", err)
	}
	if err := st.RecordHeartbeatByTokenHash(t.Context(), "old-hash", now.Add(2*time.Minute)); !errors.Is(err, ErrNotFound) {
		t.Fatalf("old token heartbeat error = %v, want ErrNotFound", err)
	}
	if err := st.RecordHeartbeatByTokenHash(t.Context(), "new-hash", now.Add(2*time.Minute)); err != nil {
		t.Fatalf("new token heartbeat: %v", err)
	}
	if err := st.SetMonitorEnabledWithReset(t.Context(), id, false, now.Add(3*time.Minute)); err != nil {
		t.Fatalf("SetMonitorEnabledWithReset: %v", err)
	}
	if err := st.RecordHeartbeatByTokenHash(t.Context(), "new-hash", now.Add(4*time.Minute)); !errors.Is(err, ErrNotFound) {
		t.Fatalf("paused monitor heartbeat error = %v, want ErrNotFound", err)
	}
	token, err := st.PushTokenByMonitorID(t.Context(), id)
	if err != nil {
		t.Fatalf("PushTokenByMonitorID: %v", err)
	}
	if !token.LastHeartbeat.Equal(now.Add(2 * time.Minute)) {
		t.Fatalf("heartbeat after paused update = %s, want %s", token.LastHeartbeat, now.Add(2*time.Minute))
	}
}

func TestPushTokenAndHeartbeat(t *testing.T) {
	ctx := context.Background()
	st := openTestStore(t)
	if err := st.Migrate(ctx); err != nil {
		t.Fatalf("Migrate: %v", err)
	}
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
	id, err := st.CreateMonitorWithPushToken(ctx, monitor, now, "token-hash", "token-enc")
	if err != nil {
		t.Fatalf("CreateMonitorWithPushToken: %v", err)
	}
	token, err := st.PushTokenByHash(ctx, "token-hash")
	if err != nil || token.MonitorID != id || !token.LastHeartbeat.IsZero() {
		t.Fatalf("PushTokenByHash=%+v err=%v", token, err)
	}
	heartbeatAt := now.Add(10 * time.Minute)
	if err := st.RecordHeartbeatByTokenHash(ctx, "token-hash", heartbeatAt); err != nil {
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
	now := time.Date(2026, 10, 24, 12, 0, 0, 0, time.UTC)
	id, err := st.CreateMonitorWithPushToken(t.Context(), model.Monitor{
		Name: "Push reset", Type: model.MonitorTypePush,
		Interval: 5 * time.Minute, Timeout: time.Minute,
		FailThreshold: 1, RecoverThreshold: 1, Enabled: true,
	}, now, "old-hash", "old-enc")
	if err != nil {
		t.Fatalf("CreateMonitorWithPushToken: %v", err)
	}
	if err := st.RecordHeartbeatByTokenHash(t.Context(), "old-hash", now.Add(time.Minute)); err != nil {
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
	if err := st.ReplacePushToken(t.Context(), id, "new-hash", "new-enc", replaceAt); err != nil {
		t.Fatalf("ReplacePushToken: %v", err)
	}
	token, err := st.PushTokenByMonitorID(t.Context(), id)
	if err != nil {
		t.Fatalf("PushTokenByMonitorID: %v", err)
	}
	if !token.LastHeartbeat.IsZero() || !token.CreatedAt.Equal(replaceAt) || token.TokenHash != "new-hash" {
		t.Fatalf("token after rotation = %+v", token)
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
	if _, err := st.PushTokenByHash(t.Context(), "old-hash"); !errors.Is(err, ErrNotFound) {
		t.Fatalf("old token lookup error = %v, want ErrNotFound", err)
	}
	if _, err := st.PushTokenByHash(t.Context(), "new-hash"); err != nil {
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
