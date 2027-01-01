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

const proxySelect = `
	SELECT id, name, type, address, username, password_enc, created_at_ms, updated_at_ms
	FROM proxies
`

var ErrProxyNameTaken = errors.New("proxy name already exists")

func scanProxy(row scanner) (model.Proxy, error) {
	var (
		proxy       model.Proxy
		createdAtMS int64
		updatedAtMS int64
	)
	err := row.Scan(
		&proxy.ID, &proxy.Name, &proxy.Type, &proxy.Address,
		&proxy.Username, &proxy.PasswordEnc, &createdAtMS, &updatedAtMS,
	)
	if errors.Is(err, sql.ErrNoRows) {
		return model.Proxy{}, ErrNotFound
	}
	if err != nil {
		return model.Proxy{}, fmt.Errorf("scan proxy: %w", err)
	}
	proxy.CreatedAt = time.UnixMilli(createdAtMS).UTC()
	proxy.UpdatedAt = time.UnixMilli(updatedAtMS).UTC()
	return proxy, nil
}

func (s *Store) ListProxies(ctx context.Context) ([]model.Proxy, error) {
	rows, err := s.reader().QueryContext(ctx, proxySelect+" ORDER BY id ASC")
	if err != nil {
		return nil, fmt.Errorf("list proxies: %w", err)
	}
	defer rows.Close()

	var proxies []model.Proxy
	for rows.Next() {
		proxy, err := scanProxy(rows)
		if err != nil {
			return nil, err
		}
		proxies = append(proxies, proxy)
	}
	if err := rows.Err(); err != nil {
		return nil, fmt.Errorf("iterate proxies: %w", err)
	}
	return proxies, nil
}

func (s *Store) ProxyByID(ctx context.Context, id int64) (model.Proxy, error) {
	return scanProxy(s.reader().QueryRowContext(ctx, proxySelect+" WHERE id = ?", id))
}

func (s *Store) CreateProxy(ctx context.Context, proxy model.Proxy, password string, now time.Time) (int64, error) {
	if err := proxy.Validate(); err != nil {
		return 0, err
	}
	now = now.UTC()
	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return 0, fmt.Errorf("begin proxy creation: %w", err)
	}
	defer tx.Rollback()
	result, err := tx.ExecContext(ctx, `
		INSERT INTO proxies (name, type, address, username, password_enc, created_at_ms, updated_at_ms)
		VALUES (?, ?, ?, ?, '', ?, ?)
	`,
		proxy.Name, proxy.Type, proxy.Address, proxy.Username, now.UnixMilli(), now.UnixMilli(),
	)
	if err != nil {
		if isUniqueConstraint(err) {
			return 0, ErrProxyNameTaken
		}
		return 0, fmt.Errorf("insert proxy: %w", err)
	}
	id, err := result.LastInsertId()
	if err != nil {
		return 0, fmt.Errorf("read proxy id: %w", err)
	}
	if password != "" {
		encrypted, err := s.sealSecret(secret.StorageProxyPassword, id, password)
		if err != nil {
			return 0, fmt.Errorf("encrypt proxy password: %w", err)
		}
		if _, err := tx.ExecContext(ctx, "UPDATE proxies SET password_enc = ? WHERE id = ?", encrypted, id); err != nil {
			return 0, fmt.Errorf("store proxy password: %w", err)
		}
	}
	if err := tx.Commit(); err != nil {
		return 0, fmt.Errorf("commit proxy creation: %w", err)
	}
	return id, nil
}

func (s *Store) UpdateProxy(ctx context.Context, proxy model.Proxy, password *string, now time.Time) error {
	if err := proxy.Validate(); err != nil {
		return err
	}
	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return fmt.Errorf("begin proxy update: %w", err)
	}
	defer tx.Rollback()

	var result sql.Result
	if password == nil {
		result, err = tx.ExecContext(ctx, `
			UPDATE proxies
			SET name = ?, type = ?, address = ?, username = ?, updated_at_ms = ?
			WHERE id = ?
		`, proxy.Name, proxy.Type, proxy.Address, proxy.Username, now.UTC().UnixMilli(), proxy.ID)
	} else {
		encrypted := ""
		if *password != "" {
			encrypted, err = s.sealSecret(secret.StorageProxyPassword, proxy.ID, *password)
			if err != nil {
				return fmt.Errorf("encrypt proxy password: %w", err)
			}
		}
		result, err = tx.ExecContext(ctx, `
			UPDATE proxies
			SET name = ?, type = ?, address = ?, username = ?, password_enc = ?, updated_at_ms = ?
			WHERE id = ?
		`, proxy.Name, proxy.Type, proxy.Address, proxy.Username, encrypted, now.UTC().UnixMilli(), proxy.ID)
	}
	if err != nil {
		if isUniqueConstraint(err) {
			return ErrProxyNameTaken
		}
		return fmt.Errorf("update proxy: %w", err)
	}
	affected, err := result.RowsAffected()
	if err != nil {
		return fmt.Errorf("update proxy rows: %w", err)
	}
	if affected == 0 {
		return ErrNotFound
	}
	if err := bumpMonitorsForProxy(ctx, tx, proxy.ID, now); err != nil {
		return err
	}
	if err := tx.Commit(); err != nil {
		return fmt.Errorf("commit proxy update: %w", err)
	}
	return nil
}

func (s *Store) ProxyPassword(ctx context.Context, proxy model.Proxy) (string, error) {
	if proxy.PasswordEnc == "" {
		return "", nil
	}
	return s.openSecret(secret.StorageProxyPassword, proxy.ID, proxy.PasswordEnc)
}

func (s *Store) ProxyConnection(ctx context.Context, id int64) (model.Proxy, string, error) {
	proxy, err := s.ProxyByID(ctx, id)
	if err != nil {
		return model.Proxy{}, "", err
	}
	password, err := s.ProxyPassword(ctx, proxy)
	if err != nil {
		return model.Proxy{}, "", err
	}
	return proxy, password, nil
}

func (s *Store) DeleteProxy(ctx context.Context, id int64) error {
	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return fmt.Errorf("begin proxy delete: %w", err)
	}
	defer tx.Rollback()

	if err := bumpMonitorsForProxy(ctx, tx, id, time.Now().UTC()); err != nil {
		return err
	}
	result, err := tx.ExecContext(ctx, "DELETE FROM proxies WHERE id = ?", id)
	if err != nil {
		return fmt.Errorf("delete proxy: %w", err)
	}
	affected, err := result.RowsAffected()
	if err != nil {
		return fmt.Errorf("delete proxy rows: %w", err)
	}
	if affected == 0 {
		return ErrNotFound
	}
	if err := tx.Commit(); err != nil {
		return fmt.Errorf("commit proxy delete: %w", err)
	}
	return nil
}

func bumpMonitorsForProxy(ctx context.Context, tx *sql.Tx, proxyID int64, now time.Time) error {
	if _, err := tx.ExecContext(ctx, `
		UPDATE monitors
		SET config_revision = config_revision + 1, updated_at_ms = ?
		WHERE proxy_id = ?
	`, now.UTC().UnixMilli(), proxyID); err != nil {
		return fmt.Errorf("bump monitors for proxy %d: %w", proxyID, err)
	}
	return nil
}
