package notify

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"net/http"
	"net/url"
	"runtime/debug"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/fynhq/windwatch/internal/i18n"
	"github.com/fynhq/windwatch/internal/model"
	outboundproxy "github.com/fynhq/windwatch/internal/proxy"
	"github.com/fynhq/windwatch/internal/secret"
	"github.com/fynhq/windwatch/internal/store"
)

const (
	maxRetryAfter = 30 * time.Second
)

type Service struct {
	store           *store.Store
	cipher          *secret.Cipher
	catalogs        *i18n.Catalogs
	log             *slog.Logger
	wake            chan struct{}
	deliveryWake    chan struct{}
	recoveryDone    chan struct{}
	recoveryCutoff  int64
	wg              sync.WaitGroup
	telegramBaseURL string

	retrySchedule    func(completed int) time.Duration
	retryMaxAge      time.Duration
	retryMaxAttempts int
	retryInterval    time.Duration
	retryBatchSize   int
}

func New(st *store.Store, cipher *secret.Cipher, catalogs *i18n.Catalogs, logger *slog.Logger) *Service {
	if logger == nil {
		logger = slog.Default()
	}
	return &Service{
		store:            st,
		cipher:           cipher,
		catalogs:         catalogs,
		log:              logger,
		wake:             make(chan struct{}, 1),
		deliveryWake:     make(chan struct{}, 1),
		recoveryDone:     make(chan struct{}),
		telegramBaseURL:  "https://api.telegram.org",
		retrySchedule:    defaultRetryDelay,
		retryMaxAge:      time.Hour,
		retryMaxAttempts: 24,
		retryInterval:    15 * time.Second,
		retryBatchSize:   20,
	}
}

func (s *Service) Start(ctx context.Context) {
	pending, err := s.store.PendingNotifications(ctx, pendingRecoveryCap)
	if err != nil {
		s.log.Error("load pending notifications", "error", err)
	}
	for _, entry := range pending {
		if entry.ID > s.recoveryCutoff {
			s.recoveryCutoff = entry.ID
		}
	}
	s.wg.Add(3)
	go func() {
		defer s.wg.Done()
		s.runSafely("recovery", func() {
			s.recoverPendingEntries(ctx, pending)
		})
		close(s.recoveryDone)
	}()
	go func() {
		defer s.wg.Done()
		s.runSafely("retry", func() {
			s.retryLoop(ctx)
		})
	}()
	go func() {
		defer s.wg.Done()
		s.runSafely("outbox", func() {
			s.outboxLoop(ctx)
		})
	}()
}

func (s *Service) recoverTask(task string) {
	if recovered := recover(); recovered != nil {
		s.log.Error("notification task panic", "task", task, "panic", recovered, "stack", string(debug.Stack()))
	}
}

func (s *Service) runSafely(task string, fn func()) {
	defer s.recoverTask(task)
	fn()
}

func (s *Service) Wait() {
	s.wg.Wait()
}

func (s *Service) Enqueue(notification model.Notification) bool {
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	if err := s.store.EnqueueNotificationOutbox(ctx, notification, time.Now().UTC()); err != nil {
		s.log.Error("persist notification outbox", "monitor_id", notification.MonitorID, "event", notification.Kind, "error", err)
		return false
	}
	s.Wake()
	return true
}

func (s *Service) Wake() {
	select {
	case s.wake <- struct{}{}:
	default:
	}
}

func (s *Service) wakeDelivery() {
	select {
	case s.deliveryWake <- struct{}{}:
	default:
	}
}

func (s *Service) dispatch(ctx context.Context, notification model.Notification, deliver ...bool) error {
	deliverNow := true
	if len(deliver) > 0 {
		deliverNow = deliver[0]
	}
	config, err := LoadConfig(ctx, s.store)
	if err != nil {
		s.log.Error("load notification settings", "error", err)
		return err
	}
	channelIDs, err := s.store.EnabledNotificationChannelIDsForMonitor(ctx, notification.MonitorID)
	if err != nil {
		s.log.Error("load monitor notification channels", "monitor_id", notification.MonitorID, "error", err)
		return err
	}
	var channelErr error
	for _, channelID := range channelIDs {
		channel, err := s.store.NotificationChannelByID(ctx, channelID)
		if errors.Is(err, store.ErrNotFound) {
			continue
		}
		if err != nil {
			s.log.Warn("load notification channel", "channel_id", channelID, "error", err)
			if channelErr == nil {
				channelErr = err
			}
			continue
		}
		if !channel.Enabled {
			continue
		}
		if err := s.sendChannel(ctx, config, channel, notification, deliverNow); err != nil {
			s.log.Warn("send notification", "channel_id", channel.ID, "monitor_id", notification.MonitorID, "kind", notification.Kind, "error", err)
			if channelErr == nil {
				channelErr = err
			}
		}
	}
	return channelErr
}

func (s *Service) Test(ctx context.Context, channelID int64) error {
	channel, err := s.store.NotificationChannelByID(ctx, channelID)
	if err != nil {
		return err
	}
	translator := s.catalogs.Translator(channel.ResolvedLanguage())
	notification := model.Notification{
		Key:        "test:" + strconv.FormatInt(channel.ID, 10) + ":" + time.Now().UTC().Format(time.RFC3339Nano),
		Kind:       model.EventType("test"),
		Status:     model.StatusUp,
		OccurredAt: time.Now().UTC(),
	}
	switch channel.Type {
	case model.NotificationChannelTelegram:
		token, err := s.channelSecret(channel)
		if err != nil {
			return err
		}
		return s.sendTelegramText(ctx, channel, token, translator.T("notify.test"))
	case model.NotificationChannelWebhook:
		body, err := s.webhookBody(channel, notification, translator.T("notify.test"))
		if err != nil {
			return err
		}
		return s.sendWebhookBody(ctx, channel, body)
	default:
		return fmt.Errorf("unknown notification channel type %q", channel.Type)
	}
}

func (s *Service) sendChannel(ctx context.Context, config Config, channel model.NotificationChannel, notification model.Notification, deliverNow bool) error {
	language := channel.ResolvedLanguage()
	switch channel.Type {
	case model.NotificationChannelTelegram:
		text := s.render(language, notification, config.Timezone)
		return s.sendTelegramNotification(ctx, channel, text, notification.Key, notification.MonitorName, deliverNow)
	case model.NotificationChannelWebhook:
		body, err := s.webhookBody(channel, notification, s.render(language, notification, config.Timezone))
		if err != nil {
			return err
		}
		return s.sendWebhook(ctx, channel, notification.Key, body, notification.MonitorName, deliverNow)
	default:
		return fmt.Errorf("unknown notification channel type %q", channel.Type)
	}
}

func (s *Service) channelSecret(channel model.NotificationChannel) (string, error) {
	if channel.SecretEnc == "" {
		return "", nil
	}
	value, err := s.cipher.Decrypt(channel.SecretEnc)
	if err != nil {
		return "", fmt.Errorf("decrypt notification channel secret: %w", err)
	}
	return value, nil
}

func (s *Service) render(language string, notification model.Notification, locations ...*time.Location) string {
	location := time.UTC
	if len(locations) > 0 && locations[0] != nil {
		location = locations[0]
	}
	text := s.renderBase(language, location, notification)
	if notification.Reminder > 0 {
		translator := s.catalogs.Translator(language)
		return translator.Tf("notify.reminderPrefix", notification.Reminder, notification.ReminderTotal) + "\n" + text
	}
	return text
}

func (s *Service) renderBase(language string, location *time.Location, notification model.Notification) string {
	translator := s.catalogs.Translator(language)
	target := notification.MonitorTarget
	if notification.MonitorType == model.MonitorTypePush {
		target = translator.T("monitor.pushTarget")
	}
	switch notification.Kind {
	case model.EventDown:
		return translator.Tf("notify.down",
			notification.MonitorName,
			target,
			notification.Message,
			formatTime(notification.OccurredAt, location),
		)
	case model.EventUp:
		start := notification.DowntimeStart
		if start.IsZero() {
			start = notification.OccurredAt.Add(-notification.Downtime)
		}
		startText, endText := formatTimeRange(start, notification.OccurredAt, location)
		return translator.Tf("notify.up",
			notification.MonitorName,
			target,
			notification.DowntimeCycles,
			startText,
			endText,
		)
	case model.EventWarnCert:
		if notification.Cert == nil {
			return translator.Tf("notify.down", notification.MonitorName, target, notification.Message, formatTime(notification.OccurredAt, location))
		}
		days := int(notification.Cert.NotAfter.Sub(notification.OccurredAt).Hours() / 24)
		return translator.Tf("notify.warnCert",
			notification.MonitorName,
			target,
			days,
			formatTime(notification.Cert.NotAfter, location),
			notification.Cert.Issuer,
		)
	default:
		return notification.Message
	}
}

func (s *Service) httpClient(ctx context.Context, proxyID *int64) (*http.Client, func(), error) {
	transport := http.DefaultTransport.(*http.Transport).Clone()
	transport.Proxy = nil
	transport.MaxResponseHeaderBytes = 64 << 10
	if proxyID != nil {
		proxyConfig, err := s.resolveProxy(ctx, *proxyID)
		if err != nil {
			return nil, func() {}, err
		}
		if err := outboundproxy.ApplyHTTPTransport(proxyConfig, transport); err != nil {
			return nil, func() {}, permanentError{err: fmt.Errorf("apply notification proxy: %w", err)}
		}
	}
	return &http.Client{
		Transport: transport,
		Timeout:   10 * time.Second,
		CheckRedirect: func(_ *http.Request, _ []*http.Request) error {
			return http.ErrUseLastResponse
		},
	}, transport.CloseIdleConnections, nil
}

func (s *Service) resolveProxy(ctx context.Context, proxyID int64) (*outboundproxy.Config, error) {
	stored, err := s.store.ProxyByID(ctx, proxyID)
	if errors.Is(err, store.ErrNotFound) {
		return nil, permanentError{err: fmt.Errorf("notification proxy no longer exists: %w", err)}
	}
	if err != nil {
		return nil, fmt.Errorf("load notification proxy: %w", err)
	}
	var decrypt func(string) (string, error)
	if s.cipher != nil {
		decrypt = s.cipher.Decrypt
	}
	config, err := outboundproxy.FromStored(stored, decrypt)
	if err != nil {
		return nil, permanentError{err: fmt.Errorf("notification proxy configuration: %w", err)}
	}
	return config, nil
}

type permanentError struct {
	err error
}

func (e permanentError) Error() string {
	return e.err.Error()
}

func transportError(prefix string, err error) error {
	var urlErr *url.Error
	if errors.As(err, &urlErr) && urlErr.Err != nil {
		return fmt.Errorf("%s: %w", prefix, urlErr.Err)
	}
	return fmt.Errorf("%s: %w", prefix, err)
}

type retryAfterError struct {
	wait time.Duration
}

func (e retryAfterError) Error() string {
	return fmt.Sprintf("retry after %s", e.wait)
}

func parseRetryAfter(value string, now time.Time) time.Duration {
	value = strings.TrimSpace(value)
	if value == "" {
		return 0
	}
	if seconds, err := strconv.Atoi(value); err == nil && seconds > 0 {
		return time.Duration(seconds) * time.Second
	}
	if date, err := http.ParseTime(value); err == nil && date.After(now) {
		return date.Sub(now)
	}
	return 0
}

func formatTime(value time.Time, location *time.Location) string {
	if value.IsZero() {
		return "—"
	}
	if location == nil {
		location = time.UTC
	}
	return value.In(location).Format("01-02 15:04:05")
}

func formatTimeRange(start, end time.Time, location *time.Location) (string, string) {
	if location == nil {
		location = time.UTC
	}
	startText := formatTime(start, location)
	endText := formatTime(end, location)
	if !start.IsZero() && !end.IsZero() &&
		start.In(location).Format("2006-01-02") == end.In(location).Format("2006-01-02") {
		endText = end.In(location).Format("15:04:05")
	}
	return startText, endText
}

func truncateError(value string) string {
	return model.TruncateText(value, 512)
}
