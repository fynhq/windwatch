package scheduler

import (
	"context"
	"errors"
	"time"

	"github.com/fynhq/windwatch/internal/model"
	"github.com/fynhq/windwatch/internal/store"
)

func (s *Scheduler) applySafely(ctx context.Context, job outcome) {
	defer s.releaseInflight(job.monitorID)
	defer s.recoverTask("collector-apply")
	s.apply(ctx, job)
}

func (s *Scheduler) releaseInflight(monitorID int64) {
	s.mu.Lock()
	delete(s.inflight, monitorID)
	s.mu.Unlock()
}

func (s *Scheduler) collect(ctx context.Context) {
	for {
		select {
		case <-ctx.Done():
			s.drainResults()
			return
		case job := <-s.results:
			s.applySafely(context.Background(), job)
		}
	}
}

func (s *Scheduler) drainResults() {
	for {
		select {
		case job := <-s.results:
			s.applySafely(context.Background(), job)
		case <-s.workersDone:
			for {
				select {
				case job := <-s.results:
					s.applySafely(context.Background(), job)
				default:
					return
				}
			}
		}
	}
}

func (s *Scheduler) apply(ctx context.Context, job outcome) {
	if job.versioned && !s.generationCurrent(job.monitorID, job.generation) {
		s.log.Debug("discarding stale check result", "monitor_id", job.monitorID, "generation", job.generation)
		return
	}
	monitor, err := s.store.MonitorConfigByID(ctx, job.monitorID)
	if errors.Is(err, store.ErrNotFound) {
		return
	}
	if err != nil {
		s.log.Error("load monitor for result", "monitor_id", job.monitorID, "error", err)
		return
	}
	if !monitor.Enabled {
		s.log.Debug("discarding result for paused monitor", "monitor_id", monitor.ID)
		return
	}
	if job.versioned && monitor.ConfigRevision != job.revision {
		s.log.Debug("discarding result for changed monitor", "monitor_id", monitor.ID, "revision", job.revision)
		return
	}

	previousStatus := monitor.State.Status
	previousSince := monitor.State.StatusSince
	if !job.result.Success && monitor.State.FailureStartedAt.IsZero() && !job.failureStartedAt.IsZero() {
		monitor.State.FailureStartedAt = job.failureStartedAt
	}
	warningActive := false
	warningKey := ""
	if job.result.Success && s.auxiliaryWarning(monitor, job.result).active {
		warningActive = true
		warningKey = warningContextKey(monitor, job.result)
	}
	transition := advance(monitor, monitor.State, job.result, job.checkedAt, warningActive, warningKey)
	nextState := transition.state
	event := transition.event
	if event != nil && event.Type == model.EventDown && !nextState.FailureStartedAt.IsZero() {
		event.StartedAt = nextState.FailureStartedAt
	}
	notificationChanged := event != nil || transition.warningChanged
	reminderCandidate := warningActive || nextState.Status == model.StatusDown
	notificationDataAvailable := true
	if (notificationChanged || reminderCandidate) && s.notifier != nil && monitor.NotifyEnabled {
		channels, err := s.store.EnabledNotificationChannelIDsForMonitor(ctx, monitor.ID)
		if err != nil {
			if notificationChanged {
				s.log.Error("load notification channels for state change", "monitor_id", monitor.ID, "error", err)
				return
			}
			notificationDataAvailable = false
			s.log.Warn("load notification channels for reminders", "monitor_id", monitor.ID, "error", err)
		} else {
			monitor.EnabledNotificationChannelIDs = channels
		}
	}
	check := model.Check{
		MonitorID:    monitor.ID,
		CheckedAt:    job.checkedAt,
		Status:       transition.checkStatus,
		Latency:      job.result.Latency,
		HTTPStatus:   job.result.HTTPStatus,
		ErrorKind:    job.result.ErrorKind,
		ErrorMessage: job.result.ErrorMessage,
		MetaJSON:     job.result.MetaJSON,
	}
	if job.result.Certificate != nil {
		check.CertFingerprint = job.result.Certificate.Fingerprint
		check.Certificate = job.result.Certificate
	}
	if event != nil && event.Type == model.EventDown {
		event.Message = job.result.ErrorMessage
		event.MetaJSON = "{}"
	}
	outageStart := time.Time{}
	if event != nil && event.Type == model.EventUp && previousStatus == model.StatusDown {
		outageStart = s.outageStart(ctx, monitor.ID, previousSince, job.checkedAt)
	}

	notificationReady := false
	if event != nil || transition.warningChanged {
		notificationReady = monitor.Enabled && monitorNotificationsEnabled(monitor) && s.notifier != nil
	}
	notifications := make([]model.Notification, 0, 2)
	if event != nil && notificationReady {
		notification := model.Notification{
			Key:           model.StateNotificationKey(string(event.Type), monitor.ID, job.checkedAt),
			Kind:          event.Type,
			MonitorID:     monitor.ID,
			MonitorName:   monitor.Name,
			MonitorTarget: monitor.Target(),
			MonitorType:   monitor.Type,
			Status:        nextState.Status,
			Message:       job.result.ErrorMessage,
			OccurredAt:    job.checkedAt,
		}
		if event.Type == model.EventUp && previousStatus == model.StatusDown {
			if outageStart.IsZero() {
				outageStart = previousSince
			}
			if !outageStart.IsZero() && !outageStart.After(job.checkedAt) {
				notification.DowntimeStart = outageStart
				notification.Downtime = job.checkedAt.Sub(outageStart)
				notification.DowntimeCycles = outageCycles(notification.Downtime, monitor.Interval, monitor.Type)
			}
		}
		notifications = append(notifications, notification)
	}
	if transition.warningChanged && notificationReady {
		notifications = append(notifications, s.warningNotification(monitor, job.result, nextState, job.checkedAt))
	}

	guard := store.ResultGuard{
		Versioned:        job.versioned,
		ExpectedRevision: job.revision,
		RequireEnabled:   job.versioned,
	}
	if err := s.store.RecordCheckWithNotificationsGuarded(
		ctx, check, nextState, event, transition.closeDown, notifications, transition.warningContext, guard,
	); err != nil {
		if errors.Is(err, store.ErrResultStale) || errors.Is(err, store.ErrNotFound) {
			s.log.Debug("discarding stale check result", "monitor_id", monitor.ID, "revision", job.revision)
			return
		}
		s.log.Error("record check", "monitor_id", monitor.ID, "error", err)
		return
	}
	if event != nil {
		s.log.Info("monitor state changed",
			"monitor_id", monitor.ID,
			"name", monitor.Name,
			"previous", previousStatus,
			"status", nextState.Status,
		)
	}
	s.wakeNotifications(notifications)

	if notificationDataAvailable {
		reminderGuard := store.ReminderGuard{
			ResultGuard: guard,
			Status:      nextState.Status,
			StatusSince: nextState.StatusSince,
		}
		s.processReminders(ctx, monitor, job.result, warningActive, nextState, previousStatus, job.checkedAt, reminderGuard)
	}
}

func (s *Scheduler) wakeNotifications(notifications []model.Notification) {
	if s.notifier == nil || len(notifications) == 0 {
		return
	}
	if waker, ok := s.notifier.(interface{ Wake() }); ok {
		waker.Wake()
		return
	}
	for _, notification := range notifications {
		if !s.notifier.Enqueue(notification) {
			s.log.Warn("wake notification outbox", "monitor_id", notification.MonitorID, "kind", notification.Kind)
		}
	}
}

func monitorNotificationsEnabled(monitor model.Monitor) bool {
	return monitor.NotifyEnabled && len(monitor.EnabledNotificationChannelIDs) > 0
}

func failedThreshold(monitor model.Monitor) int {
	threshold := monitor.FailThreshold
	if threshold < 1 {
		threshold = 1
	}
	return threshold
}

func (s *Scheduler) outageStart(ctx context.Context, monitorID int64, fallback, at time.Time) time.Time {
	start, ok, err := s.store.OpenDownEventStart(ctx, monitorID)
	if err != nil {
		s.log.Warn("load open down event start", "monitor_id", monitorID, "error", err)
		return fallback
	}
	if !ok || start.IsZero() || start.After(at) {
		return fallback
	}
	return start
}

func outageCycles(downtime, interval time.Duration, monitorType model.MonitorType) int {
	if downtime <= 0 || interval <= 0 {
		return 0
	}
	if monitorType == model.MonitorTypePush && interval > time.Minute {
		interval = time.Minute
	}
	cycles := int((downtime + interval/2) / interval)
	if cycles < 1 {
		cycles = 1
	}
	return cycles
}

func truncateErrorText(value string) string {
	return model.TruncateText(value, 512)
}

type auxWarning struct {
	active bool
}

func (s *Scheduler) auxiliaryWarning(monitor model.Monitor, result model.CheckResult) auxWarning {
	if !result.Success || monitor.HTTP == nil {
		return auxWarning{}
	}
	cfg := monitor.HTTP
	if cfg.CertCheck && result.Certificate != nil && !result.Certificate.NotAfter.IsZero() {
		days := int(result.Certificate.NotAfter.Sub(s.now()).Hours() / 24)
		if days <= cfg.CertWarnDays {
			return auxWarning{active: true}
		}
	}
	return auxWarning{}
}

func (s *Scheduler) warningNotification(monitor model.Monitor, result model.CheckResult, nextState model.MonitorState, at time.Time) model.Notification {
	fingerprint := ""
	if result.Certificate != nil {
		fingerprint = result.Certificate.Fingerprint
	}
	return model.Notification{
		Kind:          model.EventWarnCert,
		MonitorID:     monitor.ID,
		MonitorName:   monitor.Name,
		MonitorTarget: monitor.Target(),
		MonitorType:   monitor.Type,
		Status:        nextState.Status,
		OccurredAt:    at,
		Cert:          result.Certificate,
		Key:           model.WarnCertNotificationKey(monitor.ID, fingerprint, monitor.HTTP.CertWarnDays, nextState.StatusSince),
	}
}
