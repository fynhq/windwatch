package store

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"strings"
	"time"

	"github.com/fynhq/windwatch/internal/model"
	"github.com/fynhq/windwatch/internal/secret"
	"modernc.org/sqlite"
)

var ErrNotificationChannelNameTaken = errors.New("notification channel name already exists")

const notificationChannelSelect = `
	SELECT id, name, type, language, enabled, telegram_chat_ids, webhook_url, webhook_format,
	       secret_enc, proxy_id, created_at_ms, updated_at_ms
	FROM notification_channels
`

func (s *Store) scanNotificationChannel(row scanner) (model.NotificationChannel, error) {
	var (
		channel     model.NotificationChannel
		enabled     int
		webhookURL  string
		proxyID     sql.NullInt64
		createdAtMS int64
		updatedAtMS int64
	)
	err := row.Scan(
		&channel.ID, &channel.Name, &channel.Type, &channel.Language, &enabled,
		&channel.TelegramChatIDs, &webhookURL, &channel.WebhookFormat, &channel.SecretEnc,
		&proxyID, &createdAtMS, &updatedAtMS,
	)
	if errors.Is(err, sql.ErrNoRows) {
		return model.NotificationChannel{}, ErrNotFound
	}
	if err != nil {
		return model.NotificationChannel{}, fmt.Errorf("scan notification channel: %w", err)
	}
	channel.WebhookURL, err = s.decodeWebhookURL(webhookURL)
	if err != nil {
		return model.NotificationChannel{}, err
	}
	channel.Enabled = enabled != 0
	if proxyID.Valid {
		id := proxyID.Int64
		channel.ProxyID = &id
	}
	channel.CreatedAt = time.UnixMilli(createdAtMS).UTC()
	channel.UpdatedAt = time.UnixMilli(updatedAtMS).UTC()
	return channel, nil
}

func (s *Store) encodeWebhookURL(value string) (string, error) {
	value = strings.TrimSpace(value)
	if value == "" || s.cipher == nil || secret.IsCiphertext(value) {
		return value, nil
	}
	encrypted, err := s.cipher.Encrypt(value)
	if err != nil {
		return "", fmt.Errorf("encrypt webhook URL: %w", err)
	}
	return encrypted, nil
}

func (s *Store) decodeWebhookURL(value string) (string, error) {
	if value == "" || s.cipher == nil || !secret.IsCiphertext(value) {
		return value, nil
	}
	decrypted, err := s.cipher.Decrypt(value)
	if err != nil {
		return "", fmt.Errorf("decrypt webhook URL: %w", err)
	}
	return decrypted, nil
}

func (s *Store) EncryptLegacyWebhookURLs(ctx context.Context) error {
	if s.cipher == nil {
		return nil
	}
	rows, err := s.db.QueryContext(ctx, "SELECT id, webhook_url FROM notification_channels WHERE webhook_url <> ''")
	if err != nil {
		return fmt.Errorf("list webhook URLs: %w", err)
	}
	type legacyChannel struct {
		id         int64
		webhookURL string
	}
	var legacy []legacyChannel
	for rows.Next() {
		var entry legacyChannel
		if err := rows.Scan(&entry.id, &entry.webhookURL); err != nil {
			rows.Close()
			return fmt.Errorf("scan webhook URL: %w", err)
		}
		if !secret.IsCiphertext(entry.webhookURL) {
			legacy = append(legacy, entry)
		}
	}
	if err := rows.Err(); err != nil {
		rows.Close()
		return fmt.Errorf("iterate webhook URLs: %w", err)
	}
	if err := rows.Close(); err != nil {
		return fmt.Errorf("close webhook URLs: %w", err)
	}
	for _, entry := range legacy {
		encrypted, err := s.encodeWebhookURL(entry.webhookURL)
		if err != nil {
			return err
		}
		if _, err := s.db.ExecContext(ctx,
			"UPDATE notification_channels SET webhook_url = ? WHERE id = ?", encrypted, entry.id,
		); err != nil {
			return fmt.Errorf("update webhook URL: %w", err)
		}
	}
	return nil
}

func (s *Store) ListNotificationChannels(ctx context.Context) ([]model.NotificationChannel, error) {
	rows, err := s.reader().QueryContext(ctx, notificationChannelSelect+" ORDER BY id ASC")
	if err != nil {
		return nil, fmt.Errorf("list notification channels: %w", err)
	}
	defer rows.Close()

	var channels []model.NotificationChannel
	for rows.Next() {
		channel, err := s.scanNotificationChannel(rows)
		if err != nil {
			return nil, err
		}
		channels = append(channels, channel)
	}
	if err := rows.Err(); err != nil {
		return nil, fmt.Errorf("iterate notification channels: %w", err)
	}
	return channels, nil
}

func (s *Store) NotificationChannelByID(ctx context.Context, id int64) (model.NotificationChannel, error) {
	return s.scanNotificationChannel(s.reader().QueryRowContext(ctx, notificationChannelSelect+" WHERE id = ?", id))
}

type notificationChannelExecer interface {
	ExecContext(context.Context, string, ...any) (sql.Result, error)
}

func (s *Store) insertNotificationChannel(ctx context.Context, exec notificationChannelExecer, channel model.NotificationChannel, now time.Time) (int64, error) {
	if err := channel.Validate(); err != nil {
		return 0, err
	}
	webhookURL, err := s.encodeWebhookURL(channel.WebhookURL)
	if err != nil {
		return 0, err
	}
	result, err := exec.ExecContext(ctx, `
		INSERT INTO notification_channels (
			name, type, language, enabled, telegram_chat_ids, webhook_url, webhook_format, secret_enc,
			proxy_id, created_at_ms, updated_at_ms
		) VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?)
	`,
		strings.TrimSpace(channel.Name), channel.Type, channel.ResolvedLanguage(), boolInt(channel.Enabled),
		strings.TrimSpace(channel.TelegramChatIDs), webhookURL,
		channel.ResolvedWebhookFormat(), channel.SecretEnc, channel.ProxyID,
		now.UTC().UnixMilli(), now.UTC().UnixMilli(),
	)
	if err != nil {
		if isUniqueConstraint(err) {
			return 0, ErrNotificationChannelNameTaken
		}
		return 0, fmt.Errorf("insert notification channel: %w", err)
	}
	id, err := result.LastInsertId()
	if err != nil {
		return 0, fmt.Errorf("read notification channel id: %w", err)
	}
	return id, nil
}

func (s *Store) CreateNotificationChannel(ctx context.Context, channel model.NotificationChannel, now time.Time) (int64, error) {
	return s.insertNotificationChannel(ctx, s.db, channel, now)
}

func (s *Store) CreateNotificationChannelWithAutoLink(ctx context.Context, channel model.NotificationChannel, now time.Time) (int64, error) {
	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return 0, fmt.Errorf("begin notification channel creation: %w", err)
	}
	defer tx.Rollback()

	var existing int
	if err := tx.QueryRowContext(ctx, "SELECT COUNT(*) FROM notification_channels").Scan(&existing); err != nil {
		return 0, fmt.Errorf("count notification channels: %w", err)
	}
	id, err := s.insertNotificationChannel(ctx, tx, channel, now)
	if err != nil {
		return 0, err
	}
	if existing == 0 {
		if err := linkNotificationChannelToUnlinkedMonitors(ctx, tx, id); err != nil {
			return 0, err
		}
	}
	if err := tx.Commit(); err != nil {
		return 0, fmt.Errorf("commit notification channel creation: %w", err)
	}
	return id, nil
}

func (s *Store) UpdateNotificationChannel(ctx context.Context, channel model.NotificationChannel, now time.Time) error {
	if err := channel.Validate(); err != nil {
		return err
	}
	webhookURL, err := s.encodeWebhookURL(channel.WebhookURL)
	if err != nil {
		return err
	}
	result, err := s.db.ExecContext(ctx, `
		UPDATE notification_channels SET
			name = ?, type = ?, language = ?, enabled = ?, telegram_chat_ids = ?, webhook_url = ?,
			webhook_format = ?, secret_enc = ?, proxy_id = ?, updated_at_ms = ?
		WHERE id = ?
	`,
		strings.TrimSpace(channel.Name), channel.Type, channel.ResolvedLanguage(), boolInt(channel.Enabled),
		strings.TrimSpace(channel.TelegramChatIDs), webhookURL,
		channel.ResolvedWebhookFormat(), channel.SecretEnc, channel.ProxyID, now.UTC().UnixMilli(), channel.ID,
	)
	if err != nil {
		if isUniqueConstraint(err) {
			return ErrNotificationChannelNameTaken
		}
		return fmt.Errorf("update notification channel: %w", err)
	}
	affected, err := result.RowsAffected()
	if err != nil {
		return fmt.Errorf("update notification channel rows: %w", err)
	}
	if affected == 0 {
		return ErrNotFound
	}
	return nil
}

func (s *Store) DeleteNotificationChannel(ctx context.Context, id int64) error {
	result, err := s.db.ExecContext(ctx, "DELETE FROM notification_channels WHERE id = ?", id)
	if err != nil {
		return fmt.Errorf("delete notification channel: %w", err)
	}
	affected, err := result.RowsAffected()
	if err != nil {
		return fmt.Errorf("delete notification channel rows: %w", err)
	}
	if affected == 0 {
		return ErrNotFound
	}
	return nil
}

func linkNotificationChannelToUnlinkedMonitors(ctx context.Context, tx *sql.Tx, channelID int64) error {
	rows, err := tx.QueryContext(ctx, `
		SELECT m.id
		FROM monitors m
		WHERE m.notify_enabled = 1
		  AND NOT EXISTS (
			SELECT 1 FROM monitor_notifications mn WHERE mn.monitor_id = m.id
		  )
		ORDER BY m.id ASC
	`)
	if err != nil {
		return fmt.Errorf("list unlinked monitors: %w", err)
	}
	var ids []int64
	for rows.Next() {
		var id int64
		if err := rows.Scan(&id); err != nil {
			rows.Close()
			return fmt.Errorf("scan unlinked monitor: %w", err)
		}
		ids = append(ids, id)
	}
	if err := rows.Err(); err != nil {
		rows.Close()
		return fmt.Errorf("iterate unlinked monitors: %w", err)
	}
	if err := rows.Close(); err != nil {
		return fmt.Errorf("close unlinked monitors: %w", err)
	}
	for _, id := range ids {
		if _, err := tx.ExecContext(ctx, `
			INSERT INTO monitor_notifications (monitor_id, channel_id) VALUES (?, ?)
		`, id, channelID); err != nil {
			return fmt.Errorf("link notification channel: %w", err)
		}
	}
	return nil
}

func (s *Store) EnabledNotificationChannelIDsForMonitor(ctx context.Context, monitorID int64) ([]int64, error) {
	rows, err := s.reader().QueryContext(ctx, `
		SELECT mn.channel_id
		FROM monitor_notifications mn
		JOIN notification_channels c ON c.id = mn.channel_id
		WHERE mn.monitor_id = ? AND c.enabled = 1
		ORDER BY mn.channel_id ASC
	`, monitorID)
	if err != nil {
		return nil, fmt.Errorf("list enabled notification channels: %w", err)
	}
	defer rows.Close()

	var ids []int64
	for rows.Next() {
		var id int64
		if err := rows.Scan(&id); err != nil {
			return nil, fmt.Errorf("scan enabled notification channel: %w", err)
		}
		ids = append(ids, id)
	}
	if err := rows.Err(); err != nil {
		return nil, fmt.Errorf("iterate enabled notification channels: %w", err)
	}
	return ids, nil
}

const (
	sqliteConstraintUnique     = 2067
	sqliteConstraintPrimaryKey = 1555
)

func isUniqueConstraint(err error) bool {
	var sqliteErr *sqlite.Error
	if errors.As(err, &sqliteErr) {
		return sqliteErr.Code() == sqliteConstraintUnique || sqliteErr.Code() == sqliteConstraintPrimaryKey
	}
	return false
}
