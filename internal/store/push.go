package store

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"time"

	"github.com/fynhq/windwatch/internal/model"
	"github.com/fynhq/windwatch/internal/secret"
)

const pushTokenSelect = `
	SELECT monitor_id, token_hash, token_enc, last_heartbeat_ms, created_at_ms
	FROM push_tokens
`

func scanPushToken(row scanner) (model.PushToken, error) {
	var (
		token         model.PushToken
		lastHeartbeat sql.NullInt64
		createdAtMS   int64
	)
	err := row.Scan(&token.MonitorID, &token.TokenHash, &token.TokenEnc, &lastHeartbeat, &createdAtMS)
	if errors.Is(err, sql.ErrNoRows) {
		return model.PushToken{}, ErrNotFound
	}
	if err != nil {
		return model.PushToken{}, fmt.Errorf("scan push token: %w", err)
	}
	if lastHeartbeat.Valid {
		token.LastHeartbeat = time.UnixMilli(lastHeartbeat.Int64).UTC()
	}
	token.CreatedAt = time.UnixMilli(createdAtMS).UTC()
	return token, nil
}

func (s *Store) PushTokenByHash(ctx context.Context, tokenHash string) (model.PushToken, error) {
	return scanPushToken(s.reader().QueryRowContext(ctx, pushTokenSelect+" WHERE token_hash = ?", tokenHash))
}

func (s *Store) PushTokenByMonitorID(ctx context.Context, monitorID int64) (model.PushToken, error) {
	return scanPushToken(s.reader().QueryRowContext(ctx, pushTokenSelect+" WHERE monitor_id = ?", monitorID))
}

func (s *Store) PushTokenPlaintext(ctx context.Context, monitorID int64) (string, error) {
	token, err := s.PushTokenByMonitorID(ctx, monitorID)
	if err != nil {
		return "", err
	}
	if token.TokenEnc == "" {
		return "", errors.New("push token is not configured")
	}
	return s.openSecret(secret.StoragePushToken, token.MonitorID, token.TokenEnc)
}

func (s *Store) ReplacePushToken(ctx context.Context, monitorID int64, token string, now time.Time) error {
	if token == "" {
		return errors.New("push token must not be empty")
	}
	tokenHash := secret.HashToken(token)
	tokenEnc, err := s.sealSecret(secret.StoragePushToken, monitorID, token)
	if err != nil {
		return fmt.Errorf("encrypt push token: %w", err)
	}
	now = now.UTC()
	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return fmt.Errorf("begin replace push token: %w", err)
	}
	defer tx.Rollback()

	if _, err := tx.ExecContext(ctx, `
		INSERT INTO push_tokens (monitor_id, token_hash, token_enc, created_at_ms)
		VALUES (?, ?, ?, ?)
		ON CONFLICT(monitor_id) DO UPDATE SET
			token_hash = excluded.token_hash,
			token_enc = excluded.token_enc,
			created_at_ms = excluded.created_at_ms,
			last_heartbeat_ms = NULL
	`, monitorID, tokenHash, tokenEnc, now.UnixMilli()); err != nil {
		return fmt.Errorf("replace push token: %w", err)
	}
	if err := resetMonitorToPending(ctx, tx, monitorID, now); err != nil {
		return err
	}
	if err := closeOpenDownEvents(ctx, tx, monitorID, now); err != nil {
		return err
	}
	if _, err := tx.ExecContext(ctx, `
		UPDATE monitors
		SET config_revision = config_revision + 1, updated_at_ms = ?
		WHERE id = ?
	`, now.UnixMilli(), monitorID); err != nil {
		return fmt.Errorf("bump monitor revision after push token replacement: %w", err)
	}
	if err := tx.Commit(); err != nil {
		return fmt.Errorf("commit replace push token: %w", err)
	}
	return nil
}

func (s *Store) RecordHeartbeatByTokenHash(ctx context.Context, tokenHash string, now time.Time) error {
	result, err := s.db.ExecContext(ctx, `
		UPDATE push_tokens
		SET last_heartbeat_ms = MAX(COALESCE(last_heartbeat_ms, 0), ?)
		WHERE token_hash = ?
		  AND EXISTS (
			SELECT 1 FROM monitors
			WHERE monitors.id = push_tokens.monitor_id
			  AND monitors.type = 'push'
			  AND monitors.enabled = 1
		  )
	`, now.UTC().UnixMilli(), tokenHash)
	if err != nil {
		return fmt.Errorf("record heartbeat: %w", err)
	}
	affected, err := result.RowsAffected()
	if err != nil {
		return fmt.Errorf("record heartbeat rows: %w", err)
	}
	if affected == 0 {
		return ErrNotFound
	}
	return nil
}
