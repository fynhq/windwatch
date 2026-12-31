CREATE INDEX notification_outbox_monitor_order
    ON notification_outbox (monitor_id, created_at_ms, id);
