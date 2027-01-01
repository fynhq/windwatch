package secret

import (
	"os"
	"path/filepath"
	"testing"
)

func TestStorageCipherBindsPurposeAndRecord(t *testing.T) {
	key := make([]byte, 32)
	for i := range key {
		key[i] = byte(i)
	}
	c, err := NewCipher(key)
	if err != nil {
		t.Fatalf("NewCipher: %v", err)
	}
	blob, err := c.Seal(StorageProxyPassword, 7, "proxy-secret")
	if err != nil {
		t.Fatalf("Seal: %v", err)
	}
	plain, err := c.Open(StorageProxyPassword, 7, blob)
	if err != nil || plain != "proxy-secret" {
		t.Fatalf("Open = %q err=%v", plain, err)
	}
	if _, err := c.Open(StorageProxyPassword, 8, blob); err == nil {
		t.Fatal("ciphertext accepted for another record")
	}
	if _, err := c.Open(StorageTelegramToken, 7, blob); err == nil {
		t.Fatal("ciphertext accepted for another purpose")
	}
	if _, err := c.DecryptLegacyV1(blob); err == nil {
		t.Fatal("legacy decrypt accepted a v3 value")
	}
	if _, err := c.DecryptWithPurpose("proxy-form", blob); err == nil {
		t.Fatal("form decrypt accepted a v3 value")
	}
	if _, err := c.Seal(StorageProxyPassword, 0, "secret"); err == nil {
		t.Fatal("record id 0 was accepted")
	}
}

func TestStorageMarkerValidationAndPermissions(t *testing.T) {
	dir := filepath.Join(t.TempDir(), "data")
	path := filepath.Join(dir, "secret.state")
	key := make([]byte, 32)
	for i := range key {
		key[i] = byte(i + 1)
	}
	status, err := ReadStorageMarker(path, key)
	if err != nil || status != StorageMarkerMissing {
		t.Fatalf("missing marker = %v err=%v", status, err)
	}
	if err := WriteStorageMarker(path, key); err != nil {
		t.Fatalf("WriteStorageMarker: %v", err)
	}
	status, err = ReadStorageMarker(path, key)
	if err != nil || status != StorageMarkerValid {
		t.Fatalf("valid marker = %v err=%v", status, err)
	}
	info, err := os.Stat(path)
	if err != nil {
		t.Fatalf("Stat: %v", err)
	}
	if info.Mode().Perm()&0o077 != 0 {
		t.Fatalf("marker permissions = %o", info.Mode().Perm())
	}
	other := append([]byte(nil), key...)
	other[0] ^= 0xff
	status, err = ReadStorageMarker(path, other)
	if err != nil || status != StorageMarkerMismatch {
		t.Fatalf("mismatched marker = %v err=%v", status, err)
	}
	if err := WriteStorageMarker(path, other); err != nil {
		t.Fatalf("replace marker: %v", err)
	}
	status, err = ReadStorageMarker(path, other)
	if err != nil || status != StorageMarkerValid {
		t.Fatalf("replaced marker = %v err=%v", status, err)
	}
}
