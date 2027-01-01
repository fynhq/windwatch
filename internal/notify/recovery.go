package notify

import (
	"context"
	"errors"
	"fmt"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/fynhq/windwatch/internal/model"
	"github.com/fynhq/windwatch/internal/store"
)

const (
	pendingMaxAge         = 24 * time.Hour
	pendingRecoveryCap    = 200
	pendingRecoveryBudget = 2 * time.Minute
	blockedRetryDefer     = 30 * time.Second
	retryConcurrency      = 4
)

func defaultRetryDelay(completed int) time.Duration {
	switch {
	case completed <= 6:
		return 30 * time.Second
	case completed <= 16:
		return 2 * time.Minute
	default:
		return 5 * time.Minute
	}
}

func (s *Service) recoverPendingEntries(ctx context.Context, entries []model.NotificationLog) {
	recoverCtx, cancel := context.WithTimeout(ctx, pendingRecoveryBudget)
	defer cancel()
	if len(entries) == 0 {
		return
	}
	recovered := 0
	for _, entry := range entries {
		if recoverCtx.Err() != nil {
			s.log.Warn("pending notification recovery stopped", "recovered", recovered, "remaining", len(entries)-recovered)
			return
		}
		blocked, orderErr := s.blockedByEarlierState(recoverCtx, entry)
		if orderErr != nil {
			s.log.Warn("check earlier pending notification during recovery", "channel", entry.Channel, "target", entry.Target, "error", orderErr)
			s.deferBlocked(recoverCtx, entry)
			continue
		}
		if blocked {
			continue
		}
		if s.expired(entry, time.Now().UTC()) {
			s.failExpired(recoverCtx, entry, "pending notification expired")
			continue
		}
		if entry.Attempts > 0 && !entry.NextAttemptAt.IsZero() && entry.NextAttemptAt.After(time.Now().UTC()) {
			continue
		}
		s.log.Info("resending pending notification", "channel", entry.Channel, "channel_id", entry.ChannelID, "target", entry.Target, "dedupe_key", entry.DedupeKey, "created_at", entry.CreatedAt.UTC().Format(time.RFC3339))
		if err := s.attemptEntry(recoverCtx, entry); err != nil {
			if recoverCtx.Err() != nil {
				s.log.Warn("pending notification recovery stopped", "recovered", recovered, "remaining", len(entries)-recovered)
				return
			}
			s.log.Warn("recovery send failed", "channel", entry.Channel, "target", entry.Target, "error", err)
			s.recordFailure(recoverCtx, entry, err)
			continue
		}
		s.markSent(recoverCtx, entry)
		recovered++
	}
	if recovered > 0 {
		s.log.Info("recovered pending notifications", "count", recovered)
	}
}

func (s *Service) retryLoop(ctx context.Context) {
	interval := s.retryInterval
	if interval <= 0 {
		interval = 15 * time.Second
	}
	ticker := time.NewTicker(interval)
	defer ticker.Stop()
	for {
		select {
		case <-ctx.Done():
			return
		case <-s.deliveryWake:
			s.runSafely("retry", func() {
				s.retryDue(ctx)
			})
		case <-ticker.C:
			s.runSafely("retry", func() {
				s.retryDue(ctx)
			})
		}
	}
}

func (s *Service) retryDue(ctx context.Context) {
	retryCtx, cancel := context.WithTimeout(ctx, pendingRecoveryBudget)
	defer cancel()
	limit := s.retryBatchSize
	if limit <= 0 {
		limit = 20
	}
	afterID := int64(0)
	select {
	case <-s.recoveryDone:
	default:
		afterID = s.recoveryCutoff
	}
	entries, err := s.store.DuePendingNotificationsAfter(retryCtx, time.Now().UTC(), limit, afterID)
	if err != nil {
		s.log.Error("load due notifications", "error", err)
		return
	}
	groups := make(map[string][]model.NotificationLog)
	order := make([]string, 0, len(entries))
	for _, entry := range entries {
		key := entry.Channel + "\x00" + strconv.FormatInt(entry.ChannelID, 10) + "\x00" + entry.Target
		if _, ok := groups[key]; !ok {
			order = append(order, key)
		}
		groups[key] = append(groups[key], entry)
	}

	semaphore := make(chan struct{}, retryConcurrency)
	var wg sync.WaitGroup
	for _, key := range order {
		group := groups[key]
		wg.Add(1)
		semaphore <- struct{}{}
		go func() {
			defer wg.Done()
			defer s.recoverTask("retry-group")
			defer func() { <-semaphore }()
			for _, entry := range group {
				if retryCtx.Err() != nil {
					return
				}
				s.retryEntry(retryCtx, entry)
			}
		}()
	}
	wg.Wait()
}

func (s *Service) retryEntry(ctx context.Context, entry model.NotificationLog) {
	blocked, orderErr := s.blockedByEarlierState(ctx, entry)
	if orderErr != nil {
		s.log.Warn("check earlier pending notification", "channel", entry.Channel, "target", entry.Target, "error", orderErr)
		s.deferBlocked(ctx, entry)
		return
	}
	if blocked {
		s.deferBlocked(ctx, entry)
		return
	}
	if s.expired(entry, time.Now().UTC()) {
		s.failExpired(ctx, entry, "notification retry window expired")
		return
	}
	s.log.Info("retrying pending notification", "channel", entry.Channel, "channel_id", entry.ChannelID, "target", entry.Target, "dedupe_key", entry.DedupeKey, "attempts", entry.Attempts)
	if err := s.attemptEntry(ctx, entry); err != nil {
		s.recordFailure(ctx, entry, err)
		return
	}
	s.markSent(ctx, entry)
}

func (s *Service) expired(entry model.NotificationLog, now time.Time) bool {
	age := now.Sub(entry.CreatedAt)
	if age >= pendingMaxAge {
		return true
	}
	maxAge := s.retryMaxAge
	if maxAge <= 0 {
		maxAge = time.Hour
	}
	return entry.Attempts > 0 && age >= maxAge
}

func (s *Service) blockedByEarlierState(ctx context.Context, entry model.NotificationLog) (bool, error) {
	monitorID := entry.MonitorID
	if entry.Kind != "" {
		if !model.IsStateNotificationKind(entry.Kind) {
			return false, nil
		}
	} else {
		var ok bool
		monitorID, ok = model.StateNotificationMonitorID(entry.DedupeKey)
		if !ok {
			return false, nil
		}
	}
	if monitorID <= 0 || entry.ID <= 0 {
		return false, nil
	}
	older, err := s.store.HasEarlierPendingStateNotification(ctx, entry.ID, monitorID, entry.ChannelID, entry.Target)
	if err != nil {
		return false, fmt.Errorf("check earlier pending notification: %w", err)
	}
	return older, nil
}

func (s *Service) deferBlocked(ctx context.Context, entry model.NotificationLog) {
	next := time.Now().UTC().Add(blockedRetryDefer)
	if err := s.store.DeferNotification(ctx, entry.DedupeKey, entry.Channel, entry.ChannelID, entry.Target, next); err != nil {
		s.log.Warn("defer blocked notification", "channel", entry.Channel, "target", entry.Target, "dedupe_key", entry.DedupeKey, "error", err)
	}
}

func (s *Service) deferToEarlierState(ctx context.Context, entry model.NotificationLog) (bool, error) {
	blocked, err := s.blockedByEarlierState(ctx, entry)
	if err != nil {
		s.deferBlocked(ctx, entry)
		return false, err
	}
	if !blocked {
		return false, nil
	}
	if err := s.store.DeferNotification(ctx, entry.DedupeKey, entry.Channel, entry.ChannelID, entry.Target, time.Now().UTC()); err != nil {
		s.log.Error("defer notification", "channel", entry.Channel, "target", entry.Target, "dedupe_key", entry.DedupeKey, "error", err)
	}
	s.log.Info("notification deferred behind earlier pending notification", "channel", entry.Channel, "channel_id", entry.ChannelID, "target", entry.Target, "dedupe_key", entry.DedupeKey)
	return true, nil
}

func (s *Service) attemptEntry(ctx context.Context, entry model.NotificationLog) error {
	if strings.TrimSpace(entry.Payload) == "" {
		return permanentError{err: errors.New("pending notification has no payload")}
	}
	if entry.ChannelID <= 0 {
		return permanentError{err: errors.New("notification channel no longer exists")}
	}
	channel, err := s.store.NotificationChannelByID(ctx, entry.ChannelID)
	if errors.Is(err, store.ErrNotFound) {
		return permanentError{err: errors.New("notification channel no longer exists")}
	}
	if err != nil {
		return err
	}
	if !channel.Enabled {
		return permanentError{err: errors.New("notification channel is disabled")}
	}
	if entry.Channel != string(channel.Type) {
		return permanentError{err: fmt.Errorf("notification channel type changed from %q to %q", entry.Channel, channel.Type)}
	}
	switch channel.Type {
	case model.NotificationChannelTelegram:
		if !containsChatID(channel, entry.Target) {
			return permanentError{err: errors.New("telegram chat id is no longer configured")}
		}
		token, err := s.channelSecret(channel)
		if err != nil {
			return permanentError{err: fmt.Errorf("notification channel secret: %w", err)}
		}
		if strings.TrimSpace(token) == "" {
			return permanentError{err: errors.New("telegram token is not configured")}
		}
		client, cleanup, err := s.httpClient(ctx, channel.ProxyID)
		if err != nil {
			return err
		}
		defer cleanup()
		if err := s.postTelegram(ctx, client, token, entry.Target, entry.Payload); err != nil {
			return err
		}
	case model.NotificationChannelWebhook:
		target := channel.WebhookRetryTarget()
		if target == "" || (entry.Target != target && entry.Target != channel.NotificationTarget()) {
			return permanentError{err: errors.New("webhook target is no longer configured")}
		}
		if err := s.sendWebhookAttempt(ctx, channel, []byte(entry.Payload)); err != nil {
			return err
		}
	default:
		return permanentError{err: fmt.Errorf("unknown notification channel type %q", channel.Type)}
	}
	return nil
}

func (s *Service) failExpired(ctx context.Context, entry model.NotificationLog, reason string) {
	errorText := model.TruncateErrorText(entry.Error)
	if strings.TrimSpace(errorText) == "" {
		errorText = reason
	}
	if err := s.store.FailNotification(ctx, entry.DedupeKey, entry.Channel, entry.ChannelID, entry.Target, errorText, entry.Attempts, time.Now().UTC()); err != nil {
		s.log.Error("record expired notification", "channel", entry.Channel, "target", entry.Target, "dedupe_key", entry.DedupeKey, "error", err)
	}
	s.log.Warn("notification retry expired", "channel", entry.Channel, "channel_id", entry.ChannelID, "target", entry.Target, "dedupe_key", entry.DedupeKey, "attempts", entry.Attempts, "reason", reason, "error", errorText)
}

func (s *Service) recordFailure(ctx context.Context, entry model.NotificationLog, sendErr error) {
	if ctx.Err() != nil {
		s.log.Warn("notification retry interrupted", "channel", entry.Channel, "channel_id", entry.ChannelID, "target", entry.Target, "dedupe_key", entry.DedupeKey)
		return
	}
	now := time.Now().UTC()
	completed := entry.Attempts + 1
	errorText := model.TruncateErrorText(sendErr.Error())
	maxAttempts := s.retryMaxAttempts
	if maxAttempts <= 0 {
		maxAttempts = 24
	}
	var permanent permanentError
	if errors.As(sendErr, &permanent) || completed >= maxAttempts {
		if err := s.store.FailNotification(ctx, entry.DedupeKey, entry.Channel, entry.ChannelID, entry.Target, errorText, completed, now); err != nil {
			s.log.Error("record failed notification", "channel", entry.Channel, "target", entry.Target, "dedupe_key", entry.DedupeKey, "error", err)
		}
		s.log.Warn("notification send failed permanently", "channel", entry.Channel, "channel_id", entry.ChannelID, "target", entry.Target, "dedupe_key", entry.DedupeKey, "attempts", completed, "error", sendErr)
		return
	}
	maxAge := s.retryMaxAge
	if maxAge <= 0 {
		maxAge = time.Hour
	}
	var retryAfter retryAfterError
	hasRetryAfter := errors.As(sendErr, &retryAfter) && retryAfter.wait > 0
	if hasRetryAfter && retryAfter.wait > maxRetryAfter {
		nextAt := now.Add(retryAfter.wait)
		if !entry.CreatedAt.IsZero() && nextAt.After(entry.CreatedAt.Add(maxAge)) {
			if err := s.store.FailNotification(ctx, entry.DedupeKey, entry.Channel, entry.ChannelID, entry.Target, errorText, completed, now); err != nil {
				s.log.Error("record expired notification", "channel", entry.Channel, "target", entry.Target, "dedupe_key", entry.DedupeKey, "error", err)
			}
			s.log.Warn("notification retry window expired", "channel", entry.Channel, "channel_id", entry.ChannelID, "target", entry.Target, "dedupe_key", entry.DedupeKey, "attempts", completed, "error", sendErr)
			return
		}
		if err := s.store.ScheduleNotificationRetry(ctx, entry.DedupeKey, entry.Channel, entry.ChannelID, entry.Target, errorText, entry.Attempts, nextAt); err != nil {
			s.log.Error("schedule notification retry", "channel", entry.Channel, "target", entry.Target, "dedupe_key", entry.DedupeKey, "error", err)
			return
		}
		s.log.Warn("notification retry deferred by server", "channel", entry.Channel, "channel_id", entry.ChannelID, "target", entry.Target, "dedupe_key", entry.DedupeKey, "retry_after", retryAfter.wait.String(), "next_attempt_at", nextAt.UTC().Format(time.RFC3339))
		return
	}
	schedule := s.retrySchedule
	if schedule == nil {
		schedule = defaultRetryDelay
	}
	delay := schedule(completed)
	if hasRetryAfter {
		delay = retryAfter.wait
	}
	nextAt := now.Add(delay)
	if !entry.CreatedAt.IsZero() && nextAt.After(entry.CreatedAt.Add(maxAge)) {
		if err := s.store.FailNotification(ctx, entry.DedupeKey, entry.Channel, entry.ChannelID, entry.Target, errorText, completed, now); err != nil {
			s.log.Error("record expired notification", "channel", entry.Channel, "target", entry.Target, "dedupe_key", entry.DedupeKey, "error", err)
		}
		s.log.Warn("notification retry window expired", "channel", entry.Channel, "channel_id", entry.ChannelID, "target", entry.Target, "dedupe_key", entry.DedupeKey, "attempts", completed, "error", sendErr)
		return
	}
	if err := s.store.ScheduleNotificationRetry(ctx, entry.DedupeKey, entry.Channel, entry.ChannelID, entry.Target, errorText, completed, nextAt); err != nil {
		s.log.Error("schedule notification retry", "channel", entry.Channel, "target", entry.Target, "dedupe_key", entry.DedupeKey, "error", err)
		return
	}
	s.log.Warn("notification retry scheduled", "channel", entry.Channel, "channel_id", entry.ChannelID, "target", entry.Target, "dedupe_key", entry.DedupeKey, "attempts", completed, "next_attempt_at", nextAt.UTC().Format(time.RFC3339), "error", sendErr)
}

func (s *Service) markSent(ctx context.Context, entry model.NotificationLog) {
	if err := s.store.CompleteNotification(ctx, entry.DedupeKey, entry.Channel, entry.ChannelID, entry.Target, "sent", "", time.Now().UTC()); err != nil {
		s.log.Error("record notification sent", "channel", entry.Channel, "target", entry.Target, "dedupe_key", entry.DedupeKey, "error", err)
		return
	}
	s.log.Info("notification sent", "channel", entry.Channel, "channel_id", entry.ChannelID, "channel_name", entry.ChannelName, "target", entry.Target, "dedupe_key", entry.DedupeKey, "attempts", entry.Attempts+1)
}

func containsChatID(channel model.NotificationChannel, target string) bool {
	for _, chatID := range channel.ChatIDs() {
		if chatID == strings.TrimSpace(target) {
			return true
		}
	}
	return false
}
