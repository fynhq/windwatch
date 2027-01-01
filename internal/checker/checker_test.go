package checker

import (
	"context"
	"net"
	"net/http"
	"net/http/httptest"
	"strconv"
	"strings"
	"sync"
	"testing"
	"testing/iotest"
	"time"

	"github.com/fynhq/windwatch/internal/model"
	outboundproxy "github.com/fynhq/windwatch/internal/proxy"
)

func monitorWithHTTP(url string, configure func(*model.HTTPConfig)) model.Monitor {
	cfg := &model.HTTPConfig{
		URL:             url,
		Method:          http.MethodGet,
		ExpectedStatus:  "200-299",
		FollowRedirects: true,
	}
	if configure != nil {
		configure(cfg)
	}
	return model.Monitor{
		Name:             "HTTP monitor",
		Type:             model.MonitorTypeHTTP,
		HTTP:             cfg,
		Interval:         60 * time.Second,
		Timeout:          10 * time.Second,
		FailThreshold:    2,
		RecoverThreshold: 1,
		Enabled:          true,
		NotifyEnabled:    true,
	}
}

func TestHTTPCheckerSuccessAndStatus(t *testing.T) {
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path == "/missing" {
			w.WriteHeader(http.StatusInternalServerError)
			return
		}
		w.WriteHeader(http.StatusOK)
		_, _ = w.Write([]byte("WindWatch is here"))
	}))
	defer server.Close()

	registry := NewRegistry()
	ctx, cancel := context.WithTimeout(context.Background(), 3*time.Second)
	defer cancel()

	result := registry.CheckWithProxy(ctx, monitorWithHTTP(server.URL, nil), nil)
	if !result.Success || result.HTTPStatus != http.StatusOK {
		t.Fatalf("unexpected success result: %+v", result)
	}
	if result.MetaJSON == "" || !strings.Contains(result.MetaJSON, "final_url") {
		t.Fatalf("missing meta: %q", result.MetaJSON)
	}

	result = registry.CheckWithProxy(ctx, monitorWithHTTP(server.URL+"/missing", nil), nil)
	if result.Success || result.ErrorKind != model.ErrorKindInvalidStatus || result.HTTPStatus != http.StatusInternalServerError {
		t.Fatalf("unexpected status result: %+v", result)
	}
}

func TestHTTPCheckerKeyword(t *testing.T) {
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		_, _ = w.Write([]byte("hello world"))
	}))
	defer server.Close()
	registry := NewRegistry()
	ctx, cancel := context.WithTimeout(context.Background(), 3*time.Second)
	defer cancel()

	result := registry.CheckWithProxy(ctx, monitorWithHTTP(server.URL, func(cfg *model.HTTPConfig) {
		cfg.Keyword = "hello"
	}), nil)
	if !result.Success {
		t.Fatalf("keyword match result=%+v", result)
	}

	result = registry.CheckWithProxy(ctx, monitorWithHTTP(server.URL, func(cfg *model.HTTPConfig) {
		cfg.Keyword = "missing"
	}), nil)
	if result.Success || result.ErrorKind != model.ErrorKindKeywordMissing {
		t.Fatalf("keyword mismatch result=%+v", result)
	}
}

func TestHTTPCheckerRedirectPolicy(t *testing.T) {
	target := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		w.WriteHeader(http.StatusNoContent)
	}))
	defer target.Close()
	redirect := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		http.Redirect(w, r, target.URL, http.StatusFound)
	}))
	defer redirect.Close()

	registry := NewRegistry()
	ctx, cancel := context.WithTimeout(context.Background(), 3*time.Second)
	defer cancel()

	result := registry.CheckWithProxy(ctx, monitorWithHTTP(redirect.URL, nil), nil)
	if !result.Success {
		t.Fatalf("follow redirect result=%+v", result)
	}

	result = registry.CheckWithProxy(ctx, monitorWithHTTP(redirect.URL, func(cfg *model.HTTPConfig) {
		cfg.FollowRedirects = false
	}), nil)
	if result.Success || result.ErrorKind != model.ErrorKindInvalidStatus {
		t.Fatalf("no-follow result=%+v", result)
	}
}

func TestHTTPCheckerRedirectLimit(t *testing.T) {
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		remaining, err := strconv.Atoi(strings.TrimPrefix(r.URL.Path, "/"))
		if err != nil {
			http.Error(w, "bad path", http.StatusBadRequest)
			return
		}
		if remaining > 0 {
			http.Redirect(w, r, "/"+strconv.Itoa(remaining-1), http.StatusFound)
			return
		}
		w.WriteHeader(http.StatusNoContent)
	}))
	defer server.Close()

	registry := NewRegistry()
	ctx, cancel := context.WithTimeout(context.Background(), 3*time.Second)
	defer cancel()

	result := registry.CheckWithProxy(ctx, monitorWithHTTP(server.URL+"/5", nil), nil)
	if !result.Success {
		t.Fatalf("five redirects result=%+v", result)
	}

	result = registry.CheckWithProxy(ctx, monitorWithHTTP(server.URL+"/6", nil), nil)
	if result.Success || result.ErrorKind != model.ErrorKindNetwork {
		t.Fatalf("six redirects result=%+v", result)
	}
}

func TestHTTPCheckerTimeoutAndTLS(t *testing.T) {
	slow := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		time.Sleep(300 * time.Millisecond)
		w.WriteHeader(http.StatusOK)
	}))
	defer slow.Close()

	registry := NewRegistry()
	timeoutCtx, cancel := context.WithTimeout(context.Background(), 40*time.Millisecond)
	defer cancel()
	result := registry.CheckWithProxy(timeoutCtx, monitorWithHTTP(slow.URL, nil), nil)
	if result.Success || result.ErrorKind != model.ErrorKindTimeout {
		t.Fatalf("unexpected timeout result: %+v", result)
	}

	tlsServer := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		w.WriteHeader(http.StatusOK)
	}))
	defer tlsServer.Close()
	tlsCtx, cancelTLS := context.WithTimeout(context.Background(), 3*time.Second)
	defer cancelTLS()
	result = registry.CheckWithProxy(tlsCtx, monitorWithHTTP(tlsServer.URL, nil), nil)
	if result.Success || result.ErrorKind != model.ErrorKindTLS {
		t.Fatalf("unexpected TLS result: %+v", result)
	}

	result = registry.CheckWithProxy(tlsCtx, monitorWithHTTP(tlsServer.URL, func(cfg *model.HTTPConfig) {
		cfg.TLSSkipVerify = true
	}), nil)
	if !result.Success || result.Certificate == nil || result.Certificate.NotAfter.IsZero() {
		t.Fatalf("expected certificate capture with skip verify: %+v", result)
	}
}

func TestHTTPCheckerHead(t *testing.T) {
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Method != http.MethodHead {
			t.Errorf("method = %s, want HEAD", r.Method)
		}
		w.WriteHeader(http.StatusNoContent)
	}))
	defer server.Close()

	registry := NewRegistry()
	ctx, cancel := context.WithTimeout(context.Background(), 3*time.Second)
	defer cancel()
	result := registry.CheckWithProxy(ctx, monitorWithHTTP(server.URL, func(cfg *model.HTTPConfig) {
		cfg.Method = http.MethodHead
	}), nil)
	if !result.Success {
		t.Fatalf("HEAD result=%+v", result)
	}
}

func TestHTTPTransportCacheKey(t *testing.T) {
	checker := newHTTPChecker()
	monitor := monitorWithHTTP("https://example.com", nil)
	first, err := checker.transportFor(monitor, nil)
	if err != nil {
		t.Fatalf("transportFor direct: %v", err)
	}
	second, err := checker.transportFor(monitor, nil)
	if err != nil {
		t.Fatalf("transportFor direct again: %v", err)
	}
	if first != second {
		t.Fatal("same configuration should reuse the cached transport")
	}

	skip := monitorWithHTTP("https://example.com", func(cfg *model.HTTPConfig) {
		cfg.TLSSkipVerify = true
	})
	third, err := checker.transportFor(skip, nil)
	if err != nil {
		t.Fatalf("transportFor skip verify: %v", err)
	}
	if third == first {
		t.Fatal("skip-verify and verified checks must not share a transport")
	}

	proxied, err := checker.transportFor(monitor, &outboundproxy.Config{
		Type: model.ProxyHTTP, Address: "127.0.0.1:1",
	})
	if err != nil {
		t.Fatalf("transportFor proxy: %v", err)
	}
	if proxied == first {
		t.Fatal("proxied and direct checks must not share a transport")
	}
}

func TestHTTPConnectionReuse(t *testing.T) {
	var mu sync.Mutex
	newConnections := 0
	server := httptest.NewUnstartedServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		_, _ = w.Write([]byte("ok"))
	}))
	server.Config.ConnState = func(_ net.Conn, state http.ConnState) {
		if state == http.StateNew {
			mu.Lock()
			newConnections++
			mu.Unlock()
		}
	}
	server.Start()
	defer server.Close()

	registry := NewRegistry()
	monitor := monitorWithHTTP(server.URL, nil)
	for i := 0; i < 2; i++ {
		ctx, cancel := context.WithTimeout(context.Background(), 3*time.Second)
		result := registry.CheckWithProxy(ctx, monitor, nil)
		cancel()
		if !result.Success {
			t.Fatalf("check %d result=%+v", i, result)
		}
	}

	mu.Lock()
	count := newConnections
	mu.Unlock()
	if count > 1 {
		t.Fatalf("new connections = %d, want at most 1 with transport reuse", count)
	}
}

func TestTCPChecker(t *testing.T) {
	registry := NewRegistry()
	listener, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatalf("Listen: %v", err)
	}
	port := listener.Addr().(*net.TCPAddr).Port
	monitor := model.Monitor{
		Name:             "TCP monitor",
		Type:             model.MonitorTypeTCP,
		TCP:              &model.TCPConfig{Host: "127.0.0.1", Port: port},
		Interval:         60 * time.Second,
		Timeout:          10 * time.Second,
		FailThreshold:    2,
		RecoverThreshold: 1,
	}
	ctx, cancel := context.WithTimeout(context.Background(), 3*time.Second)
	defer cancel()

	result := registry.CheckWithProxy(ctx, monitor, nil)
	if !result.Success {
		t.Fatalf("TCP check failed: %+v", result)
	}
	listener.Close()

	deadline := time.Now().Add(time.Second)
	for {
		result = registry.CheckWithProxy(ctx, monitor, nil)
		if !result.Success {
			break
		}
		if time.Now().After(deadline) {
			t.Fatalf("closed port still accepted connections: %+v", result)
		}
		time.Sleep(10 * time.Millisecond)
	}
}

func TestRegistryRejectsInvalidConfig(t *testing.T) {
	registry := NewRegistry()
	monitor := monitorWithHTTP("ftp://example.com", nil)
	result := registry.CheckWithProxy(context.Background(), monitor, nil)
	if result.Success || result.ErrorKind != model.ErrorKindInvalidConfig {
		t.Fatalf("unexpected invalid config result: %+v", result)
	}
}

func TestTCPAddressUsesPort(t *testing.T) {
	monitor := model.Monitor{
		Name:     "IPv6",
		Type:     model.MonitorTypeTCP,
		TCP:      &model.TCPConfig{Host: "::1", Port: 8080},
		Interval: 60 * time.Second,
		Timeout:  10 * time.Second,
	}
	if got := monitor.Target(); got != net.JoinHostPort("::1", strconv.Itoa(8080)) {
		t.Fatalf("Target() = %q", got)
	}
}

func TestBodyContainsKeywordAcrossChunks(t *testing.T) {
	body := strings.Repeat("x", keywordChunkBytes-2) + "needle"
	found, truncated, err := bodyContainsKeyword(iotest.OneByteReader(strings.NewReader(body)), "needle")
	if err != nil || !found || truncated {
		t.Fatalf("boundary keyword: found=%v truncated=%v err=%v", found, truncated, err)
	}
}

func TestBodyContainsKeywordLimitSemantics(t *testing.T) {
	cases := []struct {
		name      string
		body      string
		found     bool
		truncated bool
	}{
		{name: "shorter body", body: strings.Repeat("x", 1024)},
		{name: "exact limit", body: strings.Repeat("x", maxKeywordBodyBytes)},
		{name: "truncated body", body: strings.Repeat("x", maxKeywordBodyBytes+1), truncated: true},
		{name: "keyword past limit", body: strings.Repeat("x", maxKeywordBodyBytes+1) + "needle", truncated: true},
		{name: "keyword ends at limit", body: strings.Repeat("x", maxKeywordBodyBytes-len("needle")) + "needle", found: true},
		{name: "keyword crosses limit by one byte", body: strings.Repeat("x", maxKeywordBodyBytes-len("needle")+1) + "needle", truncated: true},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			found, truncated, err := bodyContainsKeyword(strings.NewReader(tc.body), "needle")
			if err != nil || found != tc.found || truncated != tc.truncated {
				t.Fatalf("found=%v truncated=%v err=%v, want found=%v truncated=%v", found, truncated, err, tc.found, tc.truncated)
			}
		})
	}
}

func TestHTTPCheckerDefersTimeoutsToContext(t *testing.T) {
	checker := newHTTPChecker()
	if checker.base.TLSHandshakeTimeout != 0 {
		t.Fatalf("TLSHandshakeTimeout = %v, want context-driven", checker.base.TLSHandshakeTimeout)
	}
	if checker.base.ResponseHeaderTimeout != 0 {
		t.Fatalf("ResponseHeaderTimeout = %v, want context-driven", checker.base.ResponseHeaderTimeout)
	}
}

func TestHTTPCheckerKeywordBodyLimit(t *testing.T) {
	largePrefix := "needle" + strings.Repeat("x", maxKeywordBodyBytes+100)
	largeSuffix := strings.Repeat("x", maxKeywordBodyBytes+100) + "needle"
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path == "/suffix" {
			_, _ = w.Write([]byte(largeSuffix))
			return
		}
		_, _ = w.Write([]byte(largePrefix))
	}))
	defer server.Close()

	registry := NewRegistry()
	result := registry.CheckWithProxy(t.Context(), monitorWithHTTP(server.URL, func(cfg *model.HTTPConfig) {
		cfg.Keyword = "needle"
	}), nil)
	if !result.Success {
		t.Fatalf("keyword in first MiB: result=%+v", result)
	}

	result = registry.CheckWithProxy(t.Context(), monitorWithHTTP(server.URL+"/suffix", func(cfg *model.HTTPConfig) {
		cfg.Keyword = "needle"
	}), nil)
	if result.Success || result.ErrorKind != model.ErrorKindKeywordMissing ||
		!strings.Contains(result.ErrorMessage, "first 1 MiB") {
		t.Fatalf("keyword beyond limit: result=%+v", result)
	}
}
