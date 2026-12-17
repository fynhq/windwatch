package secret

import (
	"crypto/aes"
	"crypto/cipher"
	"crypto/rand"
	"encoding/base64"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"
)

const cipherPrefix = "v1:"
const purposeCipherPrefix = "v2:"

type Cipher struct {
	aead cipher.AEAD
}

func IsCiphertext(value string) bool {
	return strings.HasPrefix(value, cipherPrefix) || strings.HasPrefix(value, purposeCipherPrefix)
}

func LoadOrCreateKeyWithStatus(path string) ([]byte, bool, error) {
	key, err := readSecretKey(path)
	if err == nil {
		return key, false, nil
	}
	if !errors.Is(err, os.ErrNotExist) {
		return nil, false, err
	}

	if err := os.MkdirAll(filepath.Dir(path), 0o700); err != nil {
		return nil, false, fmt.Errorf("create secret key directory: %w", err)
	}
	key = make([]byte, 32)
	if _, err := rand.Read(key); err != nil {
		return nil, false, fmt.Errorf("generate secret key: %w", err)
	}
	dir := filepath.Dir(path)
	temp, err := os.CreateTemp(dir, ".secret-*.tmp")
	if err != nil {
		return nil, false, fmt.Errorf("create temporary secret key: %w", err)
	}
	tempName := temp.Name()
	defer func() { _ = os.Remove(tempName) }()
	if err := temp.Chmod(0o600); err != nil {
		_ = temp.Close()
		return nil, false, fmt.Errorf("set temporary secret key permissions: %w", err)
	}
	if _, err := temp.Write(key); err != nil {
		_ = temp.Close()
		return nil, false, fmt.Errorf("write secret key: %w", err)
	}
	if err := temp.Sync(); err != nil {
		_ = temp.Close()
		return nil, false, fmt.Errorf("sync secret key: %w", err)
	}
	if err := temp.Close(); err != nil {
		return nil, false, fmt.Errorf("close secret key: %w", err)
	}
	if err := os.Link(tempName, path); err != nil {
		if errors.Is(err, os.ErrExist) {
			key, readErr := readSecretKey(path)
			return key, false, readErr
		}
		return nil, false, fmt.Errorf("install secret key atomically: %w", err)
	}
	if err := os.Remove(tempName); err != nil && !errors.Is(err, os.ErrNotExist) {
		return nil, false, fmt.Errorf("remove temporary secret key: %w", err)
	}
	if err := syncDirectory(dir); err != nil {
		return nil, false, fmt.Errorf("sync secret key directory: %w", err)
	}
	return key, true, nil
}

func syncDirectory(path string) error {
	dir, err := os.Open(path)
	if err != nil {
		return err
	}
	defer dir.Close()
	return dir.Sync()
}

func readSecretKey(path string) ([]byte, error) {
	key, err := os.ReadFile(path)
	if err != nil {
		if !errors.Is(err, os.ErrNotExist) {
			return nil, fmt.Errorf("read secret key: %w", err)
		}
		return nil, err
	}
	if len(key) != 32 {
		return nil, fmt.Errorf("secret key must be 32 bytes, got %d", len(key))
	}
	if err := os.Chmod(path, 0o600); err != nil {
		return nil, fmt.Errorf("set secret key permissions: %w", err)
	}
	return key, nil
}

func NewCipher(key []byte) (*Cipher, error) {
	if len(key) != 32 {
		return nil, fmt.Errorf("encryption key must be 32 bytes, got %d", len(key))
	}
	block, err := aes.NewCipher(key)
	if err != nil {
		return nil, fmt.Errorf("create aes cipher: %w", err)
	}
	aead, err := cipher.NewGCM(block)
	if err != nil {
		return nil, fmt.Errorf("create gcm: %w", err)
	}
	return &Cipher{aead: aead}, nil
}

func (c *Cipher) Encrypt(plaintext string) (string, error) {
	nonce := make([]byte, c.aead.NonceSize())
	if _, err := rand.Read(nonce); err != nil {
		return "", fmt.Errorf("generate encryption nonce: %w", err)
	}
	ciphertext := c.aead.Seal(nil, nonce, []byte(plaintext), nil)
	payload := append(nonce, ciphertext...)
	return cipherPrefix + base64.RawStdEncoding.EncodeToString(payload), nil
}

func (c *Cipher) Decrypt(encoded string) (string, error) {
	if !strings.HasPrefix(encoded, cipherPrefix) {
		return "", errors.New("unsupported encrypted value")
	}
	payload, err := base64.RawStdEncoding.DecodeString(strings.TrimPrefix(encoded, cipherPrefix))
	if err != nil {
		return "", fmt.Errorf("decode encrypted value: %w", err)
	}
	nonceSize := c.aead.NonceSize()
	if len(payload) < nonceSize {
		return "", errors.New("encrypted value is truncated")
	}
	plaintext, err := c.aead.Open(nil, payload[:nonceSize], payload[nonceSize:], nil)
	if err != nil {
		return "", fmt.Errorf("decrypt value: %w", err)
	}
	return string(plaintext), nil
}

func (c *Cipher) EncryptWithPurpose(purpose, plaintext string) (string, error) {
	nonce := make([]byte, c.aead.NonceSize())
	if _, err := rand.Read(nonce); err != nil {
		return "", fmt.Errorf("generate encryption nonce: %w", err)
	}
	ciphertext := c.aead.Seal(nil, nonce, []byte(plaintext), []byte(purpose))
	payload := append(nonce, ciphertext...)
	return purposeCipherPrefix + base64.RawStdEncoding.EncodeToString(payload), nil
}

func (c *Cipher) DecryptWithPurpose(purpose, encoded string) (string, error) {
	if !strings.HasPrefix(encoded, purposeCipherPrefix) {
		return "", errors.New("unsupported encrypted value")
	}
	payload, err := base64.RawStdEncoding.DecodeString(strings.TrimPrefix(encoded, purposeCipherPrefix))
	if err != nil {
		return "", fmt.Errorf("decode encrypted value: %w", err)
	}
	nonceSize := c.aead.NonceSize()
	if len(payload) < nonceSize {
		return "", errors.New("encrypted value is truncated")
	}
	plaintext, err := c.aead.Open(nil, payload[:nonceSize], payload[nonceSize:], []byte(purpose))
	if err != nil {
		return "", fmt.Errorf("decrypt value: %w", err)
	}
	return string(plaintext), nil
}
