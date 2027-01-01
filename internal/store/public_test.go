package store

import (
	"encoding/json"
	"testing"
	"time"

	"github.com/fynhq/windwatch/internal/model"
)

func createStoreHTTPMonitor(t *testing.T, st *Store, name string) int64 {
	t.Helper()
	now := time.Now().UTC()
	id, err := st.CreateMonitor(t.Context(), model.Monitor{
		Name: name, Type: model.MonitorTypeHTTP,
		HTTP:     &model.HTTPConfig{URL: "https://example.com", Method: "GET", ExpectedStatus: "200-299"},
		Interval: time.Minute, Timeout: time.Second, FailThreshold: 1, RecoverThreshold: 1,
		Enabled: true, NotifyEnabled: true,
	}, now)
	if err != nil {
		t.Fatalf("CreateMonitor: %v", err)
	}
	return id
}

func TestPrunePublicStatusMonitorIDs(t *testing.T) {
	st := newStoreTest(t)
	first := createStoreHTTPMonitor(t, st, "First")
	second := createStoreHTTPMonitor(t, st, "Second")
	raw, err := json.Marshal([]int64{first, second, 999, second, 0})
	if err != nil {
		t.Fatalf("Marshal: %v", err)
	}
	now := time.Now().UTC()
	if err := st.SetSettings(t.Context(), map[string]string{
		model.SettingPublicStatusMonitorIDs: string(raw),
	}, now); err != nil {
		t.Fatalf("SetSettings: %v", err)
	}
	if err := st.PrunePublicStatusMonitorIDs(t.Context(), now); err != nil {
		t.Fatalf("PrunePublicStatusMonitorIDs: %v", err)
	}
	values, err := st.Settings(t.Context())
	if err != nil {
		t.Fatalf("Settings: %v", err)
	}
	var ids []int64
	if err := json.Unmarshal([]byte(values[model.SettingPublicStatusMonitorIDs]), &ids); err != nil {
		t.Fatalf("Unmarshal: %v", err)
	}
	if len(ids) != 2 || ids[0] != first || ids[1] != second {
		t.Fatalf("pruned ids = %+v", ids)
	}

	if err := st.DeleteMonitor(t.Context(), second); err != nil {
		t.Fatalf("DeleteMonitor: %v", err)
	}
	if err := st.PrunePublicStatusMonitorIDs(t.Context(), now); err != nil {
		t.Fatalf("Prune after delete: %v", err)
	}
	values, err = st.Settings(t.Context())
	if err != nil {
		t.Fatalf("Settings after delete: %v", err)
	}
	if err := json.Unmarshal([]byte(values[model.SettingPublicStatusMonitorIDs]), &ids); err != nil {
		t.Fatalf("Unmarshal after delete: %v", err)
	}
	if len(ids) != 1 || ids[0] != first {
		t.Fatalf("ids after delete = %+v", ids)
	}
}

func TestMonitorIDsAreNotReused(t *testing.T) {
	st := newStoreTest(t)
	first := createStoreHTTPMonitor(t, st, "First")
	second := createStoreHTTPMonitor(t, st, "Second")
	if second <= first {
		t.Fatalf("ids are not increasing: %d, %d", first, second)
	}
	if err := st.DeleteMonitor(t.Context(), second); err != nil {
		t.Fatalf("DeleteMonitor: %v", err)
	}
	third := createStoreHTTPMonitor(t, st, "Third")
	if third <= second {
		t.Fatalf("reused monitor id %d after deleting %d", third, second)
	}
}

func TestOpenAppliesConnectionPragmas(t *testing.T) {
	st := newStoreTest(t)
	var foreignKeys, busyTimeout int
	if err := st.db.QueryRowContext(t.Context(), "PRAGMA foreign_keys").Scan(&foreignKeys); err != nil {
		t.Fatalf("foreign_keys: %v", err)
	}
	if err := st.db.QueryRowContext(t.Context(), "PRAGMA busy_timeout").Scan(&busyTimeout); err != nil {
		t.Fatalf("busy_timeout: %v", err)
	}
	if foreignKeys != 1 {
		t.Fatalf("foreign_keys = %d", foreignKeys)
	}
	if busyTimeout != 5000 {
		t.Fatalf("busy_timeout = %d", busyTimeout)
	}
	var encryptedColumns int
	if err := st.db.QueryRowContext(t.Context(),
		"SELECT COUNT(*) FROM pragma_table_info('settings') WHERE name = 'encrypted'").Scan(&encryptedColumns); err != nil {
		t.Fatalf("pragma_table_info: %v", err)
	}
	if encryptedColumns != 0 {
		t.Fatal("settings.encrypted was not removed")
	}
}

func TestDeleteNotificationsBefore(t *testing.T) {
	st := newStoreTest(t)
	now := time.Now().UTC()
	monitorID := createStoreHTTPMonitor(t, st, "Notification retention")
	claim := func(key, payload string, at time.Time) {
		t.Helper()
		ok, _, err := st.ClaimNotificationID(t.Context(), NotificationClaim{
			DedupeKey: key, Kind: model.NotificationKindDown, MonitorID: monitorID,
			Channel: "webhook", ChannelID: 1, ChannelName: "Old hook",
			MonitorName: "Notification retention", Target: "webhook", Payload: payload,
		}, at)
		if err != nil || !ok {
			t.Fatalf("claim %s: ok=%v err=%v", key, ok, err)
		}
	}
	claim("old-sent", "old", now.Add(-2*time.Hour))
	if err := st.CompleteNotification(t.Context(), "old-sent", "webhook", 1, "webhook", "sent", "", now.Add(-2*time.Hour)); err != nil {
		t.Fatalf("complete old sent: %v", err)
	}
	claim("old-pending", "pending", now.Add(-2*time.Hour))
	claim("new-sent", "new", now)
	if err := st.CompleteNotification(t.Context(), "new-sent", "webhook", 1, "webhook", "sent", "", now); err != nil {
		t.Fatalf("complete new sent: %v", err)
	}

	if err := st.DeleteNotificationsBefore(t.Context(), now.Add(-time.Hour)); err != nil {
		t.Fatalf("DeleteNotificationsBefore: %v", err)
	}
	var oldSent, oldPending, newSent int
	if err := st.db.QueryRowContext(t.Context(),
		"SELECT COUNT(*) FROM notify_log WHERE dedupe_key = 'old-sent'").Scan(&oldSent); err != nil {
		t.Fatalf("count old sent: %v", err)
	}
	if err := st.db.QueryRowContext(t.Context(),
		"SELECT COUNT(*) FROM notify_log WHERE dedupe_key = 'old-pending'").Scan(&oldPending); err != nil {
		t.Fatalf("count old pending: %v", err)
	}
	if err := st.db.QueryRowContext(t.Context(),
		"SELECT COUNT(*) FROM notify_log WHERE dedupe_key = 'new-sent'").Scan(&newSent); err != nil {
		t.Fatalf("count new sent: %v", err)
	}
	if oldSent != 0 || oldPending != 1 || newSent != 1 {
		t.Fatalf("counts oldSent=%d oldPending=%d newSent=%d", oldSent, oldPending, newSent)
	}
}

func TestCloseAndEnsureOpenDownEvent(t *testing.T) {
	st := newStoreTest(t)
	now := time.Now().UTC().Truncate(time.Millisecond)
	id := createStoreHTTPMonitor(t, st, "Down")
	state := model.MonitorState{
		Status: model.StatusDown, StatusSince: now, LastCheck: now, LastError: "boom", UpdatedAt: now,
	}
	event := &model.Event{MonitorID: id, Type: model.EventDown, StartedAt: now, MetaJSON: "{}"}
	if err := st.RecordCheck(t.Context(), model.Check{
		MonitorID: id, CheckedAt: now, Status: model.CheckDown, ErrorKind: model.ErrorKindNetwork,
		ErrorMessage: "boom", MetaJSON: "{}",
	}, state, event, false); err != nil {
		t.Fatalf("RecordCheck: %v", err)
	}
	if err := st.CloseOpenDownEvents(t.Context(), id, now.Add(time.Minute)); err != nil {
		t.Fatalf("CloseOpenDownEvents: %v", err)
	}
	events, err := st.RecentEvents(t.Context(), id, 10)
	if err != nil || len(events) != 1 || events[0].EndedAt == nil {
		t.Fatalf("events after close = %+v err=%v", events, err)
	}
	if err := st.EnsureOpenDownEvent(t.Context(), id, now.Add(2*time.Minute), "boom"); err != nil {
		t.Fatalf("EnsureOpenDownEvent: %v", err)
	}
	if err := st.EnsureOpenDownEvent(t.Context(), id, now.Add(3*time.Minute), "boom"); err != nil {
		t.Fatalf("EnsureOpenDownEvent second: %v", err)
	}
	events, err = st.RecentEvents(t.Context(), id, 10)
	if err != nil || len(events) != 2 || events[0].EndedAt != nil {
		t.Fatalf("events after ensure = %+v err=%v", events, err)
	}
	resetAt := now.Add(4 * time.Minute)
	if err := st.ResetMonitorCounters(t.Context(), id, resetAt); err != nil {
		t.Fatalf("ResetMonitorCounters: %v", err)
	}
	monitor, err := st.MonitorByID(t.Context(), id)
	if err != nil || monitor.State.StatusSince.UnixMilli() != resetAt.UnixMilli() {
		t.Fatalf("status since after reset = %+v err=%v", monitor.State, err)
	}
}

func TestUptimeAndRollupStatsForMonitors(t *testing.T) {
	st := newStoreTest(t)
	now := time.Now().UTC().Truncate(30 * time.Minute)
	first := createStoreHTTPMonitor(t, st, "First")
	second := createStoreHTTPMonitor(t, st, "Second")
	for _, id := range []int64{first, second} {
		if err := st.RecordCheck(t.Context(), model.Check{
			MonitorID: id, CheckedAt: now, Status: model.CheckUp, Latency: 10 * time.Millisecond, MetaJSON: "{}",
		}, model.MonitorState{
			Status: model.StatusUp, StatusSince: now, LastCheck: now, UpdatedAt: now,
		}, nil, false); err != nil {
			t.Fatalf("RecordCheck: %v", err)
		}
	}
	stats, err := st.UptimeStatsForMonitorsCombined(t.Context(), []int64{first, second}, now.Add(-time.Hour), now.Add(time.Minute))
	if err != nil {
		t.Fatalf("UptimeStatsForMonitorsCombined: %v", err)
	}
	if stats[first].Total != 1 || stats[second].Total != 1 {
		t.Fatalf("uptime stats = %+v", stats)
	}
	if err := st.AggregateHalfHourlyRollups(t.Context(), now, now.Add(30*time.Minute), now); err != nil {
		t.Fatalf("AggregateHalfHourlyRollups: %v", err)
	}
	rollup, err := st.RollupStatsForMonitors(t.Context(), []int64{first, second}, now, now.Add(30*time.Minute))
	if err != nil {
		t.Fatalf("RollupStatsForMonitors: %v", err)
	}
	if rollup[first].Total != 1 || rollup[second].Total != 1 {
		t.Fatalf("rollup stats = %+v", rollup)
	}
}

func TestUptimeStatsForMonitorsCombined(t *testing.T) {
	st := newStoreTest(t)
	now := time.Date(2026, 11, 4, 12, 15, 0, 0, time.UTC)
	first := createStoreHTTPMonitor(t, st, "First")
	second := createStoreHTTPMonitor(t, st, "Second")

	checks := []struct {
		monitorID int64
		at        time.Time
		status    string
		latency   time.Duration
	}{
		{first, now.Add(-40 * time.Minute), model.CheckUp, 10 * time.Millisecond},
		{second, now.Add(-40 * time.Minute), model.CheckDown, 20 * time.Millisecond},
		{first, now.Add(-10 * time.Minute), model.CheckWarning, 30 * time.Millisecond},
		{second, now.Add(-10 * time.Minute), model.CheckUp, 40 * time.Millisecond},
	}
	for _, check := range checks {
		if err := st.RecordCheck(t.Context(), model.Check{
			MonitorID: check.monitorID, CheckedAt: check.at, Status: check.status,
			Latency: check.latency, MetaJSON: "{}",
		}, model.MonitorState{
			Status: model.StatusUp, StatusSince: check.at, LastCheck: check.at, UpdatedAt: check.at,
		}, nil, false); err != nil {
			t.Fatalf("RecordCheck: %v", err)
		}
	}

	assertStats := func(label string) {
		t.Helper()
		stats, err := st.UptimeStatsForMonitorsCombined(t.Context(), []int64{first, second}, now.Add(-time.Hour), now)
		if err != nil {
			t.Fatalf("%s: UptimeStatsForMonitorsCombined: %v", label, err)
		}
		if stats[first].Total != 2 || stats[first].Up != 1 || stats[first].Warning != 1 || stats[first].Down != 0 {
			t.Fatalf("%s: first stats = %+v", label, stats[first])
		}
		if stats[first].AvgLatency != 20*time.Millisecond {
			t.Fatalf("%s: first latency = %s", label, stats[first].AvgLatency)
		}
		if stats[second].Total != 2 || stats[second].Up != 1 || stats[second].Warning != 0 || stats[second].Down != 1 {
			t.Fatalf("%s: second stats = %+v", label, stats[second])
		}
		if stats[second].AvgLatency != 30*time.Millisecond {
			t.Fatalf("%s: second latency = %s", label, stats[second].AvgLatency)
		}
	}

	assertStats("raw fallback")

	if err := st.AggregateHalfHourlyRollups(t.Context(), now.Add(-time.Hour), now.Truncate(30*time.Minute), now); err != nil {
		t.Fatalf("AggregateHalfHourlyRollups: %v", err)
	}
	assertStats("rollup plus tail")
}

func TestUnreferencedCertificateCleanup(t *testing.T) {
	st := newStoreTest(t)
	now := time.Now().UTC()
	if err := upsertCertificate(t.Context(), st.db, model.CertificateInfo{
		Fingerprint: "cert-fp", Subject: "CN=example", Issuer: "CA", NotAfter: now.Add(30 * 24 * time.Hour),
	}, now); err != nil {
		t.Fatalf("upsertCertificate: %v", err)
	}
	if err := st.DeleteUnreferencedCertificates(t.Context(), now.Add(time.Hour)); err != nil {
		t.Fatalf("DeleteUnreferencedCertificates: %v", err)
	}
	var certCount int
	if err := st.db.QueryRowContext(t.Context(),
		"SELECT COUNT(*) FROM cert_info WHERE fingerprint = 'cert-fp'").Scan(&certCount); err != nil {
		t.Fatalf("count certificate: %v", err)
	}
	if certCount != 0 {
		t.Fatal("certificate was not cleaned up")
	}
}

func TestClaimNotificationIDRequiresExistingMonitorAndPersistsContext(t *testing.T) {
	st := newStoreTest(t)
	now := time.Date(2026, 12, 1, 12, 0, 0, 0, time.UTC)
	claim := NotificationClaim{
		DedupeKey: model.StateNotificationKey(model.NotificationKindDown, 1, now),
		Kind:      model.NotificationKindDown, MonitorID: 0,
		Channel: "webhook", ChannelID: 1, ChannelName: "Hook",
		MonitorName: "Monitor", Target: "target", Payload: "payload",
	}
	if ok, id, err := st.ClaimNotificationID(t.Context(), claim, now); err != nil || ok || id != 0 {
		t.Fatalf("claim without monitor id: ok=%v id=%d err=%v", ok, id, err)
	}
	claim.MonitorID = 99999
	if ok, id, err := st.ClaimNotificationID(t.Context(), claim, now); err != nil || ok || id != 0 {
		t.Fatalf("claim for missing monitor: ok=%v id=%d err=%v", ok, id, err)
	}
	var count int
	if err := st.db.QueryRowContext(t.Context(), "SELECT COUNT(*) FROM notify_log").Scan(&count); err != nil {
		t.Fatalf("count notify_log: %v", err)
	}
	if count != 0 {
		t.Fatalf("rejected claims inserted %d rows", count)
	}

	monitorID := createStoreHTTPMonitor(t, st, "Claim monitor")
	claim.MonitorID = monitorID
	claim.DedupeKey = model.StateNotificationKey(model.NotificationKindDown, monitorID, now)
	ok, id, err := st.ClaimNotificationID(t.Context(), claim, now)
	if err != nil || !ok || id <= 0 {
		t.Fatalf("valid claim: ok=%v id=%d err=%v", ok, id, err)
	}
	if duplicate, duplicateID, err := st.ClaimNotificationID(t.Context(), claim, now); err != nil || duplicate || duplicateID != 0 {
		t.Fatalf("duplicate claim: ok=%v id=%d err=%v", duplicate, duplicateID, err)
	}
	logs, err := st.PendingNotifications(t.Context(), 10)
	if err != nil || len(logs) != 1 {
		t.Fatalf("PendingNotifications = %+v err=%v", logs, err)
	}
	entry := logs[0]
	if entry.ID != id || entry.DedupeKey != claim.DedupeKey ||
		entry.Kind != model.NotificationKindDown || entry.MonitorID != monitorID ||
		entry.Channel != "webhook" || entry.ChannelID != 1 || entry.Target != "target" {
		t.Fatalf("stored notification log = %+v", entry)
	}
}

func TestHasEarlierPendingStateNotificationStructuredKindsAndLegacyPrefix(t *testing.T) {
	st := newStoreTest(t)
	now := time.Date(2026, 12, 1, 12, 0, 0, 0, time.UTC)
	monitorID := createStoreHTTPMonitor(t, st, "State ordering")
	otherID := createStoreHTTPMonitor(t, st, "State ordering other")
	const channelID int64 = 9
	claim := func(key, kind, target string, targetMonitorID int64) int64 {
		t.Helper()
		ok, id, err := st.ClaimNotificationID(t.Context(), NotificationClaim{
			DedupeKey: key, Kind: kind, MonitorID: targetMonitorID,
			Channel: "webhook", ChannelID: channelID, ChannelName: "Hook",
			MonitorName: "State ordering", Target: target, Payload: "payload",
		}, now)
		if err != nil || !ok || id <= 0 {
			t.Fatalf("ClaimNotificationID(%q): ok=%v id=%d err=%v", key, ok, id, err)
		}
		return id
	}

	scenarios := []struct {
		name string
		kind string
		want bool
	}{
		{"warn_cert", model.NotificationKindWarnCert, false},
		{"warn_domain", model.NotificationKindWarnDomain, false},
		{"remind_warning", model.NotificationKindRemindWarning, false},
		{"down", model.NotificationKindDown, true},
		{"up", model.NotificationKindUp, true},
		{"remind_down", model.NotificationKindRemindDown, true},
	}
	for _, scenario := range scenarios {
		target := "structured-" + scenario.name
		claim(scenario.kind+":earlier:"+scenario.name, scenario.kind, target, monitorID)
		laterID := claim("down:later:"+scenario.name, model.NotificationKindDown, target, monitorID)
		older, err := st.HasEarlierPendingStateNotification(t.Context(), laterID, monitorID, channelID, target)
		if err != nil || older != scenario.want {
			t.Fatalf("%s earlier pending = %v err=%v, want %v", scenario.name, older, err, scenario.want)
		}
	}

	sentTarget := "structured-sent"
	const sentKey = "down:sent"
	claim(sentKey, model.NotificationKindDown, sentTarget, monitorID)
	if err := st.CompleteNotification(t.Context(), sentKey, "webhook", channelID, sentTarget, "sent", "", now); err != nil {
		t.Fatalf("CompleteNotification: %v", err)
	}
	laterID := claim("up:after-sent", model.NotificationKindUp, sentTarget, monitorID)
	if older, err := st.HasEarlierPendingStateNotification(t.Context(), laterID, monitorID, channelID, sentTarget); err != nil || older {
		t.Fatalf("sent earlier notification blocked = %v err=%v, want false", older, err)
	}

	otherTarget := "structured-other-monitor"
	claim("down:other-monitor", model.NotificationKindDown, otherTarget, otherID)
	laterID = claim("down:after-other-monitor", model.NotificationKindDown, otherTarget, monitorID)
	if older, err := st.HasEarlierPendingStateNotification(t.Context(), laterID, monitorID, channelID, otherTarget); err != nil || older {
		t.Fatalf("other monitor notification blocked = %v err=%v, want false", older, err)
	}

	orderTarget := "structured-order"
	firstID := claim("down:order-first", model.NotificationKindDown, orderTarget, monitorID)
	secondID := claim("up:order-second", model.NotificationKindUp, orderTarget, monitorID)
	if older, err := st.HasEarlierPendingStateNotification(t.Context(), firstID, monitorID, channelID, orderTarget); err != nil || older {
		t.Fatalf("first ordered notification blocked = %v err=%v, want false", older, err)
	}
	if older, err := st.HasEarlierPendingStateNotification(t.Context(), secondID, monitorID, channelID, orderTarget); err != nil || !older {
		t.Fatalf("second ordered notification blocked = %v err=%v, want true", older, err)
	}

	insertLegacy := func(key, target string) {
		t.Helper()
		if _, err := st.db.ExecContext(t.Context(), `
			INSERT INTO notify_log (
				dedupe_key, channel, channel_id, channel_name, monitor_name, target, status, payload, created_at_ms
			) VALUES (?, 'webhook', ?, 'Hook', 'State ordering', ?, 'pending', 'payload', ?)
		`, key, channelID, target, now.UnixMilli()); err != nil {
			t.Fatalf("insert legacy notification %q: %v", key, err)
		}
	}
	legacyCases := []struct {
		name string
		key  string
		want bool
	}{
		{"down", model.StateNotificationKey(model.NotificationKindDown, monitorID, now), true},
		{"up", model.StateNotificationKey(model.NotificationKindUp, monitorID, now), true},
		{"remind_down", model.StateNotificationKey(model.NotificationKindRemindDown, monitorID, now), true},
		{"warn_cert", model.WarnCertNotificationKey(monitorID, "fp", 14, now), false},
		{"remind_warning", model.WarningReminderKey(monitorID, "ctx", now, 1), false},
		{"other", model.StateNotificationKey(model.NotificationKindDown, otherID, now), false},
	}
	for _, legacy := range legacyCases {
		target := "legacy-" + legacy.name
		insertLegacy(legacy.key, target)
		laterID := claim("down:legacy-later:"+legacy.name, model.NotificationKindDown, target, monitorID)
		older, err := st.HasEarlierPendingStateNotification(t.Context(), laterID, monitorID, channelID, target)
		if err != nil || older != legacy.want {
			t.Fatalf("legacy %s earlier pending = %v err=%v, want %v", legacy.name, older, err, legacy.want)
		}
	}
}
