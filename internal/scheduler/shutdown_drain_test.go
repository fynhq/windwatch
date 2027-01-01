package scheduler

import (
	"context"
	"errors"
	"io"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/fynhq/windwatch/internal/checker"
	"github.com/fynhq/windwatch/internal/i18n"
	"github.com/fynhq/windwatch/internal/model"
	"github.com/fynhq/windwatch/internal/notify"
	outboundproxy "github.com/fynhq/windwatch/internal/proxy"
	"github.com/fynhq/windwatch/internal/secret"
	"github.com/fynhq/windwatch/internal/store"
)

func TestProxyLookupCancellationIsNotRecorded(t *testing.T) {
	st, err := store.Open(filepath.Join(t.TempDir(), "proxy-cancel.db"))
	if err != nil {
		t.Fatalf("store.Open: %v", err)
	}
	t.Cleanup(func() { _ = st.Close() })
	if err := st.Migrate(t.Context()); err != nil {
		t.Fatalf("Migrate: %v", err)
	}
	now := time.Now().UTC()
	proxyID, err := st.CreateProxy(t.Context(), model.Proxy{
		Name: "Cancel proxy", Type: model.ProxyHTTP, Address: "127.0.0.1:7890",
	}, "", now)
	if err != nil {
		t.Fatalf("CreateProxy: %v", err)
	}
	monitorID, err := st.CreateMonitor(t.Context(), model.Monitor{
		Name: "Proxied", Type: model.MonitorTypeHTTP,
		HTTP:     &model.HTTPConfig{URL: "https://example.com", Method: "GET", ExpectedStatus: "200-299"},
		Interval: time.Minute, Timeout: 10 * time.Second,
		FailThreshold: 1, RecoverThreshold: 1, Enabled: true, ProxyID: &proxyID,
	}, now)
	if err != nil {
		t.Fatalf("CreateMonitor: %v", err)
	}
	logger := slog.New(slog.NewTextHandler(io.Discard, nil))
	s := NewWithDependencies(st, checker.NewRegistry(), nil, logger)
	started := make(chan struct{})
	s.loadProxy = func(ctx context.Context, _ int64) (*outboundproxy.Config, error) {
		close(started)
		<-ctx.Done()
		return nil, ctx.Err()
	}

	ctx, cancel := context.WithCancel(context.Background())
	done := make(chan struct{})
	go func() {
		s.executeReserved(ctx, monitorID, 0)
		close(done)
	}()
	<-started
	cancel()
	<-done

	select {
	case job := <-s.results:
		t.Fatalf("cancelled proxy lookup queued outcome: %+v", job)
	default:
	}

	s.loadProxy = func(context.Context, int64) (*outboundproxy.Config, error) {
		return nil, errors.New("proxy configuration is invalid")
	}
	s.executeReserved(context.Background(), monitorID, 0)
	select {
	case job := <-s.results:
		if job.result.Success || job.result.ErrorKind != model.ErrorKindProxy {
			t.Fatalf("real proxy lookup error outcome = %+v", job.result)
		}
	default:
		t.Fatal("real proxy lookup error was not queued")
	}
}

func TestNotifierDispatchesOutboxWrittenAfterSchedulerStop(t *testing.T) {
	received := make(chan string, 4)
	receiver := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		body, _ := io.ReadAll(r.Body)
		received <- string(body)
		w.WriteHeader(http.StatusOK)
	}))
	defer receiver.Close()
	target := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.WriteHeader(http.StatusInternalServerError)
	}))
	defer target.Close()

	st, err := store.Open(filepath.Join(t.TempDir(), "drain.db"))
	if err != nil {
		t.Fatalf("store.Open: %v", err)
	}
	t.Cleanup(func() { _ = st.Close() })
	if err := st.Migrate(t.Context()); err != nil {
		t.Fatalf("Migrate: %v", err)
	}
	now := time.Now().UTC()
	key := make([]byte, 32)
	for i := range key {
		key[i] = byte(i)
	}
	cipher, err := secret.NewCipher(key)
	if err != nil {
		t.Fatalf("NewCipher: %v", err)
	}
	st.SetCipher(cipher)
	channelID, err := st.CreateNotificationChannel(t.Context(), model.NotificationChannel{
		Name: "hook", Type: model.NotificationChannelWebhook, Language: "en", Enabled: true,
		WebhookURL: receiver.URL, WebhookFormat: model.WebhookFormatGeneric,
	}, "", now)
	if err != nil {
		t.Fatalf("CreateNotificationChannel: %v", err)
	}
	id, err := st.CreateMonitor(t.Context(), model.Monitor{
		Name: "drain", Type: model.MonitorTypeHTTP,
		HTTP:     &model.HTTPConfig{URL: target.URL, Method: "GET", ExpectedStatus: "200-299"},
		Interval: 20 * time.Second, Timeout: 10 * time.Second,
		FailThreshold: 1, RecoverThreshold: 1, Enabled: true, NotifyEnabled: true,
		NotificationChannelIDs: []int64{channelID},
	}, now)
	if err != nil {
		t.Fatalf("CreateMonitor: %v", err)
	}

	catalogs, err := i18n.Load()
	if err != nil {
		t.Fatalf("i18n.Load: %v", err)
	}
	logger := slog.New(slog.NewTextHandler(io.Discard, nil))
	notifier := notify.New(st, catalogs, logger)
	s := NewWithDependencies(st, checker.NewRegistry(), notifier, logger)

	schedulerCtx, cancelScheduler := context.WithCancel(context.Background())
	notifyCtx, cancelNotify := context.WithCancel(context.Background())
	notifier.Start(notifyCtx)
	if err := s.Start(schedulerCtx); err != nil {
		cancelScheduler()
		cancelNotify()
		notifier.Wait()
		t.Fatalf("Start: %v", err)
	}

	if err := s.CheckNow(id); err != nil {
		t.Fatalf("CheckNow: %v", err)
	}
	select {
	case payload := <-received:
		if !strings.Contains(payload, "drain") {
			t.Fatalf("first notification payload = %s", payload)
		}
	case <-time.After(20 * time.Second):
		cancelScheduler()
		s.Wait()
		cancelNotify()
		notifier.Wait()
		t.Fatal("first DOWN notification was not dispatched")
	}

	cancelScheduler()
	s.Wait()

	logs, err := st.RecentNotifications(t.Context(), 10)
	if err != nil {
		t.Fatalf("RecentNotifications: %v", err)
	}
	if len(logs) != 1 || logs[0].Kind != string(model.EventDown) || logs[0].MonitorID != id {
		t.Fatalf("notification log = %+v, want one down entry for monitor %d", logs, id)
	}

	second := model.Notification{
		Key: "down:drain-second", Kind: model.EventDown, MonitorID: id, MonitorName: "drain",
		MonitorTarget: target.URL, MonitorType: model.MonitorTypeHTTP,
		Status: model.StatusDown, Message: "second-intent", OccurredAt: time.Now().UTC(),
	}
	if err := st.EnqueueNotificationOutbox(context.Background(), second, time.Now().UTC()); err != nil {
		t.Fatalf("EnqueueNotificationOutbox: %v", err)
	}
	notifier.Wake()
	select {
	case payload := <-received:
		if !strings.Contains(payload, "second-intent") {
			t.Fatalf("drain notification payload = %s", payload)
		}
	case <-time.After(10 * time.Second):
		cancelNotify()
		notifier.Wait()
		t.Fatal("outbox intent written after scheduler stop was not dispatched before notifier stop")
	}

	cancelNotify()
	notifier.Wait()
}
