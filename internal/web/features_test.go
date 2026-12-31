package web

import (
	"net/http"
	"net/http/httptest"
	"net/netip"
	"net/url"
	"regexp"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/fynhq/windwatch/internal/model"
	"github.com/fynhq/windwatch/internal/secret"
)

func loginAs(t *testing.T, testServerURL, username, password string) (*http.Client, string) {
	t.Helper()
	client := newTestClient(t)
	response, err := client.Get(testServerURL + "/login")
	if err != nil {
		t.Fatalf("GET /login: %v", err)
	}
	_ = readResponseBody(t, response)
	csrf := cookieValue(t, client, testServerURL+"/login", csrfCookieName)
	response, err = client.PostForm(testServerURL+"/login", url.Values{
		"csrf_token": {csrf},
		"username":   {username},
		"password":   {password},
	})
	if err != nil {
		t.Fatalf("POST /login: %v", err)
	}
	body := readResponseBody(t, response)
	if response.StatusCode != http.StatusOK || response.Request.URL.Path != "/" {
		t.Fatalf("login status=%d path=%q body=%s", response.StatusCode, response.Request.URL.Path, body)
	}
	return client, extractCSRF(t, body)
}

func createHTTPMonitor(t *testing.T, srv *Server, name, target string) int64 {
	t.Helper()
	id, err := srv.store.CreateMonitor(t.Context(), model.Monitor{
		Name: name, Type: model.MonitorTypeHTTP,
		HTTP:     &model.HTTPConfig{URL: target, Method: "GET", ExpectedStatus: "200-299"},
		Interval: time.Minute, Timeout: 10 * time.Second,
		FailThreshold: 1, RecoverThreshold: 1, Enabled: true, NotifyEnabled: true,
	}, time.Now())
	if err != nil {
		t.Fatalf("CreateMonitor: %v", err)
	}
	return id
}

func TestViewerPermissions(t *testing.T) {
	srv, st, testServer := newWebTestServer(t)
	adminClient, adminCSRF := setupAdminSession(t, testServer)

	hash, err := secret.HashPassword(testPassword)
	if err != nil {
		t.Fatalf("HashPassword: %v", err)
	}
	if _, err := st.CreateUser(t.Context(), "viewer", hash, model.RoleViewer, time.Now()); err != nil {
		t.Fatalf("CreateUser: %v", err)
	}

	response, err := adminClient.Get(testServer.URL + "/settings/users")
	if err != nil {
		t.Fatalf("admin GET users: %v", err)
	}
	body := readResponseBody(t, response)
	if response.StatusCode != http.StatusOK || !strings.Contains(body, "Create user") || !strings.Contains(body, "viewer") {
		t.Fatalf("admin users status=%d body=%s", response.StatusCode, body)
	}

	response, err = adminClient.PostForm(testServer.URL+"/settings/users", url.Values{
		"csrf_token":       {adminCSRF},
		"username":         {"operator"},
		"role":             {model.RoleViewer},
		"password":         {testPassword},
		"password_confirm": {testPassword},
	})
	if err != nil {
		t.Fatalf("create user: %v", err)
	}
	_ = readResponseBody(t, response)
	if _, err := st.AdminByUsername(t.Context(), "operator"); err != nil {
		t.Fatalf("operator was not created: %v", err)
	}

	viewerClient, _ := loginAs(t, testServer.URL, "viewer", testPassword)
	for _, path := range []string{"/", "/events"} {
		response, err = viewerClient.Get(testServer.URL + path)
		if err != nil {
			t.Fatalf("viewer GET %s: %v", path, err)
		}
		_ = readResponseBody(t, response)
		if response.StatusCode != http.StatusOK {
			t.Fatalf("viewer GET %s status=%d", path, response.StatusCode)
		}
	}
	for _, path := range []string{"/settings", "/settings/users", "/monitors/new"} {
		response, err = viewerClient.Get(testServer.URL + path)
		if err != nil {
			t.Fatalf("viewer GET %s: %v", path, err)
		}
		_ = readResponseBody(t, response)
		if response.StatusCode != http.StatusForbidden {
			t.Fatalf("viewer GET %s status=%d, want 403", path, response.StatusCode)
		}
	}

	id := createHTTPMonitor(t, srv, "Internal API", "https://internal.example.com/health")
	response, err = adminClient.Get(testServer.URL + "/monitors/" + strconv.FormatInt(id, 10))
	if err != nil {
		t.Fatalf("admin monitor detail: %v", err)
	}
	body = readResponseBody(t, response)
	if response.StatusCode != http.StatusOK || !strings.Contains(body, "Check now") {
		t.Fatalf("admin detail status=%d body=%s", response.StatusCode, body)
	}

	response, err = viewerClient.Get(testServer.URL + "/monitors/" + strconv.FormatInt(id, 10))
	if err != nil {
		t.Fatalf("viewer monitor detail: %v", err)
	}
	body = readResponseBody(t, response)
	if response.StatusCode != http.StatusOK || strings.Contains(body, "Check now") || strings.Contains(body, "Danger zone") {
		t.Fatalf("viewer detail status=%d body=%s", response.StatusCode, body)
	}
}

func TestViewerDetailHidesOperationalConfig(t *testing.T) {
	srv, st, testServer := newWebTestServer(t)
	adminClient, _ := setupAdminSession(t, testServer)
	hash, err := secret.HashPassword(testPassword)
	if err != nil {
		t.Fatalf("HashPassword: %v", err)
	}
	if _, err := st.CreateUser(t.Context(), "viewer", hash, model.RoleViewer, time.Now()); err != nil {
		t.Fatalf("CreateUser: %v", err)
	}
	channelID, err := st.CreateNotificationChannel(t.Context(), model.NotificationChannel{
		Name: "Visible hook", Type: model.NotificationChannelWebhook, Enabled: true,
		WebhookURL: "https://example.com/hook",
	}, time.Now().UTC())
	if err != nil {
		t.Fatalf("CreateNotificationChannel: %v", err)
	}
	proxyID, err := st.CreateProxy(t.Context(), model.Proxy{
		Name: "Visible proxy", Type: model.ProxyHTTP, Address: "127.0.0.1:8080",
	}, time.Now().UTC())
	if err != nil {
		t.Fatalf("CreateProxy: %v", err)
	}
	id := createHTTPMonitor(t, srv, "Internal API", "https://internal.example.com/health")
	monitor, err := st.MonitorByID(t.Context(), id)
	if err != nil {
		t.Fatalf("MonitorByID: %v", err)
	}
	monitor.NotificationChannelIDs = []int64{channelID}
	monitor.ProxyID = &proxyID
	if err := st.UpdateMonitor(t.Context(), monitor, time.Now().UTC()); err != nil {
		t.Fatalf("UpdateMonitor: %v", err)
	}

	response, err := adminClient.Get(testServer.URL + "/monitors/" + strconv.FormatInt(id, 10))
	if err != nil {
		t.Fatalf("admin detail: %v", err)
	}
	body := readResponseBody(t, response)
	if !strings.Contains(body, "Visible hook") || !strings.Contains(body, "Visible proxy") {
		t.Fatalf("admin detail missing operational config: %s", body)
	}

	viewerClient, _ := loginAs(t, testServer.URL, "viewer", testPassword)
	response, err = viewerClient.Get(testServer.URL + "/monitors/" + strconv.FormatInt(id, 10))
	if err != nil {
		t.Fatalf("viewer detail: %v", err)
	}
	body = readResponseBody(t, response)
	if strings.Contains(body, "Visible hook") || strings.Contains(body, "Visible proxy") {
		t.Fatalf("viewer detail leaked operational config: %s", body)
	}
}

func TestPublicStatusPage(t *testing.T) {
	srv, _, testServer := newWebTestServer(t)
	adminClient, csrf := setupAdminSession(t, testServer)

	publicID := createHTTPMonitor(t, srv, "Public site", "https://secret.example.com/health")
	_ = createHTTPMonitor(t, srv, "Private site", "https://private.example.com/health")

	response, err := adminClient.PostForm(testServer.URL+"/settings/public-status", url.Values{
		"csrf_token":                {csrf},
		"public_status_enabled":     {"1"},
		"public_status_title":       {"Acme status"},
		"public_status_description": {"Live service health"},
		"public_monitors":           {strconv.FormatInt(publicID, 10)},
	})
	if err != nil {
		t.Fatalf("save public status: %v", err)
	}
	body := readResponseBody(t, response)
	if !strings.Contains(body, "Public status page settings saved.") {
		t.Fatalf("save public status missing notice: %s", body)
	}
	if !strings.Contains(body, "data-copy-value") || !strings.Contains(body, testServer.URL+"/status") {
		t.Fatalf("public status address is not copyable: %s", body)
	}

	anonymous := newTestClient(t)
	response, err = anonymous.Get(testServer.URL + "/status")
	if err != nil {
		t.Fatalf("GET /status: %v", err)
	}
	body = readResponseBody(t, response)
	if response.StatusCode != http.StatusOK {
		t.Fatalf("/status status=%d body=%s", response.StatusCode, body)
	}
	for _, want := range []string{"Acme status", "Live service health", "Public site", "public-history-bars", "90d uptime", "public-history-range-narrow", "data-status-monitor", `data-status="status-`} {
		if !strings.Contains(body, want) {
			t.Fatalf("/status missing %q: %s", want, body)
		}
	}
	if got := response.Header.Get("X-Robots-Tag"); got != "noindex, nofollow" {
		t.Fatalf("/status robots header = %q", got)
	}
	if strings.Contains(body, "Private site") || strings.Contains(body, "secret.example.com") || strings.Contains(body, "private.example.com") {
		t.Fatalf("/status leaked private data: %s", body)
	}
	if strings.Contains(body, "Check now") {
		t.Fatal("/status exposed admin actions")
	}
	if !strings.Contains(body, `href="https://github.com/fynhq/windwatch"`) || !strings.Contains(body, "WindWatch test") {
		t.Fatalf("/status missing version link: %s", body)
	}
	if strings.Contains(body, `class="app-footer"`) {
		t.Fatalf("/status still renders the page footer: %s", body)
	}

	response, err = adminClient.PostForm(testServer.URL+"/settings/public-status", url.Values{
		"csrf_token":      {csrf},
		"public_monitors": {strconv.FormatInt(publicID, 10)},
	})
	if err != nil {
		t.Fatalf("disable public status: %v", err)
	}
	_ = readResponseBody(t, response)
	response, err = anonymous.Get(testServer.URL + "/status")
	if err != nil {
		t.Fatalf("GET disabled /status: %v", err)
	}
	_ = readResponseBody(t, response)
	if response.StatusCode != http.StatusNotFound {
		t.Fatalf("disabled /status status=%d, want 404", response.StatusCode)
	}
}

func TestPublicStatusMonitorGroupsAndBulkSelect(t *testing.T) {
	srv, _, testServer := newWebTestServer(t)
	adminClient, csrf := setupAdminSession(t, testServer)

	createHTTPMonitor(t, srv, "Site A", "https://a.example.com/health")
	createHTTPMonitor(t, srv, "Site B", "https://b.example.com/health")
	if _, err := srv.store.CreateMonitor(t.Context(), model.Monitor{
		Name: "DB port", Type: model.MonitorTypeTCP,
		TCP:      &model.TCPConfig{Host: "127.0.0.1", Port: 5432},
		Interval: time.Minute, Timeout: 10 * time.Second,
		FailThreshold: 1, RecoverThreshold: 1, Enabled: true, NotifyEnabled: true,
	}, time.Now()); err != nil {
		t.Fatalf("CreateMonitor tcp: %v", err)
	}
	if _, err := srv.store.CreateMonitor(t.Context(), model.Monitor{
		Name: "App container", Type: model.MonitorTypeDocker,
		Docker:   &model.DockerConfig{Container: "app"},
		Interval: time.Minute, Timeout: 10 * time.Second,
		FailThreshold: 1, RecoverThreshold: 1, Enabled: true, NotifyEnabled: true,
	}, time.Now()); err != nil {
		t.Fatalf("CreateMonitor docker: %v", err)
	}
	if _, err := srv.store.CreateMonitor(t.Context(), model.Monitor{
		Name: "Heartbeat", Type: model.MonitorTypePush,
		Interval: time.Minute, Timeout: 10 * time.Second,
		FailThreshold: 1, RecoverThreshold: 1, Enabled: true, NotifyEnabled: true,
	}, time.Now()); err != nil {
		t.Fatalf("CreateMonitor push: %v", err)
	}

	response, err := adminClient.Get(testServer.URL + "/settings/public")
	if err != nil {
		t.Fatalf("GET settings public: %v", err)
	}
	body := readResponseBody(t, response)
	for _, want := range []string{
		`data-public-monitor-groups`, `data-public-select="all"`, `data-public-select="none"`,
		"Select all", "Clear all",
		"HTTP(S) website", "TCP port", "Docker container", "Push heartbeat",
		"Site A", "Site B", "DB port", "App container", "Heartbeat",
	} {
		if !strings.Contains(body, want) {
			t.Fatalf("public settings missing %q: %s", want, body)
		}
	}
	httpIdx := strings.Index(body, "HTTP(S) website")
	tcpIdx := strings.Index(body, "TCP port")
	dockerIdx := strings.Index(body, "Docker container")
	pushIdx := strings.Index(body, "Push heartbeat")
	if httpIdx == -1 || tcpIdx < httpIdx || dockerIdx < tcpIdx || pushIdx < dockerIdx {
		t.Fatalf("public settings group order wrong: http=%d tcp=%d docker=%d push=%d", httpIdx, tcpIdx, dockerIdx, pushIdx)
	}
	if strings.Count(body, `class="checkbox-group"`) != 4 {
		t.Fatalf("public settings groups = %d, want 4", strings.Count(body, `class="checkbox-group"`))
	}

	response, err = adminClient.PostForm(testServer.URL+"/settings/public-status", url.Values{
		"csrf_token":                {csrf},
		"public_status_enabled":     {"1"},
		"public_status_title":       {strings.Repeat("长标题", 60)},
		"public_status_description": {""},
		"public_monitors":           {"1", "3"},
	})
	if err != nil {
		t.Fatalf("POST invalid public status: %v", err)
	}
	body = readResponseBody(t, response)
	if response.StatusCode != http.StatusBadRequest {
		t.Fatalf("invalid public status code=%d, want 400", response.StatusCode)
	}
	if !strings.Contains(body, `data-public-monitor-groups`) {
		t.Fatalf("invalid public status lost grouped layout: %s", body)
	}
	if !strings.Contains(body, `value="1" checked`) || !strings.Contains(body, `value="3" checked`) {
		t.Fatalf("invalid public status lost submitted selection: %s", body)
	}
	if strings.Contains(body, `value="2" checked`) {
		t.Fatalf("invalid public status checked an unselected monitor: %s", body)
	}
}

func TestDashboardRecentChecksAndHistoryTabs(t *testing.T) {
	srv, _, testServer := newWebTestServer(t)
	adminClient, _ := setupAdminSession(t, testServer)
	id := createHTTPMonitor(t, srv, "Recent checks", "https://example.com/health")

	start := time.Now().UTC().Add(-3 * time.Minute)
	statuses := []string{model.CheckUp, model.CheckDown, model.CheckUp}
	for index, status := range statuses {
		checkedAt := start.Add(time.Duration(index) * 10 * time.Second)
		if err := srv.store.RecordCheck(t.Context(), model.Check{
			MonitorID: id, CheckedAt: checkedAt, Status: status,
			Latency: 20 * time.Millisecond, MetaJSON: "{}",
		}, model.MonitorState{
			Status: model.StatusUp, StatusSince: checkedAt, LastCheck: checkedAt, UpdatedAt: checkedAt,
		}, nil, false); err != nil {
			t.Fatalf("RecordCheck: %v", err)
		}
	}

	response, err := adminClient.Get(testServer.URL + "/")
	if err != nil {
		t.Fatalf("GET dashboard: %v", err)
	}
	body := readResponseBody(t, response)
	if response.StatusCode != http.StatusOK || !strings.Contains(body, "Last 30 checks") {
		t.Fatalf("dashboard recent checks label missing: status=%d body=%s", response.StatusCode, body)
	}
	for _, expected := range []string{`data-monitor-filter="down"`, `data-monitor-search`, `data-refresh-failed="Refresh failed`, `data-monitor-id="`, "Current latency", "Last 30 checks:", "66.67%"} {
		if !strings.Contains(body, expected) {
			t.Fatalf("dashboard missing %q: %s", expected, body)
		}
	}
	bars := regexp.MustCompile(`<span class="(bar-[a-z]+)"`).FindAllStringSubmatch(body, -1)
	if len(bars) != 30 {
		t.Fatalf("dashboard bars = %d, want 30", len(bars))
	}
	want := []string{"bar-up", "bar-down", "bar-up"}
	for index := range want {
		if got := bars[len(bars)-len(want)+index][1]; got != want[index] {
			t.Fatalf("recent bar %d = %s, want %s", index, got, want[index])
		}
	}

	response, err = adminClient.Get(testServer.URL + "/monitors/" + strconv.FormatInt(id, 10))
	if err != nil {
		t.Fatalf("GET monitor detail: %v", err)
	}
	body = readResponseBody(t, response)
	for _, expected := range []string{
		`data-history-tabs`, `data-history-tab="history-24h"`, `id="history-30d"`,
		`id="history-90d"`, "Status history", "Last 30 checks",
	} {
		if !strings.Contains(body, expected) {
			t.Fatalf("detail missing %q: %s", expected, body)
		}
	}
}

func TestPublicSnapshotCacheWindows(t *testing.T) {
	srv, _, _ := newWebTestServer(t)
	id := createHTTPMonitor(t, srv, "Cache monitor", "https://example.com")
	ids := []int64{id}
	now := time.Date(2026, 11, 4, 12, 0, 0, 0, time.UTC)

	first, err := srv.loadPublicSnapshot(t.Context(), ids, 1, now, time.UTC)
	if err != nil {
		t.Fatalf("first snapshot: %v", err)
	}
	if got := first.monitorsExpires; !got.Equal(now.Add(publicStatusTTL)) {
		t.Fatalf("monitor expiry = %s, want %s", got, now.Add(publicStatusTTL))
	}
	if got := first.statsExpires; !got.Equal(now.Add(publicStatsTTL)) {
		t.Fatalf("stats expiry = %s, want %s", got, now.Add(publicStatsTTL))
	}

	second, err := srv.loadPublicSnapshot(t.Context(), ids, 1, now.Add(31*time.Second), time.UTC)
	if err != nil {
		t.Fatalf("second snapshot: %v", err)
	}
	if !second.statsExpires.Equal(first.statsExpires) {
		t.Fatalf("stats cache was refreshed too early: %s -> %s", first.statsExpires, second.statsExpires)
	}
	if !second.monitorsExpires.Equal(now.Add(31*time.Second + publicStatusTTL)) {
		t.Fatalf("monitor expiry after refresh = %s", second.monitorsExpires)
	}

	third, err := srv.loadPublicSnapshot(t.Context(), ids, 1, now.Add(publicStatsTTL+time.Second), time.UTC)
	if err != nil {
		t.Fatalf("third snapshot: %v", err)
	}
	if !third.statsExpires.After(first.statsExpires) {
		t.Fatalf("stats cache did not refresh: %s -> %s", first.statsExpires, third.statsExpires)
	}
}

func TestPartialRefreshFragments(t *testing.T) {
	srv, _, testServer := newWebTestServer(t)
	adminClient, csrf := setupAdminSession(t, testServer)
	id := createHTTPMonitor(t, srv, "Partial monitor", "https://secret.example.com/health")

	request, err := http.NewRequest(http.MethodGet, testServer.URL+"/", nil)
	if err != nil {
		t.Fatalf("new dashboard request: %v", err)
	}
	request.Header.Set(partialRefreshHeader, "dashboard")
	response, err := adminClient.Do(request)
	if err != nil {
		t.Fatalf("dashboard fragment: %v", err)
	}
	body := readResponseBody(t, response)
	if response.StatusCode != http.StatusOK {
		t.Fatalf("dashboard fragment status=%d body=%s", response.StatusCode, body)
	}
	if !strings.Contains(body, `data-live-region="dashboard"`) || !strings.Contains(body, "Partial monitor") {
		t.Fatalf("dashboard fragment missing content: %s", body)
	}
	if strings.Contains(body, "<!doctype html>") || strings.Contains(body, `class="sidebar`) {
		t.Fatalf("dashboard fragment returned a full page: %s", body)
	}
	if strings.Contains(body, "<noscript>") {
		t.Fatalf("dashboard fragment should not include the no-JS refresh meta: %s", body)
	}

	response, err = adminClient.Get(testServer.URL + "/")
	if err != nil {
		t.Fatalf("GET full dashboard: %v", err)
	}
	fullBody := readResponseBody(t, response)
	if !strings.Contains(fullBody, `<noscript><meta http-equiv="refresh" content="30"></noscript>`) {
		t.Fatalf("full dashboard missing no-JS refresh fallback: %s", fullBody)
	}

	response, err = adminClient.PostForm(testServer.URL+"/settings/public-status", url.Values{
		"csrf_token":                {csrf},
		"public_status_enabled":     {"1"},
		"public_status_title":       {"Partial status"},
		"public_status_description": {"Fragment test"},
		"public_monitors":           {strconv.FormatInt(id, 10)},
	})
	if err != nil {
		t.Fatalf("enable public status: %v", err)
	}
	_ = readResponseBody(t, response)

	anonymous := newTestClient(t)
	request, err = http.NewRequest(http.MethodGet, testServer.URL+"/status", nil)
	if err != nil {
		t.Fatalf("new status request: %v", err)
	}
	request.Header.Set(partialRefreshHeader, "status")
	response, err = anonymous.Do(request)
	if err != nil {
		t.Fatalf("status fragment: %v", err)
	}
	body = readResponseBody(t, response)
	if response.StatusCode != http.StatusOK {
		t.Fatalf("status fragment status=%d body=%s", response.StatusCode, body)
	}
	if !strings.Contains(body, `data-live-region="status"`) || !strings.Contains(body, "Partial monitor") {
		t.Fatalf("status fragment missing content: %s", body)
	}
	if strings.Contains(body, "<!doctype html>") || strings.Contains(body, "secret.example.com") {
		t.Fatalf("status fragment returned a full page or leaked the target: %s", body)
	}
}

func TestMonitorFormLayout(t *testing.T) {
	srv, _, testServer := newWebTestServer(t)
	adminClient, _ := setupAdminSession(t, testServer)
	id := createHTTPMonitor(t, srv, "Form layout", "https://example.com/health")

	response, err := adminClient.Get(testServer.URL + "/monitors/" + strconv.FormatInt(id, 10) + "/edit")
	if err != nil {
		t.Fatalf("GET edit form: %v", err)
	}
	body := readResponseBody(t, response)
	if response.StatusCode != http.StatusOK {
		t.Fatalf("edit form status=%d body=%s", response.StatusCode, body)
	}
	for _, expected := range []string{
		`id="monitor-form"`,
		`form="monitor-form"`,
		`<h2>Basics</h2>`,
		`<h2>HTTP request</h2>`,
		`<h2>Schedule</h2>`,
		`<h2>Notifications</h2>`,
		`<details class="advanced-section">`,
		`<h2>Request options</h2>`,
		`<h2>Thresholds</h2>`,
		`<h2>Reminders</h2>`,
		`<h2>Outbound connection</h2>`,
	} {
		if !strings.Contains(body, expected) {
			t.Fatalf("edit form missing %q: %s", expected, body)
		}
	}
	basic := strings.Index(body, "<h2>Basics</h2>")
	httpSection := strings.Index(body, "<h2>HTTP request</h2>")
	schedule := strings.Index(body, "<h2>Schedule</h2>")
	notifications := strings.Index(body, "<h2>Notifications</h2>")
	advanced := strings.Index(body, `<details class="advanced-section">`)
	if !(basic >= 0 && basic < httpSection && httpSection < schedule && schedule < notifications && notifications < advanced) {
		t.Fatalf("form section order = %d, %d, %d, %d, %d", basic, httpSection, schedule, notifications, advanced)
	}
}

func TestMonitorFormAdvancedOpensOnError(t *testing.T) {
	_, _, testServer := newWebTestServer(t)
	adminClient, csrf := setupAdminSession(t, testServer)

	response, err := adminClient.PostForm(testServer.URL+"/monitors", url.Values{
		"csrf_token":        {csrf},
		"type":              {"http"},
		"name":              {"Invalid threshold"},
		"url":               {"https://example.com"},
		"method":            {"GET"},
		"expected_status":   {"200-299"},
		"interval":          {"60"},
		"timeout":           {"10"},
		"fail_threshold":    {"0"},
		"recover_threshold": {"1"},
	})
	if err != nil {
		t.Fatalf("POST invalid monitor: %v", err)
	}
	body := readResponseBody(t, response)
	if response.StatusCode != http.StatusBadRequest || !strings.Contains(body, `<details class="advanced-section" open>`) {
		t.Fatalf("advanced section did not open on validation error: status=%d", response.StatusCode)
	}
}

func TestLongRangeChartRendering(t *testing.T) {
	srv, _, testServer := newWebTestServer(t)
	adminClient, _ := setupAdminSession(t, testServer)
	id := createHTTPMonitor(t, srv, "Daily chart", "https://example.com/health")

	now := time.Now().UTC()
	day := now.Truncate(24 * time.Hour)
	checkAt := now.Add(-24*time.Hour - 5*time.Minute)
	recent := now.Add(-10 * time.Minute)
	for _, checkedAt := range []time.Time{checkAt, recent} {
		if err := srv.store.RecordCheck(t.Context(), model.Check{
			MonitorID: id, CheckedAt: checkedAt, Status: model.CheckUp,
			Latency: 25 * time.Millisecond, MetaJSON: "{}",
		}, model.MonitorState{
			Status: model.StatusUp, StatusSince: checkedAt, LastCheck: checkedAt, UpdatedAt: checkedAt,
		}, nil, false); err != nil {
			t.Fatalf("RecordCheck: %v", err)
		}
	}
	if err := srv.store.AggregateHalfHourlyRollups(t.Context(), day.Add(-48*time.Hour), now, now); err != nil {
		t.Fatalf("AggregateHalfHourlyRollups: %v", err)
	}

	response, err := adminClient.Get(testServer.URL + "/monitors/" + strconv.FormatInt(id, 10))
	if err != nil {
		t.Fatalf("GET monitor detail: %v", err)
	}
	body := readResponseBody(t, response)
	if response.StatusCode != http.StatusOK {
		t.Fatalf("detail status=%d body=%s", response.StatusCode, body)
	}
	if !strings.Contains(body, "30d daily uptime") || !strings.Contains(body, "long-range-chart") || !strings.Contains(body, "bar-up") {
		t.Fatalf("long-range chart missing: %s", body)
	}
	if got := strings.Count(body, `class="long-range-chart"`); got != 4 {
		t.Fatalf("history charts = %d, want 4 (recent, 24h, 30d, 90d)", got)
	}
	if got := strings.Count(body, `class="latency-chart"`); got != 4 {
		t.Fatalf("latency charts = %d, want 4 (recent, 24h, 30d, 90d; none for 1y)", got)
	}
	for _, want := range []string{`class="long-range-chart" viewBox="0 0 720 160" role="img"`, `tabindex="0"`, `class="heatmap-table"`, `aria-label=`} {
		if !strings.Contains(body, want) {
			t.Fatalf("accessible chart markup missing %q", want)
		}
	}
	if got := strings.Count(body, `class="long-range-chart"`); got != strings.Count(body, `class="long-range-chart" viewBox="0 0 720 160" role="img"`) || got != 4 {
		t.Fatalf("long-range chart focusable definitions = %d, want 4", got)
	}
	if got := strings.Count(body, `class="latency-line"`); got != 4 {
		t.Fatalf("latency lines = %d, want one per latency chart", got)
	}
}

func TestMonitorDetailLongRangeBoundaryNoDoubleCount(t *testing.T) {
	srv, _, testServer := newWebTestServer(t)
	adminClient, _ := setupAdminSession(t, testServer)
	id := createHTTPMonitor(t, srv, "Boundary stats", "https://example.com/health")

	now := time.Date(2026, 11, 7, 12, 15, 0, 0, time.UTC)
	sevenDaysAgo := now.Add(-7 * 24 * time.Hour)
	state := model.MonitorState{
		Status: model.StatusUp, StatusSince: now.Add(-30 * 24 * time.Hour),
		LastCheck: now, UpdatedAt: now,
	}
	record := func(at time.Time, status string) {
		if err := srv.store.RecordCheck(t.Context(), model.Check{
			MonitorID: id, CheckedAt: at, Status: status, Latency: 25 * time.Millisecond, MetaJSON: "{}",
		}, state, nil, false); err != nil {
			t.Fatalf("RecordCheck: %v", err)
		}
	}
	record(sevenDaysAgo.Add(-10*time.Minute), model.CheckUp)
	record(sevenDaysAgo.Add(5*time.Minute), model.CheckDown)
	if err := srv.store.AggregateHalfHourlyRollups(t.Context(), now.Add(-30*24*time.Hour), now, now); err != nil {
		t.Fatalf("AggregateHalfHourlyRollups: %v", err)
	}
	srv.now = func() time.Time { return now }

	response, err := adminClient.Get(testServer.URL + "/monitors/" + strconv.FormatInt(id, 10))
	if err != nil {
		t.Fatalf("GET monitor detail: %v", err)
	}
	body := readResponseBody(t, response)
	if response.StatusCode != http.StatusOK {
		t.Fatalf("detail status=%d body=%s", response.StatusCode, body)
	}
	if !strings.Contains(body, "50.00%") {
		t.Fatalf("30d/90d stats did not include the boundary bucket once: %s", body)
	}
	if strings.Contains(body, "33.33%") {
		t.Fatalf("30d/90d stats counted the boundary bucket twice: %s", body)
	}
}

func TestPublicStatusLongRangeBoundaryNoDoubleCount(t *testing.T) {
	srv, _, testServer := newWebTestServer(t)
	adminClient, csrf := setupAdminSession(t, testServer)
	id := createHTTPMonitor(t, srv, "Public boundary", "https://example.com/health")

	response, err := adminClient.PostForm(testServer.URL+"/settings/public-status", url.Values{
		"csrf_token":            {csrf},
		"public_status_enabled": {"1"},
		"public_monitors":       {strconv.FormatInt(id, 10)},
	})
	if err != nil {
		t.Fatalf("save public status: %v", err)
	}
	_ = readResponseBody(t, response)

	now := time.Date(2026, 11, 7, 12, 15, 0, 0, time.UTC)
	sevenDaysAgo := now.Add(-7 * 24 * time.Hour)
	state := model.MonitorState{
		Status: model.StatusUp, StatusSince: now.Add(-30 * 24 * time.Hour),
		LastCheck: now, UpdatedAt: now,
	}
	record := func(at time.Time, status string) {
		if err := srv.store.RecordCheck(t.Context(), model.Check{
			MonitorID: id, CheckedAt: at, Status: status, Latency: 25 * time.Millisecond, MetaJSON: "{}",
		}, state, nil, false); err != nil {
			t.Fatalf("RecordCheck: %v", err)
		}
	}
	record(sevenDaysAgo.Add(-10*time.Minute), model.CheckUp)
	record(sevenDaysAgo.Add(5*time.Minute), model.CheckDown)
	if err := srv.store.AggregateHalfHourlyRollups(t.Context(), now.Add(-30*24*time.Hour), now, now); err != nil {
		t.Fatalf("AggregateHalfHourlyRollups: %v", err)
	}
	srv.now = func() time.Time { return now }

	anonymous := newTestClient(t)
	response, err = anonymous.Get(testServer.URL + "/status")
	if err != nil {
		t.Fatalf("GET /status: %v", err)
	}
	body := readResponseBody(t, response)
	if response.StatusCode != http.StatusOK {
		t.Fatalf("/status status=%d body=%s", response.StatusCode, body)
	}
	if !strings.Contains(body, "50.00%") {
		t.Fatalf("public 30d/90d stats did not include the boundary bucket once: %s", body)
	}
	if strings.Contains(body, "33.33%") {
		t.Fatalf("public 30d/90d stats counted the boundary bucket twice: %s", body)
	}
}

func TestTrustedProxyPushURL(t *testing.T) {
	srv, _, testServer := newWebTestServer(t)
	adminClient, _ := setupAdminSession(t, testServer)

	plaintext := "test-push-token"
	encrypted, err := srv.cipher.Encrypt(plaintext)
	if err != nil {
		t.Fatalf("Encrypt: %v", err)
	}
	id, err := srv.store.CreateMonitorWithPushToken(t.Context(), model.Monitor{
		Name: "Heartbeat", Type: model.MonitorTypePush,
		Interval: time.Minute, Timeout: 10 * time.Second,
		FailThreshold: 1, RecoverThreshold: 1, Enabled: true, NotifyEnabled: true,
	}, time.Now(), secret.HashToken(plaintext), encrypted)
	if err != nil {
		t.Fatalf("CreateMonitorWithPushToken: %v", err)
	}

	srv.trustedProxies = []netip.Prefix{
		netip.MustParsePrefix("127.0.0.1/32"),
		netip.MustParsePrefix("::1/128"),
	}
	request, err := http.NewRequest(http.MethodGet, testServer.URL+"/monitors/"+strconv.FormatInt(id, 10), nil)
	if err != nil {
		t.Fatalf("NewRequest: %v", err)
	}
	request.Header.Set("X-Forwarded-Proto", "https")
	request.Header.Set("X-Forwarded-Host", "status.example.com")
	response, err := adminClient.Do(request)
	if err != nil {
		t.Fatalf("GET push detail: %v", err)
	}
	body := readResponseBody(t, response)
	if response.StatusCode != http.StatusOK || !strings.Contains(body, "https://status.example.com/api/push/"+plaintext) {
		t.Fatalf("push URL not rewritten status=%d body=%s", response.StatusCode, body)
	}
}

func TestAuthenticatedErrorPageKeepsLayout(t *testing.T) {
	_, _, testServer := newWebTestServer(t)
	adminClient, _ := setupAdminSession(t, testServer)
	response, err := adminClient.Get(testServer.URL + "/monitors/999999")
	if err != nil {
		t.Fatalf("GET missing monitor: %v", err)
	}
	body := readResponseBody(t, response)
	if response.StatusCode != http.StatusNotFound {
		t.Fatalf("status = %d", response.StatusCode)
	}
	if !strings.Contains(body, `class="app-body"`) || !strings.Contains(body, `class="topbar"`) || !strings.Contains(body, `class="mainnav"`) {
		t.Fatalf("error page lost authenticated layout: %s", body)
	}
}

func TestRequestLogPathRedactsPushToken(t *testing.T) {
	request := httptest.NewRequest("GET", "http://example.com/api/push/secret-token", nil)
	if got := requestLogPath(request); got != "/api/push/[redacted]" {
		t.Fatalf("requestLogPath = %q", got)
	}
	request = httptest.NewRequest("GET", "http://example.com/events", nil)
	if got := requestLogPath(request); got != "/events" {
		t.Fatalf("requestLogPath = %q", got)
	}
}

func TestLoginRejectsOversizedInput(t *testing.T) {
	_, _, testServer := newWebTestServer(t)
	setupAdminSession(t, testServer)

	client := newTestClient(t)
	response, err := client.Get(testServer.URL + "/login")
	if err != nil {
		t.Fatalf("GET /login: %v", err)
	}
	_ = readResponseBody(t, response)
	csrf := cookieValue(t, client, testServer.URL+"/login", csrfCookieName)

	response, err = client.PostForm(testServer.URL+"/login", url.Values{
		"csrf_token": {csrf},
		"username":   {strings.Repeat("a", maxLoginUsernameLength+1)},
		"password":   {"valid-password"},
	})
	if err != nil {
		t.Fatalf("POST oversized username: %v", err)
	}
	body := readResponseBody(t, response)
	if response.StatusCode != http.StatusUnauthorized || strings.Contains(body, strings.Repeat("a", maxLoginUsernameLength+1)) {
		t.Fatalf("oversized username status=%d body=%s", response.StatusCode, body)
	}

	response, err = client.PostForm(testServer.URL+"/login", url.Values{
		"csrf_token": {csrf},
		"username":   {"admin"},
		"password":   {strings.Repeat("p", maxLoginPasswordLength+1)},
	})
	if err != nil {
		t.Fatalf("POST oversized password: %v", err)
	}
	body = readResponseBody(t, response)
	if response.StatusCode != http.StatusUnauthorized {
		t.Fatalf("oversized password status=%d body=%s", response.StatusCode, body)
	}
}
