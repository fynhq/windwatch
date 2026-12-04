package scheduler

import (
	"context"
	"fmt"
	"runtime/debug"
	"time"
)

const rollupLookback = 2 * time.Hour

func rollupStart(now, last time.Time, hasLast bool) time.Time {
	if hasLast {
		return last.Add(-rollupLookback)
	}
	return now.Add(-rawRetention).Truncate(30 * time.Minute)
}

func (s *Scheduler) maintain(ctx context.Context) {
	aggregate := func(now time.Time) error {
		untilHalfHour := now.Truncate(30 * time.Minute)
		sinceHalfHour := rollupStart(now, time.Time{}, false)
		if last, ok, err := s.store.LastRollupStart(ctx); err != nil {
			return err
		} else if ok {
			sinceHalfHour = rollupStart(now, last, true)
		}
		if untilHalfHour.After(sinceHalfHour) {
			if err := s.store.AggregateHalfHourlyRollups(ctx, sinceHalfHour, untilHalfHour, now); err != nil {
				return err
			}
		}
		return nil
	}
	pruneRollups := func(now time.Time) error {
		untilHalfHour := now.Truncate(30 * time.Minute)
		if err := s.store.DeleteRollupsBefore(ctx, untilHalfHour.Add(-halfHourlyRetention)); err != nil {
			return fmt.Errorf("delete old half-hourly rollups: %w", err)
		}
		return nil
	}
	cleanup := func() {
		now := s.now().UTC()
		if err := s.store.DeleteExpiredSessions(ctx, now); err != nil {
			s.log.Warn("delete expired sessions", "error", err)
		}
		if err := s.store.DeleteNotificationsBefore(ctx, now.Add(-notificationRetention)); err != nil {
			s.log.Warn("delete old notifications", "error", err)
		}
		if err := s.store.DeleteUnreferencedCertificates(ctx, now.Add(-certificateRetention)); err != nil {
			s.log.Warn("delete unreferenced certificates", "error", err)
		}
		if err := aggregate(now); err != nil {
			s.log.Error("aggregate rollups", "error", err)
			return
		}
		if err := pruneRollups(now); err != nil {
			s.log.Error("prune rollups", "error", err)
			return
		}
		if err := s.store.DeleteChecksBefore(ctx, now.Add(-rawRetention)); err != nil {
			s.log.Warn("delete old checks", "error", err)
		}
		if err := s.store.DeleteEventsBefore(ctx, now.Add(-eventRetention)); err != nil {
			s.log.Warn("delete old events", "error", err)
		}
		if checkpoint, err := s.store.CheckpointWAL(ctx); err != nil {
			s.log.Warn("checkpoint wal", "error", err)
		} else if checkpoint.Busy != 0 {
			s.log.Warn("wal checkpoint busy", "log_frames", checkpoint.LogFrames, "checkpointed", checkpoint.Checkpointed)
		}
		debug.FreeOSMemory()
	}
	cleanupSafely := func() {
		defer s.recoverTask("maintenance")
		cleanup()
	}
	aggregateSafely := func() {
		defer s.recoverTask("rollup")
		if err := aggregate(s.now().UTC()); err != nil {
			s.log.Error("aggregate rollups", "error", err)
		}
	}
	cleanupSafely()

	rollupTicker := time.NewTicker(rollupInterval)
	defer rollupTicker.Stop()
	cleanupTicker := time.NewTicker(6 * time.Hour)
	defer cleanupTicker.Stop()
	for {
		select {
		case <-ctx.Done():
			return
		case <-rollupTicker.C:
			aggregateSafely()
		case <-cleanupTicker.C:
			cleanupSafely()
		}
	}
}
