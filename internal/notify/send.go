package notify

import (
	"bytes"
	"context"
	"crypto/hmac"
	"crypto/sha256"
	"encoding/base64"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"strconv"
	"strings"
	"time"

	"github.com/fynhq/windwatch/internal/model"
)

func (s *Service) sendTelegramNotification(ctx context.Context, channel model.NotificationChannel, text, dedupeKey, monitorName string, deliverNow bool) error {
	chatIDs := channel.ChatIDs()
	if len(chatIDs) == 0 {
		return errors.New("telegram chat id is not configured")
	}
	if dedupeKey == "" {
		token, err := s.channelSecret(channel)
		if err != nil {
			return err
		}
		return s.sendTelegramText(ctx, channel, token, text)
	}

	token := ""
	tokenResolved := false
	var tokenErr error
	for _, chatID := range chatIDs {
		now := time.Now().UTC()
		claimed, id, err := s.store.ClaimNotificationID(ctx, dedupeKey, string(channel.Type), channel.ID, channel.Name, chatID, text, monitorName, now)
		if err != nil {
			return err
		}
		if !claimed {
			s.log.Info("notification skipped as duplicate", "channel", channel.Type, "channel_id", channel.ID, "target", chatID, "dedupe_key", dedupeKey)
			continue
		}
		entry := model.NotificationLog{
			ID: id, DedupeKey: dedupeKey, Channel: string(channel.Type), ChannelID: channel.ID,
			ChannelName: channel.Name, MonitorName: monitorName, Target: chatID, CreatedAt: now,
		}
		deferred, orderErr := s.deferToEarlierState(ctx, entry)
		if orderErr != nil {
			return orderErr
		}
		if deferred {
			continue
		}
		if !deliverNow {
			if err := s.store.DeferNotification(ctx, dedupeKey, string(channel.Type), channel.ID, chatID, now); err != nil {
				return err
			}
			continue
		}
		if !tokenResolved {
			token, tokenErr = s.channelSecret(channel)
			tokenResolved = true
		}
		if tokenErr != nil {
			s.recordFailure(ctx, entry, permanentError{err: tokenErr})
			continue
		}
		if strings.TrimSpace(token) == "" {
			s.recordFailure(ctx, entry, permanentError{err: errors.New("telegram token is not configured")})
			continue
		}
		client, cleanup, err := s.httpClient(ctx, channel.ProxyID)
		if err != nil {
			s.log.Warn("notification send failed", "channel", channel.Type, "channel_id", channel.ID, "target", chatID, "dedupe_key", dedupeKey, "error", err)
			s.recordFailure(ctx, entry, err)
			continue
		}
		sendErr := s.postTelegram(ctx, client, token, chatID, text)
		cleanup()
		if sendErr != nil {
			s.log.Warn("notification send failed", "channel", channel.Type, "channel_id", channel.ID, "target", chatID, "dedupe_key", dedupeKey, "error", sendErr)
			s.recordFailure(ctx, entry, sendErr)
			continue
		}
		s.markSent(ctx, entry)
	}
	return nil
}

func (s *Service) sendTelegramText(ctx context.Context, channel model.NotificationChannel, token, text string) error {
	if strings.TrimSpace(token) == "" {
		return errors.New("telegram token is not configured")
	}
	chatIDs := channel.ChatIDs()
	if len(chatIDs) == 0 {
		return errors.New("telegram chat id is not configured")
	}
	var firstErr error
	for _, chatID := range chatIDs {
		client, cleanup, err := s.httpClient(ctx, channel.ProxyID)
		if err != nil {
			return err
		}
		sendErr := s.postTelegram(ctx, client, token, chatID, text)
		cleanup()
		if sendErr != nil && firstErr == nil {
			firstErr = sendErr
		}
	}
	return firstErr
}

func (s *Service) postTelegram(ctx context.Context, client *http.Client, token, chatID, text string) error {
	payload := map[string]any{
		"chat_id":                  chatID,
		"text":                     text,
		"disable_web_page_preview": true,
	}
	body, err := json.Marshal(payload)
	if err != nil {
		return permanentError{err: err}
	}
	endpoint := s.telegramBaseURL + "/bot" + token + "/sendMessage"
	request, err := http.NewRequestWithContext(ctx, http.MethodPost, endpoint, bytes.NewReader(body))
	if err != nil {
		return permanentError{err: errors.New("invalid Telegram request")}
	}
	request.Header.Set("Content-Type", "application/json")
	response, err := client.Do(request)
	if err != nil {
		return transportError("telegram request failed", err)
	}
	defer response.Body.Close()
	data, readErr := io.ReadAll(io.LimitReader(response.Body, 64<<10))
	var result struct {
		OK          bool   `json:"ok"`
		Description string `json:"description"`
		Parameters  struct {
			RetryAfter int `json:"retry_after"`
		} `json:"parameters"`
	}
	parseErr := json.Unmarshal(data, &result)
	if response.StatusCode == http.StatusTooManyRequests {
		if result.Parameters.RetryAfter > 0 {
			return retryAfterError{wait: time.Duration(result.Parameters.RetryAfter) * time.Second}
		}
		return fmt.Errorf("telegram returned HTTP %d", response.StatusCode)
	}
	if response.StatusCode >= 500 || response.StatusCode == http.StatusRequestTimeout {
		return fmt.Errorf("telegram returned HTTP %d", response.StatusCode)
	}
	if response.StatusCode < 200 || response.StatusCode >= 300 {
		return permanentError{err: fmt.Errorf("telegram returned HTTP %d", response.StatusCode)}
	}
	if parseErr != nil {
		if readErr != nil {
			return permanentError{err: fmt.Errorf("invalid Telegram response: %w", readErr)}
		}
		return permanentError{err: errors.New("invalid Telegram response")}
	}
	if !result.OK {
		message := result.Description
		if message == "" {
			message = "telegram rejected the message"
		}
		return permanentError{err: errors.New(message)}
	}
	return nil
}

func (s *Service) sendWebhook(ctx context.Context, channel model.NotificationChannel, dedupeKey string, body []byte, monitorName string, deliverNow bool) error {
	if strings.TrimSpace(channel.WebhookURL) == "" {
		return errors.New("webhook URL is not configured")
	}
	target := channel.WebhookRetryTarget()
	now := time.Now().UTC()
	claimed, id, err := s.store.ClaimNotificationID(ctx, dedupeKey, string(channel.Type), channel.ID, channel.Name, target, string(body), monitorName, now)
	if err != nil {
		return err
	}
	if !claimed {
		s.log.Info("notification skipped as duplicate", "channel", channel.Type, "channel_id", channel.ID, "target", target, "dedupe_key", dedupeKey)
		return nil
	}
	entry := model.NotificationLog{
		ID: id, DedupeKey: dedupeKey, Channel: string(channel.Type), ChannelID: channel.ID,
		ChannelName: channel.Name, MonitorName: monitorName, Target: target, CreatedAt: now,
	}
	deferred, orderErr := s.deferToEarlierState(ctx, entry)
	if orderErr != nil {
		return orderErr
	}
	if deferred {
		return nil
	}
	if !deliverNow {
		return s.store.DeferNotification(ctx, dedupeKey, string(channel.Type), channel.ID, target, now)
	}
	sendErr := s.sendWebhookBody(ctx, channel, body)
	if sendErr != nil {
		s.log.Warn("notification send failed", "channel", channel.Type, "channel_id", channel.ID, "target", target, "dedupe_key", dedupeKey, "error", sendErr)
		s.recordFailure(ctx, entry, sendErr)
		return nil
	}
	s.markSent(ctx, entry)
	return nil
}

func (s *Service) sendWebhookBody(ctx context.Context, channel model.NotificationChannel, body []byte) error {
	return s.sendWebhookAttempt(ctx, channel, body)
}

func (s *Service) sendWebhookAttempt(ctx context.Context, channel model.NotificationChannel, body []byte) error {
	if strings.TrimSpace(channel.WebhookURL) == "" {
		return permanentError{err: errors.New("webhook URL is not configured")}
	}
	format := channel.ResolvedWebhookFormat()
	secretValue := ""
	if format != model.WebhookFormatWeCom {
		value, err := s.channelSecret(channel)
		if err != nil {
			return permanentError{err: fmt.Errorf("notification channel secret: %w", err)}
		}
		secretValue = value
	}
	client, cleanup, err := s.httpClient(ctx, channel.ProxyID)
	if err != nil {
		return err
	}
	defer cleanup()
	return s.sendWebhookOnce(ctx, channel, client, format, secretValue, body)
}

func (s *Service) sendWebhookOnce(ctx context.Context, channel model.NotificationChannel, client *http.Client, format model.WebhookFormat, secretValue string, body []byte) error {
	endpoint := channel.WebhookURL
	payload := body
	if secretValue != "" {
		switch format {
		case model.WebhookFormatDingTalk:
			signed, err := dingTalkSignedURL(endpoint, secretValue, time.Now())
			if err != nil {
				return permanentError{err: errors.New("invalid webhook request")}
			}
			endpoint = signed
		case model.WebhookFormatFeishu:
			signed, err := feishuSignedBody(payload, secretValue, time.Now())
			if err != nil {
				return permanentError{err: errors.New("invalid webhook request")}
			}
			payload = signed
		}
	}
	request, err := http.NewRequestWithContext(ctx, http.MethodPost, endpoint, bytes.NewReader(payload))
	if err != nil {
		return permanentError{err: errors.New("invalid webhook request")}
	}
	request.Header.Set("Content-Type", "application/json")
	request.Header.Set("User-Agent", "WindWatch-Notifier")
	if format == model.WebhookFormatGeneric && secretValue != "" {
		mac := hmac.New(sha256.New, []byte(secretValue))
		mac.Write(payload)
		request.Header.Set("X-WindWatch-Signature", "sha256="+hex.EncodeToString(mac.Sum(nil)))
	}
	response, err := client.Do(request)
	if err != nil {
		return transportError("webhook request failed", err)
	}
	defer response.Body.Close()
	responseBody, readErr := io.ReadAll(io.LimitReader(response.Body, 64<<10))
	if response.StatusCode == http.StatusTooManyRequests {
		if delay := parseRetryAfter(response.Header.Get("Retry-After"), time.Now()); delay > 0 {
			return retryAfterError{wait: delay}
		}
		return fmt.Errorf("webhook returned HTTP %d", response.StatusCode)
	}
	if response.StatusCode >= 500 || response.StatusCode == http.StatusRequestTimeout {
		return fmt.Errorf("webhook returned HTTP %d", response.StatusCode)
	}
	if response.StatusCode < 200 || response.StatusCode >= 300 {
		return permanentError{err: fmt.Errorf("webhook returned HTTP %d", response.StatusCode)}
	}
	return webhookResponseError(format, responseBody, readErr)
}

func webhookResponseError(format model.WebhookFormat, body []byte, readErr error) error {
	if format == model.WebhookFormatGeneric {
		return nil
	}
	if readErr != nil {
		return permanentError{err: fmt.Errorf("invalid webhook response: %w", readErr)}
	}
	switch format {
	case model.WebhookFormatDingTalk, model.WebhookFormatWeCom:
		var result struct {
			ErrCode *int   `json:"errcode"`
			ErrMsg  string `json:"errmsg"`
		}
		if err := json.Unmarshal(body, &result); err != nil || result.ErrCode == nil {
			return permanentError{err: errors.New("invalid webhook response")}
		}
		if *result.ErrCode != 0 {
			return permanentError{err: platformError(*result.ErrCode, result.ErrMsg)}
		}
	case model.WebhookFormatFeishu:
		var result struct {
			Code          *int   `json:"code"`
			Msg           string `json:"msg"`
			StatusCode    *int   `json:"StatusCode"`
			StatusMessage string `json:"StatusMessage"`
		}
		if err := json.Unmarshal(body, &result); err != nil {
			return permanentError{err: errors.New("invalid webhook response")}
		}
		code := result.Code
		message := result.Msg
		if code == nil {
			code = result.StatusCode
			message = result.StatusMessage
		}
		if code == nil {
			return permanentError{err: errors.New("invalid webhook response")}
		}
		if *code != 0 {
			return permanentError{err: platformError(*code, message)}
		}
	}
	return nil
}

func platformError(code int, message string) error {
	message = strings.TrimSpace(message)
	if message == "" {
		return fmt.Errorf("webhook returned error code %d", code)
	}
	return fmt.Errorf("webhook returned error code %d: %s", code, message)
}

func dingTalkSignedURL(rawURL, secret string, now time.Time) (string, error) {
	parsed, err := url.Parse(rawURL)
	if err != nil {
		return "", err
	}
	timestamp := strconv.FormatInt(now.UnixMilli(), 10)
	mac := hmac.New(sha256.New, []byte(secret))
	mac.Write([]byte(timestamp + "\n" + secret))
	query := parsed.Query()
	query.Set("timestamp", timestamp)
	query.Set("sign", base64.StdEncoding.EncodeToString(mac.Sum(nil)))
	parsed.RawQuery = query.Encode()
	return parsed.String(), nil
}

func feishuSignedBody(body []byte, secret string, now time.Time) ([]byte, error) {
	var payload map[string]any
	if err := json.Unmarshal(body, &payload); err != nil {
		return nil, err
	}
	timestamp := strconv.FormatInt(now.Unix(), 10)
	mac := hmac.New(sha256.New, []byte(timestamp+"\n"+secret))
	payload["timestamp"] = timestamp
	payload["sign"] = base64.StdEncoding.EncodeToString(mac.Sum(nil))
	return json.Marshal(payload)
}

type webhookPayload struct {
	Version    int            `json:"version"`
	Event      string         `json:"event"`
	Status     string         `json:"status"`
	Monitor    webhookMonitor `json:"monitor"`
	Message    string         `json:"message,omitempty"`
	Text       string         `json:"text"`
	OccurredAt string         `json:"occurred_at"`
	Details    map[string]any `json:"details,omitempty"`
}

type webhookMonitor struct {
	ID     int64  `json:"id"`
	Name   string `json:"name"`
	Type   string `json:"type"`
	Target string `json:"target"`
}

func (s *Service) webhookBody(channel model.NotificationChannel, notification model.Notification, text string) ([]byte, error) {
	switch channel.ResolvedWebhookFormat() {
	case model.WebhookFormatDingTalk, model.WebhookFormatWeCom:
		return json.Marshal(map[string]any{
			"msgtype": "text",
			"text":    map[string]string{"content": text},
		})
	case model.WebhookFormatFeishu:
		return json.Marshal(map[string]any{
			"msg_type": "text",
			"content":  map[string]string{"text": text},
		})
	default:
		return s.genericWebhookBody(notification, text)
	}
}

func (s *Service) genericWebhookBody(notification model.Notification, text string) ([]byte, error) {
	payload := webhookPayload{
		Version: 1,
		Event:   string(notification.Kind),
		Status:  string(notification.Status),
		Monitor: webhookMonitor{
			ID:     notification.MonitorID,
			Name:   notification.MonitorName,
			Type:   string(notification.MonitorType),
			Target: notification.MonitorTarget,
		},
		Message:    notification.Message,
		Text:       text,
		OccurredAt: notification.OccurredAt.UTC().Format(time.RFC3339),
	}
	details := make(map[string]any)
	if notification.Downtime > 0 {
		details["downtime_seconds"] = int(notification.Downtime.Seconds())
	}
	if notification.DowntimeCycles > 0 {
		details["downtime_cycles"] = notification.DowntimeCycles
	}
	if !notification.DowntimeStart.IsZero() {
		details["downtime_started_at"] = notification.DowntimeStart.UTC().Format(time.RFC3339)
	}
	if notification.Reminder > 0 {
		details["reminder"] = true
		details["reminder_number"] = notification.Reminder
		details["reminder_total"] = notification.ReminderTotal
	}
	if notification.Kind == model.EventWarnCert && notification.Cert != nil {
		details["certificate"] = map[string]any{
			"fingerprint":    notification.Cert.Fingerprint,
			"issuer":         notification.Cert.Issuer,
			"not_after":      notification.Cert.NotAfter.UTC().Format(time.RFC3339),
			"days_remaining": int(notification.Cert.NotAfter.Sub(notification.OccurredAt).Hours() / 24),
		}
	}
	if len(details) > 0 {
		payload.Details = details
	}
	return json.Marshal(payload)
}
