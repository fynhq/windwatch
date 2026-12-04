package app

import (
	"bytes"
	"context"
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

	"github.com/fynhq/windwatch/internal/config"
	"github.com/fynhq/windwatch/internal/model"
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

	for _, name := range []string{"windwatch.db", "secret.key"} {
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
	st, err := store.Open(filepath.Join(dataDir, "windwatch.db"))
	if err != nil {
		t.Fatalf("store.Open: %v", err)
	}
	if err := st.Migrate(t.Context()); err != nil {
		t.Fatalf("Migrate: %v", err)
	}
	var hits atomic.Int32
	receiver := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		hits.Add(1)
		w.WriteHeader(http.StatusNoContent)
	}))
	defer receiver.Close()
	channel := model.NotificationChannel{
		Name: "Startup hook", Type: model.NotificationChannelWebhook, Enabled: true,
		WebhookURL: receiver.URL,
	}
	channelID, err := st.CreateNotificationChannel(t.Context(), channel, time.Now().UTC())
	if err != nil {
		t.Fatalf("CreateNotificationChannel: %v", err)
	}
	channel.ID = channelID
	if claimed, _, err := st.ClaimNotificationID(
		t.Context(), "startup:pending", string(channel.Type), channel.ID, channel.Name,
		channel.WebhookRetryTarget(), `{"event":"down"}`, "Example", time.Now().UTC(),
	); err != nil || !claimed {
		t.Fatalf("ClaimNotificationID claimed=%v err=%v", claimed, err)
	}
	if err := st.Close(); err != nil {
		t.Fatalf("Close: %v", err)
	}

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
