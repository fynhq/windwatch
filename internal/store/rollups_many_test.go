package store

import (
	"context"
	"errors"
	"fmt"
	"reflect"
	"testing"
	"time"

	"github.com/fynhq/windwatch/internal/model"
)

func seedRollupWindow(t *testing.T, st *Store, monitorID int64, at time.Time, total, up, warning, down int, latencySum int64) {
	t.Helper()
	if _, err := st.db.Exec(`
		INSERT INTO rollups (
			monitor_id, resolution_seconds, bucket_start_ms, total, up, warning, down, latency_sum_ms, updated_at_ms
		) VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?)
	`, monitorID, HalfHourlyResolutionSeconds, at.UnixMilli(), total, up, warning, down, latencySum, at.UnixMilli()); err != nil {
		t.Fatalf("seed rollup: %v", err)
	}
}

func seedRawCheck(t *testing.T, st *Store, monitorID int64, at time.Time, status string, latency int64) {
	t.Helper()
	if _, err := st.db.Exec(`
		INSERT INTO checks (monitor_id, checked_at_ms, status, latency_ms, meta_json) VALUES (?, ?, ?, ?, '{}')
	`, monitorID, at.UnixMilli(), status, latency); err != nil {
		t.Fatalf("seed raw check: %v", err)
	}
}

func TestUptimeStatsForMonitorsCombinedManyMatchesSingleWindows(t *testing.T) {
	ctx := context.Background()
	st, err := Open(":memory:")
	if err != nil {
		t.Fatalf("Open: %v", err)
	}
	defer st.Close()
	if err := st.Migrate(ctx); err != nil {
		t.Fatalf("Migrate: %v", err)
	}
	now := time.Date(2026, 10, 29, 12, 17, 0, 0, time.UTC)
	var ids []int64
	for index := 0; index < 3; index++ {
		id, err := st.CreateMonitor(ctx, model.Monitor{
			Name: fmt.Sprintf("rollup-%d", index), Type: model.MonitorTypeTCP,
			TCP: &model.TCPConfig{Host: "127.0.0.1", Port: 9000 + index}, Interval: time.Minute, Timeout: 10 * time.Second,
			FailThreshold: 2, RecoverThreshold: 1, Enabled: true, NotifyEnabled: true,
		}, now.Add(-100*24*time.Hour))
		if err != nil {
			t.Fatalf("CreateMonitor: %v", err)
		}
		ids = append(ids, id)
	}
	lastBucket := now.Add(-47 * time.Minute).Truncate(30 * time.Minute)
	for _, id := range ids {
		for offset := 0; offset < 8; offset++ {
			bucket := lastBucket.Add(-time.Duration(offset) * 30 * time.Minute)
			seedRollupWindow(t, st, id, bucket, 10+offset, 6, 2, 2, int64((20+offset)*10))
		}
		seedRawCheck(t, st, id, now.Add(-12*time.Minute), model.CheckUp, 25)
		seedRawCheck(t, st, id, now.Add(-2*time.Minute), model.CheckWarning, 35)
	}
	sinces := []time.Time{
		now.Add(-10 * time.Minute),
		now.Add(-90 * time.Minute),
		now.Add(-24 * time.Hour),
		now.Add(-90 * 24 * time.Hour),
	}
	combined, err := st.UptimeStatsForMonitorsCombinedMany(ctx, ids, sinces, now)
	if err != nil {
		t.Fatalf("UptimeStatsForMonitorsCombinedMany: %v", err)
	}
	lastStart, hasLast, err := st.LastRollupStart(ctx)
	if err != nil {
		t.Fatalf("LastRollupStart: %v", err)
	}
	for index, since := range sinces {
		want, err := st.uptimeStatsForMonitorsCombinedWithLast(ctx, ids, since, now, lastStart, hasLast)
		if err != nil {
			t.Fatalf("single window %d: %v", index, err)
		}
		if !reflect.DeepEqual(combined[index], want) {
			t.Fatalf("window %d = %#v, want %#v", index, combined[index], want)
		}
	}
}

func TestUptimeStatsForMonitorsCombinedManyWithoutRollups(t *testing.T) {
	ctx := context.Background()
	st, err := Open(":memory:")
	if err != nil {
		t.Fatalf("Open: %v", err)
	}
	defer st.Close()
	if err := st.Migrate(ctx); err != nil {
		t.Fatalf("Migrate: %v", err)
	}
	now := time.Date(2026, 10, 29, 12, 17, 0, 0, time.UTC)
	id, err := st.CreateMonitor(ctx, model.Monitor{
		Name: "raw", Type: model.MonitorTypeTCP, TCP: &model.TCPConfig{Host: "127.0.0.1", Port: 9000},
		Interval: time.Minute, Timeout: 10 * time.Second, FailThreshold: 2, RecoverThreshold: 1, Enabled: true, NotifyEnabled: true,
	}, now.Add(-48*time.Hour))
	if err != nil {
		t.Fatalf("CreateMonitor: %v", err)
	}
	seedRawCheck(t, st, id, now.Add(-5*time.Minute), model.CheckUp, 10)
	seedRawCheck(t, st, id, now.Add(-40*time.Minute), model.CheckWarning, 20)
	seedRawCheck(t, st, id, now.Add(-2*time.Hour), model.CheckDown, 30)
	seedRawCheck(t, st, id, now.Add(-30*time.Hour), model.CheckUp, 40)
	sinces := []time.Time{now.Add(-10 * time.Minute), now.Add(-time.Hour), now.Add(-24 * time.Hour), now.Add(-48 * time.Hour)}
	combined, err := st.UptimeStatsForMonitorsCombinedMany(ctx, []int64{id}, sinces, now)
	if err != nil {
		t.Fatalf("UptimeStatsForMonitorsCombinedMany: %v", err)
	}
	lastStart, hasLast, err := st.LastRollupStart(ctx)
	if err != nil {
		t.Fatalf("LastRollupStart: %v", err)
	}
	for index, since := range sinces {
		want, err := st.uptimeStatsForMonitorsCombinedWithLast(ctx, []int64{id}, since, now, lastStart, hasLast)
		if err != nil {
			t.Fatalf("single window %d: %v", index, err)
		}
		if !reflect.DeepEqual(combined[index], want) {
			t.Fatalf("window %d = %#v, want %#v", index, combined[index], want)
		}
	}
}

func TestUptimeStatsForMonitorsCombinedManyFailure(t *testing.T) {
	ctx := context.Background()
	st, err := Open(":memory:")
	if err != nil {
		t.Fatalf("Open: %v", err)
	}
	if err := st.Migrate(ctx); err != nil {
		t.Fatalf("Migrate: %v", err)
	}
	if err := st.Close(); err != nil {
		t.Fatalf("Close: %v", err)
	}
	if _, err := st.UptimeStatsForMonitorsCombinedMany(ctx, []int64{1}, []time.Time{time.Now().Add(-time.Hour)}, time.Now()); err == nil {
		t.Fatal("expected closed store error")
	} else if errors.Is(err, context.Canceled) {
		t.Fatalf("unexpected cancellation error: %v", err)
	}
}

func seedCombinedManyBenchmark(b *testing.B) (*Store, []int64, []time.Time, time.Time) {
	b.Helper()
	ctx := context.Background()
	st, err := Open(":memory:")
	if err != nil {
		b.Fatalf("Open: %v", err)
	}
	b.Cleanup(func() { _ = st.Close() })
	if err := st.Migrate(ctx); err != nil {
		b.Fatalf("Migrate: %v", err)
	}
	now := time.Now().UTC().Truncate(30 * time.Minute)
	const monitorCount = 50
	ids := make([]int64, 0, monitorCount)
	for index := 0; index < monitorCount; index++ {
		id, err := st.CreateMonitor(ctx, model.Monitor{
			Name: fmt.Sprintf("bench-%d", index), Type: model.MonitorTypeTCP,
			TCP: &model.TCPConfig{Host: "127.0.0.1", Port: 9000 + index}, Interval: time.Minute, Timeout: 10 * time.Second,
			FailThreshold: 2, RecoverThreshold: 1, Enabled: true, NotifyEnabled: true,
		}, now.Add(-90*24*time.Hour))
		if err != nil {
			b.Fatalf("CreateMonitor: %v", err)
		}
		ids = append(ids, id)
	}
	tx, err := st.db.BeginTx(ctx, nil)
	if err != nil {
		b.Fatalf("begin seed: %v", err)
	}
	statement, err := tx.PrepareContext(ctx, `
		INSERT INTO rollups (
			monitor_id, resolution_seconds, bucket_start_ms, total, up, warning, down, latency_sum_ms, updated_at_ms
		) VALUES (?, ?, ?, ?, ?, 0, 0, ?, ?)
	`)
	if err != nil {
		_ = tx.Rollback()
		b.Fatalf("prepare seed: %v", err)
	}
	for _, monitorID := range ids {
		for bucket := 0; bucket < 90*48; bucket++ {
			at := now.Add(-time.Duration(bucket+1) * 30 * time.Minute)
			if _, err := statement.ExecContext(ctx, monitorID, HalfHourlyResolutionSeconds, at.UnixMilli(), 60, 60, 1200, at.UnixMilli()); err != nil {
				_ = statement.Close()
				_ = tx.Rollback()
				b.Fatalf("seed rollup: %v", err)
			}
		}
		if _, err := tx.ExecContext(ctx, `
			INSERT INTO checks (monitor_id, checked_at_ms, status, latency_ms, meta_json) VALUES (?, ?, 'up', 20, '{}')
		`, monitorID, now.Add(-time.Minute).UnixMilli()); err != nil {
			_ = statement.Close()
			_ = tx.Rollback()
			b.Fatalf("seed raw: %v", err)
		}
	}
	if err := statement.Close(); err != nil {
		_ = tx.Rollback()
		b.Fatalf("close seed: %v", err)
	}
	if err := tx.Commit(); err != nil {
		b.Fatalf("commit seed: %v", err)
	}
	sinces := []time.Time{now.Add(-24 * time.Hour), now.Add(-7 * 24 * time.Hour), now.Add(-30 * 24 * time.Hour), now.Add(-90 * 24 * time.Hour)}
	return st, ids, sinces, now
}

func BenchmarkUptimeStatsForMonitorsCombinedMany(b *testing.B) {
	st, ids, sinces, now := seedCombinedManyBenchmark(b)
	ctx := context.Background()
	b.ReportAllocs()
	b.ResetTimer()
	for i := 0; i < b.N; i++ {
		if _, err := st.UptimeStatsForMonitorsCombinedMany(ctx, ids, sinces, now); err != nil {
			b.Fatalf("UptimeStatsForMonitorsCombinedMany: %v", err)
		}
	}
}
