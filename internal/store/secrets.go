package store

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"strings"
	"time"

	"github.com/fynhq/windwatch/internal/secret"
)

type secretQueryer interface {
	QueryContext(context.Context, string, ...any) (*sql.Rows, error)
	ExecContext(context.Context, string, ...any) (sql.Result, error)
}

func (s *Store) sealSecret(purpose secret.StoragePurpose, recordID int64, plaintext string) (string, error) {
	if s.cipher == nil {
		return "", errors.New("secret key is not initialized")
	}
	return s.cipher.Seal(purpose, recordID, plaintext)
}

func (s *Store) openSecret(purpose secret.StoragePurpose, recordID int64, encoded string) (string, error) {
	if s.cipher == nil {
		return "", errors.New("secret key is not initialized")
	}
	return s.cipher.Open(purpose, recordID, encoded)
}

func (s *Store) HasV3Secrets(ctx context.Context) (bool, error) {
	var exists int
	if err := s.reader().QueryRowContext(ctx, `
		SELECT
			EXISTS(SELECT 1 FROM proxies WHERE password_enc <> '' AND substr(password_enc, 1, 3) = 'v3:') OR
			EXISTS(SELECT 1 FROM notification_channels WHERE (webhook_url <> '' AND substr(webhook_url, 1, 3) = 'v3:') OR (secret_enc <> '' AND substr(secret_enc, 1, 3) = 'v3:')) OR
			EXISTS(SELECT 1 FROM push_tokens WHERE token_enc <> '' AND substr(token_enc, 1, 3) = 'v3:')
	`).Scan(&exists); err != nil {
		return false, fmt.Errorf("inspect stored secrets: %w", err)
	}
	return exists != 0, nil
}

type SecretMigrationResult struct {
	Migrated int
	Warnings []error
}

func (s *Store) MigrateStoredSecrets(ctx context.Context, now time.Time) (SecretMigrationResult, error) {
	if s.cipher == nil {
		return SecretMigrationResult{}, errors.New("secret key is not initialized")
	}
	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return SecretMigrationResult{}, fmt.Errorf("begin secret migration: %w", err)
	}
	defer tx.Rollback()
	var result SecretMigrationResult
	if err := s.migrateProxySecrets(ctx, tx, now, &result); err != nil {
		return SecretMigrationResult{}, err
	}
	if err := s.migrateChannelSecrets(ctx, tx, now, &result); err != nil {
		return SecretMigrationResult{}, err
	}
	if err := s.migratePushTokens(ctx, tx, &result); err != nil {
		return SecretMigrationResult{}, err
	}
	if err := tx.Commit(); err != nil {
		return SecretMigrationResult{}, fmt.Errorf("commit secret migration: %w", err)
	}
	return result, nil
}

func (s *Store) legacySecretPlaintext(value string, allowPlaintext bool) (string, bool, error) {
	switch {
	case value == "" || strings.HasPrefix(value, "v3:"):
		return "", false, nil
	case strings.HasPrefix(value, "v1:"):
		plaintext, err := s.cipher.DecryptLegacyV1(value)
		if err != nil {
			return "", false, fmt.Errorf("decrypt legacy secret: %w", err)
		}
		return plaintext, true, nil
	case strings.HasPrefix(value, "v2:"):
		return "", false, errors.New("form-only encryption envelope in stored field")
	case allowPlaintext:
		return value, true, nil
	default:
		return "", false, errors.New("unsupported stored secret envelope")
	}
}

func (s *Store) migrateProxySecrets(ctx context.Context, tx secretQueryer, now time.Time, result *SecretMigrationResult) error {
	rows, err := tx.QueryContext(ctx, "SELECT id, password_enc FROM proxies WHERE password_enc <> ''")
	if err != nil {
		return fmt.Errorf("list proxy secrets for migration: %w", err)
	}
	type item struct {
		id    int64
		value string
	}
	var items []item
	for rows.Next() {
		var entry item
		if err := rows.Scan(&entry.id, &entry.value); err != nil {
			rows.Close()
			return fmt.Errorf("scan proxy secret for migration: %w", err)
		}
		items = append(items, entry)
	}
	if err := rows.Err(); err != nil {
		rows.Close()
		return fmt.Errorf("iterate proxy secrets for migration: %w", err)
	}
	if err := rows.Close(); err != nil {
		return fmt.Errorf("close proxy secrets for migration: %w", err)
	}
	for _, entry := range items {
		plaintext, migrate, err := s.legacySecretPlaintext(entry.value, false)
		if err != nil {
			result.Warnings = append(result.Warnings, fmt.Errorf("proxy %d password: %w", entry.id, err))
			continue
		}
		if !migrate {
			continue
		}
		encrypted, err := s.sealSecret(secret.StorageProxyPassword, entry.id, plaintext)
		if err != nil {
			return fmt.Errorf("encrypt migrated proxy password: %w", err)
		}
		if _, err := tx.ExecContext(ctx, "UPDATE proxies SET password_enc = ?, updated_at_ms = ? WHERE id = ?", encrypted, now.UTC().UnixMilli(), entry.id); err != nil {
			return fmt.Errorf("update migrated proxy password: %w", err)
		}
		result.Migrated++
	}
	return nil
}

func (s *Store) migrateChannelSecrets(ctx context.Context, tx secretQueryer, now time.Time, result *SecretMigrationResult) error {
	rows, err := tx.QueryContext(ctx, "SELECT id, type, webhook_url, secret_enc FROM notification_channels WHERE webhook_url <> '' OR secret_enc <> ''")
	if err != nil {
		return fmt.Errorf("list notification secrets for migration: %w", err)
	}
	type item struct {
		id         int64
		channel    string
		webhookURL string
		secretEnc  string
	}
	var items []item
	for rows.Next() {
		var entry item
		if err := rows.Scan(&entry.id, &entry.channel, &entry.webhookURL, &entry.secretEnc); err != nil {
			rows.Close()
			return fmt.Errorf("scan notification secret for migration: %w", err)
		}
		items = append(items, entry)
	}
	if err := rows.Err(); err != nil {
		rows.Close()
		return fmt.Errorf("iterate notification secrets for migration: %w", err)
	}
	if err := rows.Close(); err != nil {
		return fmt.Errorf("close notification secrets for migration: %w", err)
	}
	for _, entry := range items {
		nextURL := entry.webhookURL
		urlPlain, migrateURL, urlErr := s.legacySecretPlaintext(entry.webhookURL, true)
		if urlErr != nil {
			result.Warnings = append(result.Warnings, fmt.Errorf("notification channel %d webhook URL: %w", entry.id, urlErr))
		} else if migrateURL {
			encrypted, err := s.sealSecret(secret.StorageWebhookURL, entry.id, urlPlain)
			if err != nil {
				return fmt.Errorf("encrypt migrated webhook URL: %w", err)
			}
			nextURL = encrypted
		}

		nextSecret := entry.secretEnc
		secretPlain, migrateSecret, secretErr := s.legacySecretPlaintext(entry.secretEnc, false)
		if secretErr != nil {
			result.Warnings = append(result.Warnings, fmt.Errorf("notification channel %d secret: %w", entry.id, secretErr))
		} else if migrateSecret {
			var purpose secret.StoragePurpose
			switch entry.channel {
			case "telegram":
				purpose = secret.StorageTelegramToken
			case "webhook":
				purpose = secret.StorageWebhookSecret
			default:
				secretErr = fmt.Errorf("unsupported notification channel type %q", entry.channel)
			}
			if secretErr != nil {
				result.Warnings = append(result.Warnings, fmt.Errorf("notification channel %d secret: %w", entry.id, secretErr))
			} else {
				encrypted, err := s.sealSecret(purpose, entry.id, secretPlain)
				if err != nil {
					return fmt.Errorf("encrypt migrated notification secret: %w", err)
				}
				nextSecret = encrypted
			}
		}
		if nextURL == entry.webhookURL && nextSecret == entry.secretEnc {
			continue
		}
		if _, err := tx.ExecContext(ctx, `
			UPDATE notification_channels SET webhook_url = ?, secret_enc = ?, updated_at_ms = ? WHERE id = ?
		`, nextURL, nextSecret, now.UTC().UnixMilli(), entry.id); err != nil {
			return fmt.Errorf("update migrated notification secret: %w", err)
		}
		if migrateURL {
			result.Migrated++
		}
		if migrateSecret && nextSecret != entry.secretEnc {
			result.Migrated++
		}
	}
	return nil
}

func (s *Store) migratePushTokens(ctx context.Context, tx secretQueryer, result *SecretMigrationResult) error {
	rows, err := tx.QueryContext(ctx, "SELECT monitor_id, token_enc FROM push_tokens WHERE token_enc <> ''")
	if err != nil {
		return fmt.Errorf("list push tokens for migration: %w", err)
	}
	type item struct {
		monitorID int64
		value     string
	}
	var items []item
	for rows.Next() {
		var entry item
		if err := rows.Scan(&entry.monitorID, &entry.value); err != nil {
			rows.Close()
			return fmt.Errorf("scan push token for migration: %w", err)
		}
		items = append(items, entry)
	}
	if err := rows.Err(); err != nil {
		rows.Close()
		return fmt.Errorf("iterate push tokens for migration: %w", err)
	}
	if err := rows.Close(); err != nil {
		return fmt.Errorf("close push tokens for migration: %w", err)
	}
	for _, entry := range items {
		plaintext, migrate, err := s.legacySecretPlaintext(entry.value, false)
		if err != nil {
			result.Warnings = append(result.Warnings, fmt.Errorf("push monitor %d token: %w", entry.monitorID, err))
			continue
		}
		if !migrate {
			continue
		}
		encrypted, err := s.sealSecret(secret.StoragePushToken, entry.monitorID, plaintext)
		if err != nil {
			return fmt.Errorf("encrypt migrated push token: %w", err)
		}
		if _, err := tx.ExecContext(ctx, "UPDATE push_tokens SET token_enc = ? WHERE monitor_id = ?", encrypted, entry.monitorID); err != nil {
			return fmt.Errorf("update migrated push token: %w", err)
		}
		result.Migrated++
	}
	return nil
}
