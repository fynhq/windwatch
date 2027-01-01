ALTER TABLE notify_log ADD COLUMN monitor_id INTEGER NOT NULL DEFAULT 0;
ALTER TABLE notify_log ADD COLUMN kind TEXT NOT NULL DEFAULT '';

CREATE INDEX notify_log_state_order
    ON notify_log (monitor_id, status, channel_id, target, id);
