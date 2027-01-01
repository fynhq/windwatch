package web

import (
	"errors"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/fynhq/windwatch/internal/i18n"
	"github.com/fynhq/windwatch/internal/model"
)

func TestSummarizeHourBucketsUsesWarningAsMixed(t *testing.T) {
	catalogs, err := i18n.Load()
	if err != nil {
		t.Fatalf("i18n.Load: %v", err)
	}
	translator := catalogs.Translator(i18n.LangEN)
	now := time.Date(2026, 10, 29, 12, 0, 0, 0, time.UTC)
	firstHour := now.Add(-23 * time.Hour)
	buckets := []model.HourBucket{
		{Start: firstHour, Total: 2, Up: 2},
		{Start: firstHour.Add(time.Hour), Total: 2, Up: 1, Warning: 1},
		{Start: firstHour.Add(2 * time.Hour), Total: 2, Warning: 2},
		{Start: firstHour.Add(3 * time.Hour), Total: 2, Down: 2},
		{Start: firstHour.Add(4 * time.Hour), Total: 2, Up: 1, Down: 1},
	}
	want := translator.Tf("monitor.hourlySummary", 1, 3, 1)
	if got := summarizeHourBuckets(translator, now, buckets); got != want {
		t.Fatalf("summarizeHourBuckets = %q, want %q", got, want)
	}
}

func TestSummarizePublicHistory(t *testing.T) {
	catalogs, err := i18n.Load()
	if err != nil {
		t.Fatalf("i18n.Load: %v", err)
	}
	translator := catalogs.Translator(i18n.LangEN)
	bars := []statusBar{
		{Class: "bar-up"}, {Class: "bar-up"},
		{Class: "bar-mixed"},
		{Class: "bar-down"},
		{Class: "bar-empty"}, {Class: "bar-empty"},
	}
	want := translator.Tf("public.historySummary", 2, 1, 1, 2)
	if got := summarizePublicHistory(translator, bars); got != want {
		t.Fatalf("summarizePublicHistory = %q, want %q", got, want)
	}
}

func TestFormFailureKeyRejectsInternalErrors(t *testing.T) {
	if _, ok := formFailureKey(errors.New("database unavailable")); ok {
		t.Fatal("internal error was classified as form failure")
	}
	if key, ok := formFailureKey(newFormError("error.url")); !ok || key != "error.url" {
		t.Fatalf("form error = %q,%v", key, ok)
	}
	if key, ok := formFailureKey(model.ErrInterval); !ok || key != "error.interval" {
		t.Fatalf("model error = %q,%v", key, ok)
	}
}

func TestNotificationReasonKeyUsesStructuredKind(t *testing.T) {
	cases := []struct {
		kind string
		key  string
		want string
	}{
		{model.NotificationKindUp, "not-a-legacy-key", "notification.reason.recovery"},
		{model.NotificationKindRemindDown, "x", "notification.reason.down"},
		{model.NotificationKindWarnCert, "x", "notification.reason.warning"},
		{"", "warn_domain:example.com:1:30", "notification.reason.warning"},
	}
	for _, tc := range cases {
		if got := notificationReasonKey(tc.kind, tc.key); got != tc.want {
			t.Fatalf("notificationReasonKey(%q,%q) = %q, want %q", tc.kind, tc.key, got, tc.want)
		}
	}
}

func TestHistoryPanelsRemainAvailableWithoutJavaScript(t *testing.T) {
	data, err := assets.ReadFile("templates/monitor_detail.html")
	if err != nil {
		t.Fatalf("read monitor template: %v", err)
	}
	body := string(data)
	if !strings.Contains(body, "data-history-tabs hidden") {
		t.Fatal("history tabs are not hidden until JavaScript initializes")
	}
	for _, panelID := range []string{"history-recent", "history-24h", "history-30d", "history-90d", "history-1y"} {
		needle := `id="` + panelID + `"`
		index := strings.Index(body, needle)
		if index < 0 {
			t.Fatalf("missing history panel %s", panelID)
		}
		lineEnd := strings.Index(body[index:], ">")
		if lineEnd < 0 {
			t.Fatalf("unterminated panel tag %s", panelID)
		}
		if strings.Contains(body[index:index+lineEnd], "hidden") {
			t.Fatalf("history panel %s is hidden without JavaScript", panelID)
		}
	}
}

func TestAutoRefreshCapturesMonitorRowFocus(t *testing.T) {
	data, err := assets.ReadFile("static/app.js")
	if err != nil {
		t.Fatalf("read app.js: %v", err)
	}
	script := string(data)
	for _, want := range []string{`type: "row", id: row.getAttribute("data-monitor-id")`, `state.type === "row"`, `rows[i].focus({ preventScroll: true })`} {
		if !strings.Contains(script, want) {
			t.Fatalf("app.js is missing focus preservation marker %q", want)
		}
	}
}

func TestPublicStatusRateLimitUsesRequestLanguage(t *testing.T) {
	srv, _, _ := newWebTestServer(t)
	now := srv.now()
	for i := 0; i < 120; i++ {
		if !srv.statusLimiter.allow("192.0.2.10", now) {
			t.Fatalf("limiter rejected request %d before threshold", i)
		}
	}
	request := httptest.NewRequest(http.MethodGet, "/status", nil)
	request.RemoteAddr = "192.0.2.10:1234"
	request.AddCookie(&http.Cookie{Name: languageCookieName, Value: i18n.LangZH})
	recorder := httptest.NewRecorder()
	srv.handlePublicStatus(recorder, request)
	if recorder.Code != http.StatusTooManyRequests {
		t.Fatalf("status = %d, want 429", recorder.Code)
	}
	if body := recorder.Body.String(); !strings.Contains(body, srv.catalogs.Translator(i18n.LangZH).T("error.tooManyRequests")) {
		t.Fatalf("rate limit body = %q", body)
	}
}
