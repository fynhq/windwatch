package scheduler

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"math/rand/v2"
	"runtime/debug"
	"sync"
	"time"

	"github.com/fynhq/windwatch/internal/checker"
	"github.com/fynhq/windwatch/internal/model"
	outboundproxy "github.com/fynhq/windwatch/internal/proxy"
	"github.com/fynhq/windwatch/internal/secret"
	"github.com/fynhq/windwatch/internal/store"
)

var (
	ErrNotStarted      = errors.New("scheduler is not started")
	ErrAlreadyStart    = errors.New("scheduler is already started")
	ErrCheckRunning    = errors.New("a check is already running for this monitor")
	ErrMonitorInactive = errors.New("monitor is not active")
	ErrReloadFailed    = errors.New("scheduler reload failed")
)

const (
	globalConcurrency     = 16
	resultBuffer          = 128
	rawRetention          = 7 * 24 * time.Hour
	eventRetention        = 365 * 24 * time.Hour
	halfHourlyRetention   = 365 * 24 * time.Hour
	notificationRetention = 365 * 24 * time.Hour
	certificateRetention  = 30 * 24 * time.Hour
	rollupInterval        = 5 * time.Minute
	failureRecheckDelay   = 5 * time.Second
	failureRecheckTimeout = 10 * time.Second
)

type NotificationSink interface {
	Enqueue(notification model.Notification) bool
}

type outcome struct {
	monitorID        int64
	result           model.CheckResult
	checkedAt        time.Time
	failureStartedAt time.Time
	generation       uint64
	revision         int64
	versioned        bool
}

type runnerHandle struct {
	ctx      context.Context
	cancel   context.CancelFunc
	interval time.Duration
	push     bool
}

type Scheduler struct {
	store    *store.Store
	registry *checker.Registry
	cipher   *secret.Cipher
	notifier NotificationSink
	log      *slog.Logger

	now          func() time.Time
	initialDelay func(time.Duration) time.Duration
	nextDelay    func(time.Duration) time.Duration

	recheckDelay   time.Duration
	recheckTimeout time.Duration

	semaphore chan struct{}
	results   chan outcome

	mu          sync.Mutex
	reloadMu    sync.Mutex
	ctx         context.Context
	started     bool
	stopping    bool
	runners     map[int64]*runnerHandle
	inflight    map[int64]struct{}
	generations map[int64]uint64
	taskWG      sync.WaitGroup
	workerWG    sync.WaitGroup
	workersDone chan struct{}
	workersOnce sync.Once
}

func NewWithDependencies(st *store.Store, registry *checker.Registry, cipher *secret.Cipher, notifier NotificationSink, logger *slog.Logger) *Scheduler {
	scheduler := New(st, registry, logger)
	scheduler.cipher = cipher
	scheduler.notifier = notifier
	return scheduler
}

func New(st *store.Store, registry *checker.Registry, logger *slog.Logger) *Scheduler {
	if logger == nil {
		logger = slog.Default()
	}
	return &Scheduler{
		store:    st,
		registry: registry,
		log:      logger,
		now:      time.Now,
		initialDelay: func(interval time.Duration) time.Duration {
			window := int64(interval / 10)
			if window <= 0 {
				return 0
			}
			return time.Duration(rand.Int64N(window + 1))
		},
		nextDelay: func(interval time.Duration) time.Duration {
			window := int64(interval / 10)
			if window <= 0 {
				return interval
			}
			return interval + time.Duration(rand.Int64N(window+1))
		},
		recheckDelay:   failureRecheckDelay,
		recheckTimeout: failureRecheckTimeout,
		semaphore:      make(chan struct{}, globalConcurrency),
		results:        make(chan outcome, resultBuffer),
		runners:        make(map[int64]*runnerHandle),
		inflight:       make(map[int64]struct{}),
		generations:    make(map[int64]uint64),
		workersDone:    make(chan struct{}),
	}
}

func (s *Scheduler) Start(ctx context.Context) error {
	monitors, err := s.store.ListMonitors(ctx)
	if err != nil {
		return fmt.Errorf("load monitors: %w", err)
	}

	s.mu.Lock()
	if s.started {
		s.mu.Unlock()
		return ErrAlreadyStart
	}
	s.ctx = ctx
	s.started = true
	s.mu.Unlock()

	s.taskWG.Add(2)
	go func() {
		defer s.taskWG.Done()
		defer s.recoverTask("collector")
		s.collect(ctx)
	}()
	go func() {
		defer s.taskWG.Done()
		defer s.recoverTask("maintenance")
		s.maintain(ctx)
	}()

	for _, monitor := range monitors {
		if monitor.Enabled {
			s.startRunner(monitor)
		}
	}
	return nil
}

func (s *Scheduler) Wait() {
	s.mu.Lock()
	s.stopping = true
	s.mu.Unlock()
	s.workerWG.Wait()
	s.workersOnce.Do(func() {
		close(s.workersDone)
	})
	s.taskWG.Wait()
}

func (s *Scheduler) recoverTask(task string) {
	if recovered := recover(); recovered != nil {
		s.log.Error("background task panic", "task", task, "panic", recovered, "stack", string(debug.Stack()))
	}
}

func (s *Scheduler) executeSafely(ctx context.Context, monitorID int64) {
	defer s.recoverTask("check")
	s.execute(ctx, monitorID)
}

func (s *Scheduler) executeReservedSafely(ctx context.Context, monitorID int64, generation uint64) {
	defer s.recoverTask("check")
	s.executeReserved(ctx, monitorID, generation)
}

func (s *Scheduler) Reload(monitorID int64) error {
	s.reloadMu.Lock()
	defer s.reloadMu.Unlock()
	return s.reloadLocked(monitorID)
}

func (s *Scheduler) reloadLocked(monitorID int64) error {
	runCtx, err := s.context()
	if err != nil {
		return err
	}
	monitor, err := s.store.MonitorConfigByID(runCtx, monitorID)
	if errors.Is(err, store.ErrNotFound) {
		s.stopRunner(monitorID)
		s.mu.Lock()
		delete(s.generations, monitorID)
		s.mu.Unlock()
		return nil
	}
	if err != nil {
		return fmt.Errorf("load monitor %d: %w", monitorID, err)
	}
	s.bumpGeneration(monitorID)
	s.stopRunner(monitorID)
	if monitor.Enabled {
		s.startRunner(monitor)
	}
	return nil
}

func (s *Scheduler) Remove(monitorID int64) {
	s.reloadMu.Lock()
	defer s.reloadMu.Unlock()
	s.stopRunner(monitorID)
	s.mu.Lock()
	delete(s.generations, monitorID)
	s.mu.Unlock()
}

func (s *Scheduler) SetMonitorEnabled(ctx context.Context, monitorID int64, enabled bool) error {
	s.reloadMu.Lock()
	defer s.reloadMu.Unlock()
	s.bumpGeneration(monitorID)
	now := s.now().UTC()
	if err := s.store.SetMonitorEnabledWithReset(ctx, monitorID, enabled, now); err != nil {
		return fmt.Errorf("set monitor enabled: %w", err)
	}
	if err := s.reloadLocked(monitorID); err != nil {
		if errors.Is(err, ErrNotStarted) {
			return nil
		}
		s.log.Warn("reload scheduler after toggle", "monitor_id", monitorID, "error", err)
		return fmt.Errorf("%w: %v", ErrReloadFailed, err)
	}
	return nil
}

func (s *Scheduler) CheckNow(monitorID int64) error {
	s.mu.Lock()
	if !s.started || s.stopping || s.ctx == nil || s.ctx.Err() != nil {
		s.mu.Unlock()
		return ErrNotStarted
	}
	if _, busy := s.inflight[monitorID]; busy {
		s.mu.Unlock()
		return ErrCheckRunning
	}
	runner := s.runners[monitorID]
	if runner == nil || runner.ctx == nil || runner.ctx.Err() != nil {
		s.mu.Unlock()
		return ErrMonitorInactive
	}
	s.inflight[monitorID] = struct{}{}
	generation := s.generations[monitorID]
	runCtx := runner.ctx
	s.workerWG.Add(1)
	s.mu.Unlock()
	go func() {
		defer s.workerWG.Done()
		s.executeReservedSafely(runCtx, monitorID, generation)
	}()
	return nil
}

func (s *Scheduler) context() (context.Context, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if !s.started || s.stopping || s.ctx == nil || s.ctx.Err() != nil {
		return nil, ErrNotStarted
	}
	return s.ctx, nil
}

func (s *Scheduler) bumpGeneration(monitorID int64) {
	s.mu.Lock()
	s.generations[monitorID]++
	s.mu.Unlock()
}

func (s *Scheduler) generationCurrent(monitorID int64, generation uint64) bool {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.generations[monitorID] == generation
}

func (s *Scheduler) startRunner(monitor model.Monitor) {
	ctx, err := s.context()
	if err != nil {
		return
	}
	if monitor.State.Status == model.StatusDown {
		startedAt := monitor.State.StatusSince
		if startedAt.IsZero() {
			startedAt = s.now().UTC()
		}
		if err := s.store.EnsureOpenDownEvent(ctx, monitor.ID, startedAt, monitor.State.LastError); err != nil {
			s.log.Warn("ensure open down event", "monitor_id", monitor.ID, "error", err)
		}
	}
	runCtx, cancel := context.WithCancel(ctx)

	s.mu.Lock()
	if s.stopping {
		s.mu.Unlock()
		cancel()
		return
	}
	if old := s.runners[monitor.ID]; old != nil {
		old.cancel()
	}
	s.runners[monitor.ID] = &runnerHandle{
		ctx:      runCtx,
		cancel:   cancel,
		interval: monitor.Interval,
		push:     monitor.Type == model.MonitorTypePush,
	}
	s.workerWG.Add(1)
	s.mu.Unlock()

	go func() {
		defer s.workerWG.Done()
		defer s.recoverTask("runner")
		if monitor.Type == model.MonitorTypePush {
			s.runPushMonitor(runCtx, monitor)
			return
		}
		s.runMonitor(runCtx, monitor)
	}()
}

func (s *Scheduler) stopRunner(monitorID int64) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if runner := s.runners[monitorID]; runner != nil {
		runner.cancel()
		delete(s.runners, monitorID)
	}
}

func (s *Scheduler) runMonitor(ctx context.Context, monitor model.Monitor) {
	timer := time.NewTimer(s.initialDelay(monitor.Interval))
	defer timer.Stop()

	for {
		select {
		case <-ctx.Done():
			return
		case <-timer.C:
		}
		s.executeSafely(ctx, monitor.ID)
		timer.Reset(s.nextDelay(monitor.Interval))
	}
}

func (s *Scheduler) execute(ctx context.Context, monitorID int64) {
	if ctx.Err() != nil {
		return
	}
	s.mu.Lock()
	if _, exists := s.inflight[monitorID]; exists {
		s.mu.Unlock()
		return
	}
	s.inflight[monitorID] = struct{}{}
	generation := s.generations[monitorID]
	s.mu.Unlock()
	s.executeReserved(ctx, monitorID, generation)
}

func (s *Scheduler) executeReserved(ctx context.Context, monitorID int64, generation uint64) {
	queued := false
	defer func() {
		if !queued {
			s.releaseInflight(monitorID)
		}
	}()
	if ctx.Err() != nil {
		return
	}

	monitor, err := s.store.MonitorConfigByID(ctx, monitorID)
	if errors.Is(err, store.ErrNotFound) {
		return
	}
	if err != nil {
		s.log.Error("load monitor for check", "monitor_id", monitorID, "error", err)
		return
	}
	if !monitor.Enabled {
		return
	}
	if monitor.Type == model.MonitorTypePush {
		queued = s.enqueuePushOutcomeVersioned(ctx, monitor, generation, true)
		return
	}

	var egress *outboundproxy.Config
	if monitor.ProxyID != nil && (monitor.Type == model.MonitorTypeHTTP || monitor.Type == model.MonitorTypeTCP) {
		egress, err = s.resolveProxy(ctx, *monitor.ProxyID)
		if err != nil {
			s.sendOutcome(outcome{
				monitorID: monitorID,
				result: model.CheckResult{
					ErrorKind:    model.ErrorKindProxy,
					ErrorMessage: truncateErrorText(err.Error()),
					MetaJSON:     "{}",
				},
				checkedAt:  s.now().UTC(),
				generation: generation,
				revision:   monitor.ConfigRevision,
				versioned:  true,
			})
			queued = true
			return
		}
	}

	startedAt := s.now().UTC()
	result, ok := s.probe(ctx, monitor, egress, monitor.Timeout)
	if !ok {
		return
	}

	failureStartedAt := time.Time{}
	if !result.Success {
		if latest, loadErr := s.store.MonitorConfigByID(ctx, monitorID); loadErr == nil {
			monitor.State = latest.State
		}
	}
	if s.shouldRecheck(monitor, result) {
		firstFailure := result
		result, ok = s.recheckFailure(ctx, monitor, egress, result)
		if !ok {
			return
		}
		if result.Success {
			s.log.Info("failure cleared by recheck",
				"monitor_id", monitor.ID,
				"name", monitor.Name,
				"error_kind", firstFailure.ErrorKind,
			)
		} else {
			failureStartedAt = startedAt
			s.log.Info("failure confirmed after recheck",
				"monitor_id", monitor.ID,
				"name", monitor.Name,
				"error_kind", firstFailure.ErrorKind,
			)
		}
	}

	s.sendOutcome(outcome{
		monitorID:        monitorID,
		result:           result,
		checkedAt:        s.now().UTC(),
		failureStartedAt: failureStartedAt,
		generation:       generation,
		revision:         monitor.ConfigRevision,
		versioned:        true,
	})
	queued = true
}

func (s *Scheduler) probe(ctx context.Context, monitor model.Monitor, egress *outboundproxy.Config, timeout time.Duration) (model.CheckResult, bool) {
	select {
	case s.semaphore <- struct{}{}:
		defer func() { <-s.semaphore }()
	case <-ctx.Done():
		return model.CheckResult{}, false
	}

	checkCtx, cancel := context.WithTimeout(ctx, timeout)
	result, err := s.registry.CheckWithProxy(checkCtx, monitor, egress)
	cancel()
	if err != nil {
		result = model.CheckResult{
			ErrorKind:    model.ErrorKindInternal,
			ErrorMessage: truncateErrorText(err.Error()),
			MetaJSON:     "{}",
		}
	}
	if ctx.Err() != nil {
		return model.CheckResult{}, false
	}
	return result, true
}

func (s *Scheduler) shouldRecheck(monitor model.Monitor, result model.CheckResult) bool {
	if result.Success || monitor.Type == model.MonitorTypePush {
		return false
	}
	if monitor.State.Status == model.StatusDown {
		return false
	}
	if monitor.State.ConsecutiveFailures+1 < failedThreshold(monitor) {
		return false
	}
	switch result.ErrorKind {
	case model.ErrorKindInvalidConfig, model.ErrorKindInternal:
		return false
	}
	return true
}

func (s *Scheduler) recheckFailure(ctx context.Context, monitor model.Monitor, egress *outboundproxy.Config, first model.CheckResult) (model.CheckResult, bool) {
	if delay := s.recheckDelay; delay > 0 {
		timer := time.NewTimer(delay)
		select {
		case <-ctx.Done():
			timer.Stop()
			return first, false
		case <-timer.C:
		}
	}
	timeout := monitor.Timeout
	if s.recheckTimeout > 0 && timeout > s.recheckTimeout {
		timeout = s.recheckTimeout
	}
	result, ok := s.probe(ctx, monitor, egress, timeout)
	if !ok {
		return first, false
	}
	if result.Success {
		return result, true
	}
	return first, true
}

func (s *Scheduler) runPushMonitor(ctx context.Context, monitor model.Monitor) {
	tick := monitor.Interval
	if tick > time.Minute {
		tick = time.Minute
	}
	timer := time.NewTimer(s.initialDelay(tick))
	defer timer.Stop()

	for {
		select {
		case <-ctx.Done():
			return
		case <-timer.C:
		}
		s.executeSafely(ctx, monitor.ID)
		timer.Reset(tick)
	}
}

func (s *Scheduler) enqueuePushOutcomeVersioned(ctx context.Context, monitor model.Monitor, generation uint64, versioned bool) bool {
	token, err := s.store.PushTokenByMonitorID(ctx, monitor.ID)
	if errors.Is(err, store.ErrNotFound) || (err == nil && token.LastHeartbeat.IsZero()) {
		return false
	}
	if err != nil {
		s.log.Error("load push token", "monitor_id", monitor.ID, "error", err)
		return false
	}

	now := s.now().UTC()
	fresh := now.Sub(token.LastHeartbeat) <= monitor.Interval+monitor.Timeout
	result := model.CheckResult{
		Success:  fresh,
		Latency:  0,
		MetaJSON: fmt.Sprintf(`{"last_heartbeat_ms":%d}`, token.LastHeartbeat.UnixMilli()),
	}
	if !fresh {
		result.ErrorKind = model.ErrorKindHeartbeatTimeout
		result.ErrorMessage = fmt.Sprintf("no heartbeat since %s", token.LastHeartbeat.Format(time.RFC3339))
	}
	s.sendOutcome(outcome{
		monitorID:  monitor.ID,
		result:     result,
		checkedAt:  now,
		generation: generation,
		revision:   monitor.ConfigRevision,
		versioned:  versioned,
	})
	return true
}

func (s *Scheduler) sendOutcome(job outcome) {
	s.results <- job
}

func (s *Scheduler) resolveProxy(ctx context.Context, proxyID int64) (*outboundproxy.Config, error) {
	stored, err := s.store.ProxyByID(ctx, proxyID)
	if err != nil {
		return nil, fmt.Errorf("load proxy %d: %w", proxyID, err)
	}
	var decrypt func(string) (string, error)
	if s.cipher != nil {
		decrypt = s.cipher.Decrypt
	}
	config, err := outboundproxy.FromStored(stored, decrypt)
	if err != nil {
		return nil, fmt.Errorf("load proxy %d: %w", proxyID, err)
	}
	return config, nil
}
