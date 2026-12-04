package checker

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"net/http/httptest"
	"sync"
	"sync/atomic"
	"testing"
	"time"
)

func TestDockerVersionFetchDoesNotSerializeConcurrentChecks(t *testing.T) {
	release := make(chan struct{})
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path == "/version" {
			<-release
			_ = json.NewEncoder(w).Encode(map[string]string{"ApiVersion": "1.45"})
			return
		}
		http.NotFound(w, r)
	}))
	defer server.Close()
	defer close(release)

	d := &dockerChecker{client: server.Client(), baseURL: server.URL}
	ctx1, cancel1 := context.WithTimeout(context.Background(), 500*time.Millisecond)
	defer cancel1()
	ctx2, cancel2 := context.WithTimeout(context.Background(), 100*time.Millisecond)
	defer cancel2()

	errs := make([]error, 2)
	var shortElapsed time.Duration
	var wg sync.WaitGroup
	wg.Add(2)
	start := time.Now()
	go func() {
		defer wg.Done()
		_, errs[0] = d.getAPIVersion(ctx1)
	}()
	go func() {
		defer wg.Done()
		_, errs[1] = d.getAPIVersion(ctx2)
		shortElapsed = time.Since(start)
	}()
	wg.Wait()

	if errs[0] == nil || errs[1] == nil {
		t.Fatalf("expected both version fetches to fail, got %v / %v", errs[0], errs[1])
	}
	if shortElapsed > 300*time.Millisecond {
		t.Fatalf("short-deadline check waited %s for the long version fetch; lock must not span the network call", shortElapsed)
	}
}

func TestDockerVersionCancellationIsNotCached(t *testing.T) {
	var calls atomic.Int32
	started := make(chan struct{})
	var startedOnce sync.Once
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != "/version" {
			http.NotFound(w, r)
			return
		}
		if calls.Add(1) == 1 {
			startedOnce.Do(func() { close(started) })
			<-r.Context().Done()
			return
		}
		_ = json.NewEncoder(w).Encode(map[string]string{"ApiVersion": "1.45"})
	}))
	defer server.Close()

	d := &dockerChecker{client: server.Client(), baseURL: server.URL}
	ctx, cancel := context.WithCancel(context.Background())
	go func() {
		<-started
		cancel()
	}()
	_, err := d.getAPIVersion(ctx)
	if !errors.Is(err, context.Canceled) {
		t.Fatalf("first getAPIVersion error = %v, want context canceled", err)
	}
	if d.versionErr != nil || !d.versionRetryAt.IsZero() {
		t.Fatalf("cancellation was cached: err=%v retry=%s", d.versionErr, d.versionRetryAt)
	}

	version, err := d.getAPIVersion(context.Background())
	if err != nil {
		t.Fatalf("second getAPIVersion: %v", err)
	}
	if version != "1.45" {
		t.Fatalf("version = %q, want 1.45", version)
	}
}
