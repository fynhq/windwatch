package secret

import (
	"os"
	"path/filepath"
	"sync"
	"testing"
)

func TestLoadOrCreateKeyReportsCreation(t *testing.T) {
	path := filepath.Join(t.TempDir(), "secret.key")
	first, created, err := LoadOrCreateKeyWithStatus(path)
	if err != nil || !created {
		t.Fatalf("first load created=%v err=%v", created, err)
	}
	second, created, err := LoadOrCreateKeyWithStatus(path)
	if err != nil || created {
		t.Fatalf("second load created=%v err=%v", created, err)
	}
	if string(first) != string(second) {
		t.Fatal("stored key changed between loads")
	}
}

func TestCipherRoundTrip(t *testing.T) {
	key, _, err := LoadOrCreateKeyWithStatus(filepath.Join(t.TempDir(), "secret.key"))
	if err != nil {
		t.Fatalf("LoadOrCreateKey: %v", err)
	}
	cipher, err := NewCipher(key)
	if err != nil {
		t.Fatalf("NewCipher: %v", err)
	}
	encoded, err := cipher.EncryptLegacyV1("socks5-password")
	if err != nil {
		t.Fatalf("EncryptLegacyV1: %v", err)
	}
	if encoded == "socks5-password" {
		t.Fatal("value was not encrypted")
	}
	plaintext, err := cipher.DecryptLegacyV1(encoded)
	if err != nil {
		t.Fatalf("DecryptLegacyV1: %v", err)
	}
	if plaintext != "socks5-password" {
		t.Fatalf("DecryptLegacyV1 = %q", plaintext)
	}

	otherKey, _, err := LoadOrCreateKeyWithStatus(filepath.Join(t.TempDir(), "secret.key"))
	if err != nil {
		t.Fatalf("second LoadOrCreateKey: %v", err)
	}
	otherCipher, err := NewCipher(otherKey)
	if err != nil {
		t.Fatalf("second NewCipher: %v", err)
	}
	if _, err := otherCipher.DecryptLegacyV1(encoded); err == nil {
		t.Fatal("expected decryption with a different key to fail")
	}
}

func TestLoadOrCreateKeyConcurrentInitialization(t *testing.T) {
	path := filepath.Join(t.TempDir(), "secret.key")
	const workers = 16
	keys := make(chan string, workers)
	errors := make(chan error, workers)
	var wait sync.WaitGroup
	for i := 0; i < workers; i++ {
		wait.Add(1)
		go func() {
			defer wait.Done()
			key, _, err := LoadOrCreateKeyWithStatus(path)
			if err != nil {
				errors <- err
				return
			}
			keys <- string(key)
		}()
	}
	wait.Wait()
	close(keys)
	close(errors)
	for err := range errors {
		t.Fatalf("LoadOrCreateKey: %v", err)
	}
	var expected string
	for key := range keys {
		if expected == "" {
			expected = key
		}
		if key != expected {
			t.Fatal("concurrent initialization produced different keys")
		}
	}
	if len(expected) != 32 {
		t.Fatalf("key length = %d", len(expected))
	}
	if _, err := os.Stat(path); err != nil {
		t.Fatalf("Stat: %v", err)
	}
}

func TestLoadOrCreateKeyIsStableAndPrivate(t *testing.T) {
	path := filepath.Join(t.TempDir(), "nested", "secret.key")
	first, _, err := LoadOrCreateKeyWithStatus(path)
	if err != nil {
		t.Fatalf("LoadOrCreateKey: %v", err)
	}
	second, _, err := LoadOrCreateKeyWithStatus(path)
	if err != nil {
		t.Fatalf("second LoadOrCreateKey: %v", err)
	}
	if string(first) != string(second) {
		t.Fatal("key should persist between loads")
	}
	info, err := os.Stat(path)
	if err != nil {
		t.Fatalf("Stat: %v", err)
	}
	if info.Mode().Perm()&0o077 != 0 {
		t.Fatalf("key permissions = %o", info.Mode().Perm())
	}
	if err := os.Chmod(path, 0o644); err != nil {
		t.Fatalf("Chmod: %v", err)
	}
	if _, _, err := LoadOrCreateKeyWithStatus(path); err != nil {
		t.Fatalf("LoadOrCreateKey loose permissions: %v", err)
	}
	info, err = os.Stat(path)
	if err != nil {
		t.Fatalf("Stat after reload: %v", err)
	}
	if info.Mode().Perm()&0o077 != 0 {
		t.Fatalf("key permissions were not tightened: %o", info.Mode().Perm())
	}
}
