package store

import (
	"testing"
	"time"

	"github.com/fynhq/windwatch/internal/model"
)

func TestDueNotificationOutboxPreservesPerMonitorOrder(t *testing.T) {
	st := newStoreTest(t)
	now := time.Date(2026, 12, 1, 12, 0, 0, 0, time.UTC)
	entries := []model.Notification{
		{Key: "down:10:100", MonitorID: 10, Kind: model.EventDown, OccurredAt: now},
		{Key: "down:20:150", MonitorID: 20, Kind: model.EventDown, OccurredAt: now.Add(500 * time.Millisecond)},
		{Key: "up:10:200", MonitorID: 10, Kind: model.EventUp, OccurredAt: now.Add(time.Second)},
	}
	for _, entry := range entries {
		if err := st.EnqueueNotificationOutbox(t.Context(), entry, entry.OccurredAt); err != nil {
			t.Fatalf("EnqueueNotificationOutbox(%s): %v", entry.Key, err)
		}
	}

	due, err := st.DueNotificationOutbox(t.Context(), now.Add(2*time.Second), 10)
	if err != nil {
		t.Fatalf("DueNotificationOutbox: %v", err)
	}
	if got := outboxKeys(due); len(got) != 2 || got[0] != "down:10:100" || got[1] != "down:20:150" {
		t.Fatalf("initial due entries = %v, want [down:10:100 down:20:150]", got)
	}

	first := due[0]
	if err := st.RescheduleNotificationOutbox(t.Context(), first.ID, "retry later", 1, now.Add(time.Minute)); err != nil {
		t.Fatalf("RescheduleNotificationOutbox: %v", err)
	}
	due, err = st.DueNotificationOutbox(t.Context(), now.Add(2*time.Second), 10)
	if err != nil {
		t.Fatalf("DueNotificationOutbox with retry: %v", err)
	}
	if got := outboxKeys(due); len(got) != 1 || got[0] != "down:20:150" {
		t.Fatalf("due entries while earlier monitor intent waits = %v, want [down:20:150]", got)
	}

	if err := st.CompleteNotificationOutbox(t.Context(), first.ID); err != nil {
		t.Fatalf("CompleteNotificationOutbox: %v", err)
	}
	due, err = st.DueNotificationOutbox(t.Context(), now.Add(2*time.Second), 10)
	if err != nil {
		t.Fatalf("DueNotificationOutbox after completion: %v", err)
	}
	if got := outboxKeys(due); len(got) != 2 || got[0] != "down:20:150" || got[1] != "up:10:200" {
		t.Fatalf("due entries after completion = %v, want [down:20:150 up:10:200]", got)
	}
}

func outboxKeys(entries []model.NotificationOutboxEntry) []string {
	keys := make([]string, 0, len(entries))
	for _, entry := range entries {
		keys = append(keys, entry.DedupeKey)
	}
	return keys
}
