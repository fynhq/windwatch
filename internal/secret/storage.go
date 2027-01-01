package secret

import (
	"crypto/hmac"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strconv"
	"strings"
)

type StoragePurpose string

const (
	StorageProxyPassword StoragePurpose = "proxy-password"
	StorageTelegramToken StoragePurpose = "telegram-token"
	StorageWebhookSecret StoragePurpose = "webhook-secret"
	StorageWebhookURL    StoragePurpose = "webhook-url"
	StoragePushToken     StoragePurpose = "push-token"
)

const storageMarkerMessage = "windwatch-secret-storage-v3"

func storageAssociatedData(purpose StoragePurpose, recordID int64) []byte {
	return []byte("windwatch:" + string(purpose) + ":" + strconv.FormatInt(recordID, 10))
}

func (c *Cipher) Seal(purpose StoragePurpose, recordID int64, plaintext string) (string, error) {
	if recordID <= 0 {
		return "", errors.New("secret record id must be positive")
	}
	return c.seal(storageCipherPrefix, storageAssociatedData(purpose, recordID), plaintext)
}

func (c *Cipher) Open(purpose StoragePurpose, recordID int64, encoded string) (string, error) {
	if recordID <= 0 {
		return "", errors.New("secret record id must be positive")
	}
	return c.open(storageCipherPrefix, storageAssociatedData(purpose, recordID), encoded)
}

type StorageMarkerStatus int

const (
	StorageMarkerMissing StorageMarkerStatus = iota
	StorageMarkerValid
	StorageMarkerMismatch
)

func storageMarkerValue(key []byte) string {
	mac := hmac.New(sha256.New, key)
	mac.Write([]byte(storageMarkerMessage))
	return "v3:" + hex.EncodeToString(mac.Sum(nil))
}

func ReadStorageMarker(path string, key []byte) (StorageMarkerStatus, error) {
	data, err := os.ReadFile(path)
	if errors.Is(err, os.ErrNotExist) {
		return StorageMarkerMissing, nil
	}
	if err != nil {
		return StorageMarkerMissing, fmt.Errorf("read secret storage marker: %w", err)
	}
	expected := storageMarkerValue(key)
	if hmac.Equal([]byte(strings.TrimSpace(string(data))), []byte(expected)) {
		return StorageMarkerValid, nil
	}
	return StorageMarkerMismatch, nil
}

func WriteStorageMarker(path string, key []byte) error {
	dir := filepath.Dir(path)
	if err := os.MkdirAll(dir, 0o700); err != nil {
		return fmt.Errorf("create secret storage marker directory: %w", err)
	}
	temp, err := os.CreateTemp(dir, ".secret-state-*.tmp")
	if err != nil {
		return fmt.Errorf("create temporary secret storage marker: %w", err)
	}
	tempName := temp.Name()
	defer func() { _ = os.Remove(tempName) }()
	if err := temp.Chmod(0o600); err != nil {
		_ = temp.Close()
		return fmt.Errorf("set secret storage marker permissions: %w", err)
	}
	if _, err := temp.WriteString(storageMarkerValue(key) + "\n"); err != nil {
		_ = temp.Close()
		return fmt.Errorf("write secret storage marker: %w", err)
	}
	if err := temp.Sync(); err != nil {
		_ = temp.Close()
		return fmt.Errorf("sync secret storage marker: %w", err)
	}
	if err := temp.Close(); err != nil {
		return fmt.Errorf("close secret storage marker: %w", err)
	}
	if err := os.Rename(tempName, path); err != nil {
		if removeErr := os.Remove(path); removeErr != nil && !errors.Is(removeErr, os.ErrNotExist) {
			return fmt.Errorf("replace secret storage marker: %w", err)
		}
		if err := os.Rename(tempName, path); err != nil {
			return fmt.Errorf("install secret storage marker: %w", err)
		}
	}
	if err := syncDirectory(dir); err != nil {
		return fmt.Errorf("sync secret storage marker directory: %w", err)
	}
	return nil
}
