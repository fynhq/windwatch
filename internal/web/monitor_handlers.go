package web

import (
	"context"
	"errors"
	"fmt"
	"net/http"
	"strconv"
	"strings"
	"time"

	"github.com/fynhq/windwatch/internal/model"
	"github.com/fynhq/windwatch/internal/scheduler"
	"github.com/fynhq/windwatch/internal/secret"
	"github.com/fynhq/windwatch/internal/store"
)

func longRangeStart(now time.Time, days int) time.Time {
	resolution := time.Duration(store.HalfHourlyResolutionSeconds) * time.Second
	return now.Add(-time.Duration(days) * 24 * time.Hour).Truncate(resolution)
}

type formError struct {
	key string
}

func (e *formError) Error() string {
	return e.key
}

func newFormError(key string) error {
	return &formError{key: key}
}

func formFailureKey(err error) (string, bool) {
	var fieldError *formError
	if errors.As(err, &fieldError) {
		return fieldError.key, true
	}
	switch {
	case errors.Is(err, model.ErrMonitorName):
		return "error.monitorName", true
	case errors.Is(err, model.ErrMonitorType):
		return "error.invalidRequest", true
	case errors.Is(err, model.ErrInterval):
		return "error.interval", true
	case errors.Is(err, model.ErrTimeout):
		return "error.timeout", true
	case errors.Is(err, model.ErrThreshold):
		return "error.threshold", true
	case errors.Is(err, model.ErrReminderCount):
		return "error.reminderCount", true
	case errors.Is(err, model.ErrReminderInterval):
		return "error.reminderInterval", true
	case errors.Is(err, model.ErrHTTPURL):
		return "error.url", true
	case errors.Is(err, model.ErrHTTPMethod):
		return "error.method", true
	case errors.Is(err, model.ErrHTTPStatus):
		return "error.expectedStatus", true
	case errors.Is(err, model.ErrHTTPKeyword):
		return "error.keyword", true
	case errors.Is(err, model.ErrTCPHost):
		return "error.host", true
	case errors.Is(err, model.ErrTCPPort):
		return "error.port", true
	case errors.Is(err, model.ErrDockerContainer):
		return "error.dockerContainer", true
	case errors.Is(err, model.ErrHTTPSCert):
		return "error.certCheck", true
	default:
		return "", false
	}
}

func formErrorKey(err error) string {
	if key, ok := formFailureKey(err); ok {
		return key
	}
	return "error.invalidRequest"
}

func parseFormValues(r *http.Request) monitorFormValues {
	values := monitorFormValues{
		Name:                   strings.TrimSpace(r.PostFormValue("name")),
		Interval:               strings.TrimSpace(r.PostFormValue("interval")),
		Timeout:                strings.TrimSpace(r.PostFormValue("timeout")),
		FailThreshold:          strings.TrimSpace(r.PostFormValue("fail_threshold")),
		RecoverThreshold:       strings.TrimSpace(r.PostFormValue("recover_threshold")),
		ProxyID:                strings.TrimSpace(r.PostFormValue("proxy_id")),
		ChannelIDs:             r.PostForm["notification_channel_ids"],
		WarningReminderCount:   strings.TrimSpace(r.PostFormValue("warning_reminder_count")),
		WarningReminderMinutes: strings.TrimSpace(r.PostFormValue("warning_reminder_interval_minutes")),
		FailureReminderCount:   strings.TrimSpace(r.PostFormValue("failure_reminder_count")),
		FailureReminderMinutes: strings.TrimSpace(r.PostFormValue("failure_reminder_interval_minutes")),
		URL:                    strings.TrimSpace(r.PostFormValue("url")),
		Method:                 strings.TrimSpace(r.PostFormValue("method")),
		ExpectedStatus:         strings.TrimSpace(r.PostFormValue("expected_status")),
		Keyword:                r.PostFormValue("keyword"),
		FollowRedirects:        r.PostFormValue("follow_redirects") != "",
		TLSSkipVerify:          r.PostFormValue("tls_skip_verify") != "",
		CertCheck:              r.PostFormValue("cert_check") != "",
		CertWarnDays:           strings.TrimSpace(r.PostFormValue("cert_warn_days")),
		Host:                   strings.TrimSpace(r.PostFormValue("host")),
		Port:                   strings.TrimSpace(r.PostFormValue("port")),
		DockerContainer:        strings.TrimSpace(r.PostFormValue("docker_container")),
		DockerHealthy:          r.PostFormValue("docker_healthy") != "",
		NotifyEnabled:          true,
	}
	if r.PostForm.Has("notify_enabled") {
		values.NotifyEnabled = r.PostFormValue("notify_enabled") == "1"
	}
	return values
}

func buildMonitorFromValues(monitorType model.MonitorType, values monitorFormValues, base model.Monitor) (model.Monitor, error) {
	if monitorType != model.MonitorTypeHTTP && monitorType != model.MonitorTypeTCP &&
		monitorType != model.MonitorTypeDocker && monitorType != model.MonitorTypePush {
		return model.Monitor{}, newFormError("error.invalidRequest")
	}

	interval, err := strconv.Atoi(values.Interval)
	if err != nil || interval < model.MinIntervalSeconds || interval > model.MaxIntervalSeconds {
		return base, newFormError("error.interval")
	}
	timeout, err := strconv.Atoi(values.Timeout)
	if err != nil || timeout < model.MinTimeoutSeconds || timeout > model.MaxTimeoutSeconds {
		return base, newFormError("error.timeout")
	}
	failThreshold, err := strconv.Atoi(values.FailThreshold)
	if err != nil {
		return base, newFormError("error.threshold")
	}
	recoverThreshold, err := strconv.Atoi(values.RecoverThreshold)
	if err != nil {
		return base, newFormError("error.threshold")
	}
	reminders, err := model.ParseNotificationPolicy(
		values.WarningReminderCount,
		values.WarningReminderMinutes,
		values.FailureReminderCount,
		values.FailureReminderMinutes,
	)
	if err != nil {
		return base, newFormError(formErrorKey(err))
	}

	base.Name = values.Name
	base.Type = monitorType
	base.Interval = time.Duration(interval) * time.Second
	base.Timeout = time.Duration(timeout) * time.Second
	base.FailThreshold = failThreshold
	base.RecoverThreshold = recoverThreshold
	base.Reminders = reminders
	base.NotifyEnabled = values.NotifyEnabled
	base.ProxyID = nil
	base.NotificationChannelIDs = nil
	seenChannels := make(map[int64]struct{}, len(values.ChannelIDs))
	for _, rawID := range values.ChannelIDs {
		channelID, err := strconv.ParseInt(strings.TrimSpace(rawID), 10, 64)
		if err != nil || channelID <= 0 {
			return base, newFormError("error.notificationChannelNotFound")
		}
		if _, exists := seenChannels[channelID]; exists {
			continue
		}
		seenChannels[channelID] = struct{}{}
		base.NotificationChannelIDs = append(base.NotificationChannelIDs, channelID)
	}
	if monitorType == model.MonitorTypeHTTP || monitorType == model.MonitorTypeTCP {
		if values.ProxyID != "" {
			proxyID, err := strconv.ParseInt(values.ProxyID, 10, 64)
			if err != nil || proxyID <= 0 {
				return base, newFormError("error.proxyNotFound")
			}
			base.ProxyID = &proxyID
		}
	}

	switch monitorType {
	case model.MonitorTypeHTTP:
		method := strings.ToUpper(strings.TrimSpace(values.Method))
		if method == "" {
			method = model.DefaultHTTPMethod
		}
		expectedStatus := strings.TrimSpace(values.ExpectedStatus)
		if expectedStatus == "" {
			expectedStatus = model.DefaultExpectedStatus
		}
		certWarnDays := model.DefaultCertWarnDays
		if strings.TrimSpace(values.CertWarnDays) != "" {
			certWarnDays, err = strconv.Atoi(values.CertWarnDays)
			if err != nil || certWarnDays < model.MinCertWarnDays || certWarnDays > model.MaxCertWarnDays {
				return base, newFormError("error.certCheck")
			}
		}
		base.HTTP = &model.HTTPConfig{
			URL:             strings.TrimSpace(values.URL),
			Method:          method,
			ExpectedStatus:  expectedStatus,
			Keyword:         values.Keyword,
			FollowRedirects: values.FollowRedirects,
			TLSSkipVerify:   values.TLSSkipVerify,
			CertCheck:       values.CertCheck,
			CertWarnDays:    certWarnDays,
		}
		base.TCP = nil
		base.Docker = nil
	case model.MonitorTypeTCP:
		port, err := strconv.Atoi(values.Port)
		if err != nil {
			return base, newFormError("error.port")
		}
		base.TCP = &model.TCPConfig{Host: strings.TrimSpace(values.Host), Port: port}
		base.HTTP = nil
		base.Docker = nil
	case model.MonitorTypeDocker:
		base.Docker = &model.DockerConfig{
			Container:      strings.TrimSpace(values.DockerContainer),
			RequireHealthy: values.DockerHealthy,
		}
		base.HTTP = nil
		base.TCP = nil
	case model.MonitorTypePush:
		base.HTTP = nil
		base.TCP = nil
		base.Docker = nil
	}

	if err := base.Validate(); err != nil {
		return base, newFormError(formErrorKey(err))
	}
	return base, nil
}

func (s *Server) handleMonitorNew(w http.ResponseWriter, r *http.Request, auth model.AuthInfo) {
	typeParam := r.URL.Query().Get("type")
	if typeParam == "" {
		data := s.authenticatedPage(r, auth, "monitor.chooseType")
		data.BackURL = "/"
		page := monitorTypesPage{pageData: data}
		s.render(w, "monitor_types", http.StatusOK, page)
		return
	}
	monitorType := model.MonitorType(typeParam)
	if monitorType != model.MonitorTypeHTTP && monitorType != model.MonitorTypeTCP &&
		monitorType != model.MonitorTypeDocker && monitorType != model.MonitorTypePush {
		s.renderError(w, r, http.StatusNotFound, "error.notFound")
		return
	}
	page := s.buildMonitorFormPage(r, auth, 0, monitorType, defaultFormValues(), "")
	proxies, err := s.store.ListProxies(r.Context())
	if err != nil {
		s.renderError(w, r, http.StatusInternalServerError, "error.internal")
		return
	}
	page.Proxies = proxyOptions(proxies)
	if err := s.loadMonitorFormChannels(r, &page, true); err != nil {
		s.renderError(w, r, http.StatusInternalServerError, "error.internal")
		return
	}
	s.render(w, "monitor_form", http.StatusOK, page)
}

func (s *Server) handleMonitorEditForm(w http.ResponseWriter, r *http.Request, auth model.AuthInfo) {
	id, ok := pathID(r)
	if !ok {
		s.renderError(w, r, http.StatusNotFound, "error.monitorNotFound")
		return
	}
	monitor, err := s.store.MonitorByID(r.Context(), id)
	if errors.Is(err, store.ErrNotFound) {
		s.renderError(w, r, http.StatusNotFound, "error.monitorNotFound")
		return
	}
	if err != nil {
		s.log.Error("load monitor for edit", "monitor_id", id, "error", err)
		s.renderError(w, r, http.StatusInternalServerError, "error.internal")
		return
	}
	page := s.buildMonitorFormPage(r, auth, monitor.ID, monitor.Type, formValuesFromMonitor(monitor), "")
	proxies, err := s.store.ListProxies(r.Context())
	if err != nil {
		s.renderError(w, r, http.StatusInternalServerError, "error.internal")
		return
	}
	page.Proxies = proxyOptions(proxies)
	if err := s.loadMonitorFormChannels(r, &page, false); err != nil {
		s.renderError(w, r, http.StatusInternalServerError, "error.internal")
		return
	}
	s.render(w, "monitor_form", http.StatusOK, page)
}

func (s *Server) handleMonitorCreate(w http.ResponseWriter, r *http.Request, auth model.AuthInfo) {
	if !s.authorizedPost(w, r, auth) {
		return
	}
	monitorType := model.MonitorType(r.PostFormValue("type"))
	if monitorType != model.MonitorTypeHTTP && monitorType != model.MonitorTypeTCP &&
		monitorType != model.MonitorTypeDocker && monitorType != model.MonitorTypePush {
		s.renderError(w, r, http.StatusBadRequest, "error.invalidRequest")
		return
	}
	values := parseFormValues(r)
	base := model.Monitor{Enabled: true, NotifyEnabled: true}
	monitor, err := buildMonitorFromValues(monitorType, values, base)
	if err != nil {
		s.renderMonitorFormFailure(w, r, auth, 0, monitorType, values, err, "create monitor")
		return
	}
	if err := s.validateProxySelection(r, monitor); err != nil {
		s.renderMonitorFormFailure(w, r, auth, 0, monitorType, values, err, "validate monitor proxy")
		return
	}
	if err := s.validateNotificationChannelSelection(r, monitor); err != nil {
		s.renderMonitorFormFailure(w, r, auth, 0, monitorType, values, err, "validate monitor notification channels")
		return
	}
	var id int64
	if monitor.Type == model.MonitorTypePush {
		token, tokenErr := s.generatePushToken()
		if tokenErr != nil {
			s.log.Error("create push token", "error", tokenErr)
			s.renderError(w, r, http.StatusInternalServerError, "error.internal")
			return
		}
		id, err = s.store.CreateMonitorWithPushToken(r.Context(), monitor, token, s.now().UTC())
	} else {
		id, err = s.store.CreateMonitor(r.Context(), monitor, s.now().UTC())
	}
	if err != nil {
		if errors.Is(err, store.ErrMonitorLimit) {
			s.renderMonitorFormError(w, r, auth, 0, monitorType, values, "error.monitorLimit")
			return
		}
		s.log.Error("create monitor", "error", err)
		s.renderError(w, r, http.StatusInternalServerError, "error.internal")
		return
	}
	notice := "monitor_created"
	if err := s.scheduler.Reload(id); err != nil {
		s.log.Error("reload scheduler after create", "monitor_id", id, "error", err)
		notice = "scheduler_reload_failed"
	}
	http.Redirect(w, r, fmt.Sprintf("/monitors/%d?notice=%s", id, notice), http.StatusSeeOther)
}

func (s *Server) generatePushToken() (string, error) {
	return secret.RandomToken(32)
}

func (s *Server) handleMonitorPushToken(w http.ResponseWriter, r *http.Request, auth model.AuthInfo) {
	id, ok := pathID(r)
	if !ok {
		s.renderError(w, r, http.StatusNotFound, "error.monitorNotFound")
		return
	}
	if !s.authorizedPost(w, r, auth) {
		return
	}
	monitor, err := s.store.MonitorConfigByID(r.Context(), id)
	if errors.Is(err, store.ErrNotFound) {
		s.renderError(w, r, http.StatusNotFound, "error.monitorNotFound")
		return
	}
	if err != nil {
		s.renderError(w, r, http.StatusInternalServerError, "error.internal")
		return
	}
	if monitor.Type != model.MonitorTypePush {
		s.renderError(w, r, http.StatusBadRequest, "error.invalidRequest")
		return
	}
	token, err := s.generatePushToken()
	if err != nil {
		s.log.Error("regenerate push token", "monitor_id", id, "error", err)
		s.renderError(w, r, http.StatusInternalServerError, "error.internal")
		return
	}
	if err := s.store.ReplacePushToken(r.Context(), id, token, s.now().UTC()); err != nil {
		s.log.Error("replace push token", "monitor_id", id, "error", err)
		s.renderError(w, r, http.StatusInternalServerError, "error.internal")
		return
	}
	notice := "push_token_regenerated"
	if err := s.scheduler.Reload(id); err != nil {
		s.log.Error("reload scheduler after push token", "monitor_id", id, "error", err)
		notice = "scheduler_reload_failed"
	}
	http.Redirect(w, r, fmt.Sprintf("/monitors/%d?notice=%s", id, notice), http.StatusSeeOther)
}

func (s *Server) validateProxySelection(r *http.Request, monitor model.Monitor) error {
	if monitor.ProxyID == nil {
		return nil
	}
	if _, err := s.store.ProxyByID(r.Context(), *monitor.ProxyID); errors.Is(err, store.ErrNotFound) {
		return newFormError("error.proxyNotFound")
	} else if err != nil {
		return err
	}
	return nil
}

func (s *Server) validateNotificationChannelSelection(r *http.Request, monitor model.Monitor) error {
	for _, channelID := range monitor.NotificationChannelIDs {
		if _, err := s.store.NotificationChannelByID(r.Context(), channelID); errors.Is(err, store.ErrNotFound) {
			return newFormError("error.notificationChannelNotFound")
		} else if err != nil {
			return err
		}
	}
	return nil
}

func (s *Server) renderMonitorFormFailure(w http.ResponseWriter, r *http.Request, auth model.AuthInfo, monitorID int64, monitorType model.MonitorType, values monitorFormValues, err error, action string) {
	if key, ok := formFailureKey(err); ok {
		s.renderMonitorFormError(w, r, auth, monitorID, monitorType, values, key)
		return
	}
	s.log.Error(action, "monitor_id", monitorID, "error", err)
	s.renderError(w, r, http.StatusInternalServerError, "error.internal")
}

func (s *Server) renderMonitorFormError(w http.ResponseWriter, r *http.Request, auth model.AuthInfo, monitorID int64, monitorType model.MonitorType, values monitorFormValues, errorKey string) {
	page := s.buildMonitorFormPage(r, auth, monitorID, monitorType, values, errorKey)
	proxies, err := s.store.ListProxies(r.Context())
	if err != nil {
		s.renderError(w, r, http.StatusInternalServerError, "error.internal")
		return
	}
	page.Proxies = proxyOptions(proxies)
	if err := s.loadMonitorFormChannels(r, &page, false); err != nil {
		s.renderError(w, r, http.StatusInternalServerError, "error.internal")
		return
	}
	s.render(w, "monitor_form", http.StatusBadRequest, page)
}

func (s *Server) loadMonitorFormChannels(r *http.Request, page *monitorFormPage, defaultAll bool) error {
	channels, err := s.store.ListNotificationChannels(r.Context())
	if err != nil {
		return err
	}
	selected := make(map[int64]struct{}, len(page.Values.ChannelIDs))
	for _, rawID := range page.Values.ChannelIDs {
		if id, err := strconv.ParseInt(rawID, 10, 64); err == nil {
			selected[id] = struct{}{}
		}
	}
	applyDefaults := defaultAll && len(selected) == 0
	options := make([]notificationChannelOption, 0, len(channels))
	selectedIDs := make([]string, 0, len(channels))
	for _, channel := range channels {
		_, isSelected := selected[channel.ID]
		if applyDefaults && channel.Enabled {
			isSelected = true
		}
		if isSelected {
			selectedIDs = append(selectedIDs, strconv.FormatInt(channel.ID, 10))
		}
		options = append(options, notificationChannelOption{
			ID:        channel.ID,
			Name:      channel.Name,
			TypeLabel: notificationChannelTypeLabel(page.I18n, channel.Type),
			Enabled:   channel.Enabled,
			Selected:  isSelected,
		})
	}
	page.Channels = options
	if applyDefaults {
		page.Values.ChannelIDs = selectedIDs
	}
	return nil
}

func (s *Server) handleMonitorUpdate(w http.ResponseWriter, r *http.Request, auth model.AuthInfo) {
	id, ok := pathID(r)
	if !ok {
		s.renderError(w, r, http.StatusNotFound, "error.monitorNotFound")
		return
	}
	if !s.authorizedPost(w, r, auth) {
		return
	}
	existing, err := s.store.MonitorConfigByID(r.Context(), id)
	if errors.Is(err, store.ErrNotFound) {
		s.renderError(w, r, http.StatusNotFound, "error.monitorNotFound")
		return
	}
	if err != nil {
		s.log.Error("load monitor for update", "monitor_id", id, "error", err)
		s.renderError(w, r, http.StatusInternalServerError, "error.internal")
		return
	}
	values := parseFormValues(r)
	monitor, err := buildMonitorFromValues(existing.Type, values, existing)
	if err != nil {
		s.renderMonitorFormFailure(w, r, auth, id, existing.Type, values, err, "update monitor")
		return
	}
	if err := s.validateProxySelection(r, monitor); err != nil {
		s.renderMonitorFormFailure(w, r, auth, id, existing.Type, values, err, "validate monitor proxy")
		return
	}
	if err := s.validateNotificationChannelSelection(r, monitor); err != nil {
		s.renderMonitorFormFailure(w, r, auth, id, existing.Type, values, err, "validate monitor notification channels")
		return
	}
	if err := s.store.UpdateMonitor(r.Context(), monitor, s.now().UTC()); err != nil {
		s.log.Error("update monitor", "monitor_id", id, "error", err)
		s.renderError(w, r, http.StatusInternalServerError, "error.internal")
		return
	}
	notice := "monitor_updated"
	if err := s.scheduler.Reload(id); err != nil {
		s.log.Error("reload scheduler after update", "monitor_id", id, "error", err)
		notice = "scheduler_reload_failed"
	}
	http.Redirect(w, r, fmt.Sprintf("/monitors/%d?notice=%s", id, notice), http.StatusSeeOther)
}

func (s *Server) handleMonitorCheck(w http.ResponseWriter, r *http.Request, auth model.AuthInfo) {
	id, ok := pathID(r)
	if !ok {
		s.renderError(w, r, http.StatusNotFound, "error.monitorNotFound")
		return
	}
	if !s.authorizedPost(w, r, auth) {
		return
	}
	monitor, err := s.store.MonitorConfigByID(r.Context(), id)
	if errors.Is(err, store.ErrNotFound) {
		s.renderError(w, r, http.StatusNotFound, "error.monitorNotFound")
		return
	} else if err != nil {
		s.renderError(w, r, http.StatusInternalServerError, "error.internal")
		return
	}
	if !monitor.Enabled {
		http.Redirect(w, r, fmt.Sprintf("/monitors/%d?notice=check_paused", id), http.StatusSeeOther)
		return
	}

	notice := "check_started"
	if err := s.scheduler.CheckNow(id); err != nil {
		if errors.Is(err, scheduler.ErrCheckRunning) {
			notice = "check_running"
		} else {
			s.log.Error("start manual check", "monitor_id", id, "error", err)
			notice = "check_failed"
		}
	}
	http.Redirect(w, r, fmt.Sprintf("/monitors/%d?notice=%s", id, notice), http.StatusSeeOther)
}

func (s *Server) handleMonitorToggle(w http.ResponseWriter, r *http.Request, auth model.AuthInfo) {
	id, ok := pathID(r)
	if !ok {
		s.renderError(w, r, http.StatusNotFound, "error.monitorNotFound")
		return
	}
	if !s.authorizedPost(w, r, auth) {
		return
	}
	monitor, err := s.store.MonitorConfigByID(r.Context(), id)
	if errors.Is(err, store.ErrNotFound) {
		s.renderError(w, r, http.StatusNotFound, "error.monitorNotFound")
		return
	}
	if err != nil {
		s.renderError(w, r, http.StatusInternalServerError, "error.internal")
		return
	}

	enabled := !monitor.Enabled
	if err := s.scheduler.SetMonitorEnabled(r.Context(), id, enabled); err != nil {
		if errors.Is(err, scheduler.ErrReloadFailed) {
			s.log.Warn("toggle applied but scheduler reload failed", "monitor_id", id, "error", err)
			http.Redirect(w, r, fmt.Sprintf("/monitors/%d?notice=scheduler_reload_failed", id), http.StatusSeeOther)
			return
		}
		s.log.Error("toggle monitor", "monitor_id", id, "error", err)
		s.renderError(w, r, http.StatusInternalServerError, "error.internal")
		return
	}
	notice := "monitor_paused"
	if enabled {
		notice = "monitor_resumed"
	}
	http.Redirect(w, r, fmt.Sprintf("/monitors/%d?notice=%s", id, notice), http.StatusSeeOther)
}

func (s *Server) handleMonitorDelete(w http.ResponseWriter, r *http.Request, auth model.AuthInfo) {
	id, ok := pathID(r)
	if !ok {
		s.renderError(w, r, http.StatusNotFound, "error.monitorNotFound")
		return
	}
	if !s.authorizedPost(w, r, auth) {
		return
	}
	if err := s.store.DeleteMonitor(r.Context(), id); errors.Is(err, store.ErrNotFound) {
		s.renderError(w, r, http.StatusNotFound, "error.monitorNotFound")
		return
	} else if err != nil {
		s.log.Error("delete monitor", "monitor_id", id, "error", err)
		s.renderError(w, r, http.StatusInternalServerError, "error.internal")
		return
	}
	cleanupCtx, cancelCleanup := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancelCleanup()
	s.settingsWriteMu.Lock()
	if err := s.store.PrunePublicStatusMonitorIDs(cleanupCtx, s.now().UTC()); err != nil {
		s.log.Warn("prune public status monitor ids after delete", "monitor_id", id, "error", err)
	} else {
		s.invalidateSettings()
	}
	s.settingsWriteMu.Unlock()
	s.scheduler.Remove(id)
	http.Redirect(w, r, "/?notice=monitor_deleted", http.StatusSeeOther)
}

func (s *Server) buildMonitorFormPage(r *http.Request, auth model.AuthInfo, monitorID int64, monitorType model.MonitorType, values monitorFormValues, errorKey string) monitorFormPage {
	titleKey := "monitor.newTitle"
	if monitorID > 0 {
		titleKey = "monitor.editTitle"
	} else {
		switch monitorType {
		case model.MonitorTypeHTTP:
			titleKey = "monitor.newHTTP"
		case model.MonitorTypeTCP:
			titleKey = "monitor.newTCP"
		case model.MonitorTypeDocker:
			titleKey = "monitor.newDocker"
		case model.MonitorTypePush:
			titleKey = "monitor.newPush"
		}
	}
	data := s.authenticatedPage(r, auth, titleKey)
	if errorKey != "" {
		data.Error = data.I18n.T(errorKey)
	}

	action := "/monitors"
	cancelURL := "/monitors/new"
	if monitorID > 0 {
		action = fmt.Sprintf("/monitors/%d", monitorID)
		cancelURL = fmt.Sprintf("/monitors/%d", monitorID)
	}
	data.BackURL = cancelURL
	return monitorFormPage{
		pageData:   data,
		IsEdit:     monitorID > 0,
		Type:       monitorType,
		TypeShort:  monitorTypeShortLabel(data.I18n, monitorType),
		Action:     action,
		CancelURL:  cancelURL,
		Values:     values,
		ShowHTTP:   monitorType == model.MonitorTypeHTTP,
		ShowTCP:    monitorType == model.MonitorTypeTCP,
		ShowDocker: monitorType == model.MonitorTypeDocker,
		ShowPush:   monitorType == model.MonitorTypePush,
		ShowProxy:  monitorType == model.MonitorTypeHTTP || monitorType == model.MonitorTypeTCP,
	}
}
