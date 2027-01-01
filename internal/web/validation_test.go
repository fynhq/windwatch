package web

import (
	"context"
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"net/url"
	"strings"
	"testing"

	"github.com/fynhq/windwatch/internal/model"
	"github.com/fynhq/windwatch/internal/store"
)

func TestMonitorFormRejectsOverflowingDurations(t *testing.T) {
	_, st, testServer := newWebTestServer(t)
	client, csrf := setupAdminSession(t, testServer)

	cases := []struct {
		name   string
		values url.Values
	}{
		{
			name: "interval overflow",
			values: url.Values{
				"csrf_token": {csrf}, "type": {"http"}, "name": {"Overflow"},
				"url": {"https://example.com"}, "method": {"GET"}, "expected_status": {"200-299"},
				"interval": {"18446744094"}, "timeout": {"10"},
				"fail_threshold": {"2"}, "recover_threshold": {"1"},
			},
		},
		{
			name: "reminder interval overflow",
			values: url.Values{
				"csrf_token": {csrf}, "type": {"http"}, "name": {"Overflow"},
				"url": {"https://example.com"}, "method": {"GET"}, "expected_status": {"200-299"},
				"interval": {"60"}, "timeout": {"10"},
				"fail_threshold": {"2"}, "recover_threshold": {"1"},
				"failure_reminder_interval_minutes": {"9223372036854775807"},
			},
		},
	}
	for _, testCase := range cases {
		response, err := client.PostForm(testServer.URL+"/monitors", testCase.values)
		if err != nil {
			t.Fatalf("%s: POST: %v", testCase.name, err)
		}
		_ = readResponseBody(t, response)
		if response.StatusCode != http.StatusBadRequest {
			t.Fatalf("%s: status = %d, want 400", testCase.name, response.StatusCode)
		}
	}
	monitors, err := st.ListMonitors(t.Context())
	if err != nil {
		t.Fatalf("ListMonitors: %v", err)
	}
	if len(monitors) != 0 {
		t.Fatalf("overflowing forms created monitors: %+v", monitors)
	}
}

func TestFormFailureKeyClassification(t *testing.T) {
	raw := errors.New("database unavailable")
	cases := []struct {
		name    string
		err     error
		wantKey string
		wantOK  bool
	}{
		{"nil", nil, "", false},
		{"raw error", raw, "", false},
		{"wrapped raw error", fmt.Errorf("load proxy: %w", raw), "", false},
		{"wrapped store not found", fmt.Errorf("lookup proxy: %w", store.ErrNotFound), "", false},
		{"form error", newFormError("error.proxyPasswordRequired"), "error.proxyPasswordRequired", true},
		{"wrapped form error", fmt.Errorf("validate: %w", newFormError("error.notificationChannelToken")), "error.notificationChannelToken", true},
		{"monitor name", model.ErrMonitorName, "error.monitorName", true},
		{"monitor type", model.ErrMonitorType, "error.invalidRequest", true},
		{"interval", model.ErrInterval, "error.interval", true},
		{"timeout", model.ErrTimeout, "error.timeout", true},
		{"threshold", model.ErrThreshold, "error.threshold", true},
		{"reminder count", model.ErrReminderCount, "error.reminderCount", true},
		{"reminder interval", model.ErrReminderInterval, "error.reminderInterval", true},
		{"http url", model.ErrHTTPURL, "error.url", true},
		{"http method", model.ErrHTTPMethod, "error.method", true},
		{"http status", model.ErrHTTPStatus, "error.expectedStatus", true},
		{"http keyword", model.ErrHTTPKeyword, "error.keyword", true},
		{"tcp host", model.ErrTCPHost, "error.host", true},
		{"tcp port", model.ErrTCPPort, "error.port", true},
		{"docker container", model.ErrDockerContainer, "error.dockerContainer", true},
		{"https cert", model.ErrHTTPSCert, "error.certCheck", true},
	}
	for _, item := range cases {
		key, ok := formFailureKey(item.err)
		if key != item.wantKey || ok != item.wantOK {
			t.Fatalf("%s: formFailureKey(%v) = (%q, %v), want (%q, %v)", item.name, item.err, key, ok, item.wantKey, item.wantOK)
		}
	}
}

func TestHandlersDoNotRenderStoreErrorsAsInvalidRequest(t *testing.T) {
	srv, _, _ := newWebTestServer(t)
	auth := model.AuthInfo{
		Admin:   model.Admin{Username: "admin", Role: model.RoleAdmin},
		Session: model.Session{CSRFToken: "csrf"},
	}
	cases := []struct {
		name   string
		path   string
		values url.Values
		call   func(http.ResponseWriter, *http.Request, model.AuthInfo)
	}{
		{
			name: "proxy create",
			path: "/settings/proxies",
			values: url.Values{
				"csrf_token": {auth.Session.CSRFToken},
				"name":       {"Broken proxy"},
				"type":       {"http"},
				"address":    {"127.0.0.1:9"},
				"password":   {"secret"},
			},
			call: srv.handleProxyCreate,
		},
		{
			name: "notification channel create",
			path: "/settings/notifications/channels",
			values: url.Values{
				"csrf_token":        {auth.Session.CSRFToken},
				"name":              {"Broken channel"},
				"type":              {"telegram"},
				"telegram_token":    {"123456:token"},
				"telegram_chat_ids": {"1001"},
				"enabled":           {"1"},
			},
			call: srv.handleNotificationChannelCreate,
		},
		{
			name: "monitor create",
			path: "/monitors",
			values: url.Values{
				"csrf_token":        {auth.Session.CSRFToken},
				"type":              {"http"},
				"name":              {"Broken monitor"},
				"url":               {"https://example.com"},
				"method":            {"GET"},
				"expected_status":   {"200-299"},
				"interval":          {"60"},
				"timeout":           {"10"},
				"fail_threshold":    {"2"},
				"recover_threshold": {"1"},
			},
			call: srv.handleMonitorCreate,
		},
	}
	for _, item := range cases {
		request := httptest.NewRequest(http.MethodPost, item.path, strings.NewReader(item.values.Encode()))
		request.Header.Set("Content-Type", "application/x-www-form-urlencoded")
		ctx, cancel := context.WithCancel(request.Context())
		cancel()
		request = request.WithContext(ctx)
		recorder := httptest.NewRecorder()
		item.call(recorder, request, auth)
		body := recorder.Body.String()
		if recorder.Code != http.StatusInternalServerError {
			t.Fatalf("%s status = %d, want 500; body=%s", item.name, recorder.Code, body)
		}
		if !strings.Contains(body, "An internal error occurred.") {
			t.Fatalf("%s missing internal error message: %s", item.name, body)
		}
		if strings.Contains(body, "The request could not be processed.") {
			t.Fatalf("%s rendered store error as invalid request: %s", item.name, body)
		}
	}
}
