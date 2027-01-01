package web

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"strconv"
	"strings"
	"time"

	"github.com/fynhq/windwatch/internal/model"
	"github.com/fynhq/windwatch/internal/store"
)

type notificationChannelFormValues struct {
	Name            string
	Type            model.NotificationChannelType
	Language        string
	TelegramChatIDs string
	TelegramToken   string
	WebhookURL      string
	WebhookFormat   model.WebhookFormat
	WebhookSecret   string
	Enabled         bool
	ProxyID         string
}

type notificationChannelRow struct {
	ID            int64
	Name          string
	TypeLabel     string
	LanguageLabel string
	Target        string
	ProxyName     string
	StatusLabel   string
	StatusClass   string
}

type notificationLogRow struct {
	Channel     string
	Method      string
	Monitor     string
	Reason      string
	Status      string
	StatusClass string
	Time        string
	Error       string
	Payload     string
}

type notificationSettingsPage struct {
	pageData
	Proxies                  []proxyOption
	Channels                 []notificationChannelRow
	ChannelForm              notificationChannelFormValues
	ChannelFormOpen          bool
	ChannelFormEdit          bool
	ChannelFormAction        string
	ChannelSecretConfigured  bool
	ChannelWebhookConfigured bool
}

type logSettingsPage struct {
	pageData
	NotificationLogs []notificationLogRow
}

var notificationStatusKeys = map[string]string{
	"pending": "notification.status.pending",
	"sent":    "notification.status.sent",
	"failed":  "notification.status.failed",
}

func notificationReasonKey(kind, dedupeKey string) string {
	switch model.NotificationReason(kind, dedupeKey) {
	case model.NotificationReasonRecovery:
		return "notification.reason.recovery"
	case model.NotificationReasonDown:
		return "notification.reason.down"
	case model.NotificationReasonWarning:
		return "notification.reason.warning"
	default:
		return ""
	}
}

func (s *Server) loadNotificationSettingsPage(r *http.Request, auth model.AuthInfo) (notificationSettingsPage, error) {
	base := s.newSettingsSectionPage(r, auth, "notifications")
	channels, err := s.store.ListNotificationChannels(r.Context())
	if err != nil {
		return notificationSettingsPage{}, err
	}
	proxies, err := s.store.ListProxies(r.Context())
	if err != nil {
		return notificationSettingsPage{}, err
	}
	proxyNames := make(map[int64]string, len(proxies))
	for _, proxy := range proxies {
		proxyNames[proxy.ID] = proxy.Name
	}
	channelRows := make([]notificationChannelRow, 0, len(channels))
	for _, channel := range channels {
		proxyName := ""
		if channel.ProxyID != nil {
			proxyName = proxyNames[*channel.ProxyID]
		}
		row := notificationChannelRow{
			ID:            channel.ID,
			Name:          channel.Name,
			TypeLabel:     notificationChannelTypeLabel(base.I18n, channel.Type),
			LanguageLabel: notificationLanguageLabel(base.I18n, channel.ResolvedLanguage()),
			Target:        channel.NotificationTarget(),
			ProxyName:     proxyName,
			StatusLabel:   base.I18n.T("notification.disabled"),
			StatusClass:   "status-paused",
		}
		if channel.Type == model.NotificationChannelWebhook && channel.ResolvedWebhookFormat() != model.WebhookFormatGeneric {
			row.TypeLabel += " · " + notificationWebhookFormatLabel(base.I18n, channel.ResolvedWebhookFormat())
		}
		if channel.Enabled {
			row.StatusLabel = base.I18n.T("notification.enabled")
			row.StatusClass = "status-up"
		}
		channelRows = append(channelRows, row)
	}
	return notificationSettingsPage{
		pageData: base,
		Proxies:  proxyOptions(proxies),
		Channels: channelRows,
		ChannelForm: notificationChannelFormValues{
			Type:          model.NotificationChannelTelegram,
			Language:      model.NotificationLanguageZH,
			WebhookFormat: model.WebhookFormatGeneric,
			Enabled:       true,
		},
		ChannelFormAction: "/settings/notifications/channels",
	}, nil
}

func (s *Server) loadLogSettingsPage(r *http.Request, auth model.AuthInfo) (logSettingsPage, error) {
	base := s.newSettingsSectionPage(r, auth, "logs")
	logs, err := s.store.RecentNotifications(r.Context(), 100)
	if err != nil {
		return logSettingsPage{}, err
	}
	logRows := make([]notificationLogRow, 0, len(logs))
	for _, entry := range logs {
		status := entry.Status
		if key, ok := notificationStatusKeys[entry.Status]; ok {
			status = base.I18n.T(key)
		}
		reason := ""
		if key := notificationReasonKey(entry.Kind, entry.DedupeKey); key != "" {
			reason = base.I18n.T(key)
		}
		payload := entry.Payload
		if entry.Channel == string(model.NotificationChannelWebhook) {
			payload = prettyNotificationPayload(payload)
		}
		statusClass := "status-pending"
		switch entry.Status {
		case "sent":
			statusClass = "status-up"
		case "failed":
			statusClass = "status-down"
		}
		logRows = append(logRows, notificationLogRow{
			Channel:     entry.ChannelName,
			Method:      notificationChannelTypeLabel(base.I18n, model.NotificationChannelType(entry.Channel)),
			Monitor:     entry.MonitorName,
			Reason:      reason,
			Status:      status,
			StatusClass: statusClass,
			Time:        formatTime(base.I18n, entry.CreatedAt, base.Location),
			Error:       entry.Error,
			Payload:     payload,
		})
	}
	return logSettingsPage{pageData: base, NotificationLogs: logRows}, nil
}

func (s *Server) handleNotificationTest(w http.ResponseWriter, r *http.Request, auth model.AuthInfo) {
	if !s.authorizedPost(w, r, auth) {
		return
	}
	id, ok := pathID(r)
	if !ok {
		s.renderError(w, r, http.StatusNotFound, "error.notificationChannelNotFound")
		return
	}
	notice := "notification_channel_test_failed"
	ctx, cancel := context.WithTimeout(r.Context(), 20*time.Second)
	defer cancel()
	if err := s.notifier.Test(ctx, id); err == nil {
		notice = "notification_channel_test_sent"
	} else {
		s.log.Warn("notification test failed", "channel_id", id, "error", err)
	}
	http.Redirect(w, r, "/settings/notifications?notice="+notice, http.StatusSeeOther)
}

func parseNotificationChannelForm(r *http.Request) notificationChannelFormValues {
	channelType := model.NotificationChannelType(strings.TrimSpace(r.PostFormValue("type")))
	if channelType == "" {
		channelType = model.NotificationChannelTelegram
	}
	language := strings.TrimSpace(r.PostFormValue("language"))
	format := model.WebhookFormat(strings.TrimSpace(r.PostFormValue("webhook_format")))
	if format == "" {
		format = model.WebhookFormatGeneric
	}
	return notificationChannelFormValues{
		Name:            strings.TrimSpace(r.PostFormValue("name")),
		Type:            channelType,
		Language:        language,
		TelegramChatIDs: strings.TrimSpace(r.PostFormValue("telegram_chat_ids")),
		TelegramToken:   strings.TrimSpace(r.PostFormValue("telegram_token")),
		WebhookURL:      strings.TrimSpace(r.PostFormValue("webhook_url")),
		WebhookFormat:   format,
		WebhookSecret:   strings.TrimSpace(r.PostFormValue("webhook_secret")),
		Enabled:         r.PostFormValue("enabled") == "1",
		ProxyID:         strings.TrimSpace(r.PostFormValue("proxy_id")),
	}
}

func channelFormValues(channel model.NotificationChannel) notificationChannelFormValues {
	return notificationChannelFormValues{
		Name:            channel.Name,
		Type:            channel.Type,
		Language:        channel.ResolvedLanguage(),
		TelegramChatIDs: channel.TelegramChatIDs,
		WebhookURL:      "",
		WebhookFormat:   channel.ResolvedWebhookFormat(),
		Enabled:         channel.Enabled,
		ProxyID:         channel.ProxyIDString(),
	}
}

func (s *Server) handleNotificationChannelCreate(w http.ResponseWriter, r *http.Request, auth model.AuthInfo) {
	if !s.authorizedPost(w, r, auth) {
		return
	}
	values := parseNotificationChannelForm(r)
	channel, secretValue, err := s.notificationChannelFromValues(r, values, nil)
	if err != nil {
		s.renderChannelFormFailure(w, r, auth, values, 0, err, "create notification channel")
		return
	}
	secret := ""
	if secretValue != nil {
		secret = *secretValue
	}
	if _, err := s.store.CreateNotificationChannelWithAutoLink(r.Context(), channel, secret, s.now().UTC()); err != nil {
		if errors.Is(err, store.ErrNotificationChannelNameTaken) {
			s.renderChannelSettingsError(w, r, auth, values, 0, "error.notificationChannelNameTaken")
			return
		}
		s.log.Error("create notification channel", "error", err)
		s.renderError(w, r, http.StatusInternalServerError, "error.internal")
		return
	}
	http.Redirect(w, r, "/settings/notifications?notice=notification_channel_created", http.StatusSeeOther)
}

func (s *Server) handleNotificationChannelUpdate(w http.ResponseWriter, r *http.Request, auth model.AuthInfo) {
	id, ok := pathID(r)
	if !ok {
		s.renderError(w, r, http.StatusNotFound, "error.notificationChannelNotFound")
		return
	}
	if !s.authorizedPost(w, r, auth) {
		return
	}
	existing, err := s.store.NotificationChannelByID(r.Context(), id)
	if errors.Is(err, store.ErrNotFound) {
		s.renderError(w, r, http.StatusNotFound, "error.notificationChannelNotFound")
		return
	}
	if err != nil {
		s.renderError(w, r, http.StatusInternalServerError, "error.internal")
		return
	}
	values := parseNotificationChannelForm(r)
	channel, secretValue, err := s.notificationChannelFromValues(r, values, &existing)
	if err != nil {
		s.renderChannelFormFailure(w, r, auth, values, id, err, "update notification channel")
		return
	}
	if err := s.store.UpdateNotificationChannel(r.Context(), channel, secretValue, s.now().UTC()); err != nil {
		switch {
		case errors.Is(err, store.ErrNotificationChannelNameTaken):
			s.renderChannelSettingsError(w, r, auth, values, id, "error.notificationChannelNameTaken")
		case errors.Is(err, store.ErrNotFound):
			s.renderError(w, r, http.StatusNotFound, "error.notificationChannelNotFound")
		default:
			s.log.Error("update notification channel", "error", err)
			s.renderError(w, r, http.StatusInternalServerError, "error.internal")
		}
		return
	}
	http.Redirect(w, r, "/settings/notifications?notice=notification_channel_updated", http.StatusSeeOther)
}

func (s *Server) handleNotificationChannelDelete(w http.ResponseWriter, r *http.Request, auth model.AuthInfo) {
	id, ok := pathID(r)
	if !ok {
		s.renderError(w, r, http.StatusNotFound, "error.notificationChannelNotFound")
		return
	}
	if !s.authorizedPost(w, r, auth) {
		return
	}
	if err := s.store.DeleteNotificationChannel(r.Context(), id); err != nil && !errors.Is(err, store.ErrNotFound) {
		s.log.Error("delete notification channel", "error", err)
		s.renderError(w, r, http.StatusInternalServerError, "error.internal")
		return
	}
	http.Redirect(w, r, "/settings/notifications?notice=notification_channel_deleted", http.StatusSeeOther)
}

func (s *Server) notificationChannelFromValues(r *http.Request, values notificationChannelFormValues, existing *model.NotificationChannel) (model.NotificationChannel, *string, error) {
	channel := model.NotificationChannel{
		Name:            values.Name,
		Type:            values.Type,
		Language:        values.Language,
		Enabled:         values.Enabled,
		TelegramChatIDs: values.TelegramChatIDs,
		WebhookURL:      values.WebhookURL,
		WebhookFormat:   values.WebhookFormat,
	}
	if existing != nil {
		channel.ID = existing.ID
		channel.CreatedAt = existing.CreatedAt
		channel.SecretEnc = existing.SecretEnc
		if channel.Type == model.NotificationChannelWebhook && existing.Type == model.NotificationChannelWebhook && strings.TrimSpace(channel.WebhookURL) == "" {
			channel.WebhookURL = existing.WebhookURL
		}
	}
	var secretValue *string
	switch channel.Type {
	case model.NotificationChannelTelegram:
		if values.TelegramToken != "" {
			value := values.TelegramToken
			secretValue = &value
		} else if existing == nil || existing.Type != model.NotificationChannelTelegram || existing.SecretEnc == "" {
			return model.NotificationChannel{}, nil, newFormError("error.notificationChannelToken")
		}
	case model.NotificationChannelWebhook:
		empty := ""
		if channel.ResolvedWebhookFormat() == model.WebhookFormatWeCom {
			secretValue = &empty
		} else if values.WebhookSecret != "" {
			value := values.WebhookSecret
			secretValue = &value
		} else if existing != nil && existing.Type == model.NotificationChannelWebhook && existing.ResolvedWebhookFormat() == channel.ResolvedWebhookFormat() {
			secretValue = nil
		} else if existing != nil {
			secretValue = &empty
		}
	}
	if values.ProxyID != "" {
		proxyID, err := strconv.ParseInt(values.ProxyID, 10, 64)
		if err != nil || proxyID <= 0 {
			return model.NotificationChannel{}, nil, newFormError("error.proxyNotFound")
		}
		if _, err := s.store.ProxyByID(r.Context(), proxyID); err != nil {
			if errors.Is(err, store.ErrNotFound) {
				return model.NotificationChannel{}, nil, newFormError("error.proxyNotFound")
			}
			return model.NotificationChannel{}, nil, err
		}
		channel.ProxyID = &proxyID
	}
	if err := channel.Validate(); err != nil {
		return model.NotificationChannel{}, nil, newFormError(channelValidationKey(err))
	}
	return channel, secretValue, nil
}

func channelValidationKey(err error) string {
	switch {
	case errors.Is(err, model.ErrChannelName):
		return "error.notificationChannelName"
	case errors.Is(err, model.ErrChannelType):
		return "error.notificationChannelType"
	case errors.Is(err, model.ErrChannelLanguage):
		return "error.notificationChannelLanguage"
	case errors.Is(err, model.ErrChannelChatIDs):
		return "error.notificationChannelChatIDs"
	case errors.Is(err, model.ErrChannelWebhookURL):
		return "error.webhookURL"
	case errors.Is(err, model.ErrChannelWebhookFormat):
		return "error.notificationChannelWebhookFormat"
	default:
		return "error.invalidRequest"
	}
}

func (s *Server) renderChannelFormFailure(w http.ResponseWriter, r *http.Request, auth model.AuthInfo, values notificationChannelFormValues, editingID int64, err error, action string) {
	if key, ok := formFailureKey(err); ok {
		s.renderChannelSettingsError(w, r, auth, values, editingID, key)
		return
	}
	s.log.Error(action, "channel_id", editingID, "error", err)
	s.renderError(w, r, http.StatusInternalServerError, "error.internal")
}

func (s *Server) renderChannelSettingsError(w http.ResponseWriter, r *http.Request, auth model.AuthInfo, values notificationChannelFormValues, editingID int64, errorKey string) {
	page, err := s.loadNotificationSettingsPage(r, auth)
	if err != nil {
		s.renderError(w, r, http.StatusInternalServerError, "error.internal")
		return
	}
	page.ChannelFormOpen = true
	values.WebhookURL = ""
	page.ChannelForm = values
	page.ChannelFormEdit = editingID > 0
	if editingID > 0 {
		page.ChannelFormAction = "/settings/notifications/channels/" + strconv.FormatInt(editingID, 10)
		if existing, err := s.store.NotificationChannelByID(r.Context(), editingID); err == nil {
			page.ChannelSecretConfigured = existing.SecretEnc != ""
			page.ChannelWebhookConfigured = existing.WebhookURL != ""
		}
	}
	page.Error = page.I18n.T(errorKey)
	s.render(w, "settings_notifications", http.StatusBadRequest, page)
}

func notificationChannelTypeLabel(translator interface{ T(string) string }, channelType model.NotificationChannelType) string {
	switch channelType {
	case model.NotificationChannelTelegram:
		return translator.T("notification.telegram")
	case model.NotificationChannelWebhook:
		return translator.T("notification.webhook")
	default:
		return string(channelType)
	}
}

func notificationWebhookFormatLabel(translator interface{ T(string) string }, format model.WebhookFormat) string {
	switch format {
	case model.WebhookFormatDingTalk:
		return translator.T("notification.webhookFormatDingTalk")
	case model.WebhookFormatWeCom:
		return translator.T("notification.webhookFormatWeCom")
	case model.WebhookFormatFeishu:
		return translator.T("notification.webhookFormatFeishu")
	default:
		return translator.T("notification.webhookFormatGeneric")
	}
}

func notificationLanguageLabel(translator interface{ T(string) string }, language string) string {
	if language == model.NotificationLanguageEN {
		return translator.T("language.en")
	}
	return translator.T("language.zhCN")
}

func prettyNotificationPayload(payload string) string {
	trimmed := strings.TrimSpace(payload)
	if trimmed == "" || !json.Valid([]byte(trimmed)) {
		return payload
	}
	var formatted bytes.Buffer
	if err := json.Indent(&formatted, []byte(trimmed), "", "  "); err != nil {
		return payload
	}
	return formatted.String()
}
