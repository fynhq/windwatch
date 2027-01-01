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
		channel       model.NotificationChannel
		enabled       int
		webhookCipher string
		proxyID       sql.NullInt64
		createdAtMS   int64
		updatedAtMS   int64
	)
	err := row.Scan(
		&channel.ID, &channel.Name, &channel.Type, &channel.Language, &enabled,
		&channel.TelegramChatIDs, &webhookCipher, &channel.WebhookFormat, &channel.SecretEnc,
		&proxyID, &createdAtMS, &updatedAtMS,
	)
	if errors.Is(err, sql.ErrNoRows) {
		return model.NotificationChannel{}, ErrNotFound
	}
	if err != nil {
		return model.NotificationChannel{}, fmt.Errorf("scan notification channel: %w", err)
	}
	if webhookCipher != "" {
		channel.WebhookURL, err = s.openSecret(secret.StorageWebhookURL, channel.ID, webhookCipher)
		if err != nil {
			return model.NotificationChannel{}, fmt.Errorf("decrypt webhook URL: %w", err)
		}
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

func (s *Store) insertNotificationChannel(ctx context.Context, exec notificationChannelExecer, channel model.NotificationChannel, secretValue string, now time.Time) (int64, error) {
	if err := channel.Validate(); err != nil {
		return 0, err
	}
	result, err := exec.ExecContext(ctx, `
		INSERT INTO notification_channels (
			name, type, language, enabled, telegram_chat_ids, webhook_url, webhook_format, secret_enc,
			proxy_id, created_at_ms, updated_at_ms
		) VALUES (?, ?, ?, ?, ?, '', ?, '', ?, ?, ?)
	`,
		strings.TrimSpace(channel.Name), channel.Type, channel.ResolvedLanguage(), boolInt(channel.Enabled),
		strings.TrimSpace(channel.TelegramChatIDs), channel.ResolvedWebhookFormat(), channel.ProxyID,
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
	webhookURL := ""
	if channel.WebhookURL != "" {
		webhookURL, err = s.sealSecret(secret.StorageWebhookURL, id, channel.WebhookURL)
		if err != nil {
			return 0, fmt.Errorf("encrypt webhook URL: %w", err)
		}
	}
	secretEnc := ""
	if secretValue != "" {
		purpose, err := channelSecretPurpose(channel.Type)
		if err != nil {
			return 0, err
		}
		secretEnc, err = s.sealSecret(purpose, id, secretValue)
		if err != nil {
			return 0, fmt.Errorf("encrypt notification channel secret: %w", err)
		}
	}
	if webhookURL != "" || secretEnc != "" {
		if _, err := exec.ExecContext(ctx, `
			UPDATE notification_channels SET webhook_url = ?, secret_enc = ? WHERE id = ?
		`, webhookURL, secretEnc, id); err != nil {
			return 0, fmt.Errorf("store notification channel secrets: %w", err)
		}
	}
	return id, nil
}

func (s *Store) CreateNotificationChannel(ctx context.Context, channel model.NotificationChannel, secretValue string, now time.Time) (int64, error) {
	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return 0, fmt.Errorf("begin notification channel creation: %w", err)
	}
	defer tx.Rollback()
	id, err := s.insertNotificationChannel(ctx, tx, channel, secretValue, now)
	if err != nil {
		return 0, err
	}
	if err := tx.Commit(); err != nil {
		return 0, fmt.Errorf("commit notification channel creation: %w", err)
	}
	return id, nil
}

func (s *Store) CreateNotificationChannelWithAutoLink(ctx context.Context, channel model.NotificationChannel, secretValue string, now time.Time) (int64, error) {
	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return 0, fmt.Errorf("begin notification channel creation: %w", err)
	}
	defer tx.Rollback()

	var existing int
	if err := tx.QueryRowContext(ctx, "SELECT COUNT(*) FROM notification_channels").Scan(&existing); err != nil {
		return 0, fmt.Errorf("count notification channels: %w", err)
	}
	id, err := s.insertNotificationChannel(ctx, tx, channel, secretValue, now)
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

func (s *Store) UpdateNotificationChannel(ctx context.Context, channel model.NotificationChannel, secretValue *string, now time.Time) error {
	if err := channel.Validate(); err != nil {
		return err
	}
	webhookURL := ""
	var err error
	if channel.WebhookURL != "" {
		webhookURL, err = s.sealSecret(secret.StorageWebhookURL, channel.ID, channel.WebhookURL)
		if err != nil {
			return fmt.Errorf("encrypt webhook URL: %w", err)
		}
	}
	var result sql.Result
	if secretValue == nil {
		result, err = s.db.ExecContext(ctx, `
			UPDATE notification_channels SET
				name = ?, type = ?, language = ?, enabled = ?, telegram_chat_ids = ?, webhook_url = ?,
				webhook_format = ?, proxy_id = ?, updated_at_ms = ?
			WHERE id = ?
		`,
			strings.TrimSpace(channel.Name), channel.Type, channel.ResolvedLanguage(), boolInt(channel.Enabled),
			strings.TrimSpace(channel.TelegramChatIDs), webhookURL,
			channel.ResolvedWebhookFormat(), channel.ProxyID, now.UTC().UnixMilli(), channel.ID,
		)
	} else {
		secretEnc := ""
		if *secretValue != "" {
			purpose, purposeErr := channelSecretPurpose(channel.Type)
			if purposeErr != nil {
				return purposeErr
			}
			secretEnc, err = s.sealSecret(purpose, channel.ID, *secretValue)
			if err != nil {
				return fmt.Errorf("encrypt notification channel secret: %w", err)
			}
		}
		result, err = s.db.ExecContext(ctx, `
			UPDATE notification_channels SET
				name = ?, type = ?, language = ?, enabled = ?, telegram_chat_ids = ?, webhook_url = ?,
				webhook_format = ?, secret_enc = ?, proxy_id = ?, updated_at_ms = ?
			WHERE id = ?
		`,
			strings.TrimSpace(channel.Name), channel.Type, channel.ResolvedLanguage(), boolInt(channel.Enabled),
			strings.TrimSpace(channel.TelegramChatIDs), webhookURL,
			channel.ResolvedWebhookFormat(), secretEnc, channel.ProxyID, now.UTC().UnixMilli(), channel.ID,
		)
	}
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

func channelSecretPurpose(channelType model.NotificationChannelType) (secret.StoragePurpose, error) {
	switch channelType {
	case model.NotificationChannelTelegram:
		return secret.StorageTelegramToken, nil
	case model.NotificationChannelWebhook:
		return secret.StorageWebhookSecret, nil
	default:
		return "", fmt.Errorf("unsupported notification channel type %q", channelType)
	}
}

func (s *Store) NotificationChannelSecret(channel model.NotificationChannel) (string, error) {
	if channel.SecretEnc == "" {
		return "", nil
	}
	purpose, err := channelSecretPurpose(channel.Type)
	if err != nil {
		return "", err
	}
	return s.openSecret(purpose, channel.ID, channel.SecretEnc)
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
