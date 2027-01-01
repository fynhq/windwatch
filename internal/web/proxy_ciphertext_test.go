package web

import (
	"fmt"
	"net/http"
	"net/url"
	"strings"
	"testing"

	"github.com/fynhq/windwatch/internal/secret"
)

func TestProxyFormRejectsForeignCiphertext(t *testing.T) {
	srv, st, testServer := newWebTestServer(t)
	client, csrf := setupAdminSession(t, testServer)

	legacyV1, err := srv.cipher.EncryptLegacyV1("victim-token")
	if err != nil {
		t.Fatalf("EncryptLegacyV1: %v", err)
	}
	wrongPurpose, err := srv.cipher.EncryptWithPurpose("other-purpose", "victim-token")
	if err != nil {
		t.Fatalf("EncryptWithPurpose: %v", err)
	}
	storedProxy, err := srv.cipher.Seal(secret.StorageProxyPassword, 1, "victim-token")
	if err != nil {
		t.Fatalf("Seal stored proxy: %v", err)
	}
	crossID, err := srv.cipher.Seal(secret.StorageProxyPassword, 2, "victim-token")
	if err != nil {
		t.Fatalf("Seal cross-ID proxy: %v", err)
	}
	crossField, err := srv.cipher.Seal(secret.StorageTelegramToken, 1, "victim-token")
	if err != nil {
		t.Fatalf("Seal cross-field secret: %v", err)
	}
	attacks := []struct {
		name       string
		ciphertext string
	}{
		{"legacy v1", legacyV1},
		{"wrong purpose v2", wrongPurpose},
		{"stored proxy v3", storedProxy},
		{"cross-ID stored proxy v3", crossID},
		{"cross-field telegram v3", crossField},
	}
	validFormCiphertext, err := srv.cipher.EncryptWithPurpose(proxyFormPurpose, "victim-token")
	if err != nil {
		t.Fatalf("EncryptWithPurpose form: %v", err)
	}
	if password, err := srv.proxyFormPassword(validFormCiphertext); err != nil || password != "victim-token" {
		t.Fatalf("valid form ciphertext password=%q err=%v", password, err)
	}
	for _, attack := range attacks {
		if _, err := srv.proxyFormPassword(attack.ciphertext); err == nil {
			t.Fatalf("%s ciphertext accepted by proxyFormPassword", attack.name)
		}
		response, err := client.PostForm(testServer.URL+"/settings/proxies/test", url.Values{
			"csrf_token":          {csrf},
			"name":                {"Replay"},
			"type":                {"http"},
			"address":             {"127.0.0.1:9"},
			"password_ciphertext": {attack.ciphertext},
		})
		if err != nil {
			t.Fatalf("%s POST proxy test: %v", attack.name, err)
		}
		body := readResponseBody(t, response)
		if response.StatusCode != http.StatusBadRequest || !strings.Contains(body, "The request could not be processed.") {
			t.Fatalf("%s ciphertext accepted on test: status=%d body=%s", attack.name, response.StatusCode, body)
		}
		response, err = client.PostForm(testServer.URL+"/settings/proxies", url.Values{
			"csrf_token":          {csrf},
			"name":                {"Replay"},
			"type":                {"http"},
			"address":             {"127.0.0.1:9"},
			"password_ciphertext": {attack.ciphertext},
		})
		if err != nil {
			t.Fatalf("%s POST proxy create: %v", attack.name, err)
		}
		body = readResponseBody(t, response)
		if response.StatusCode != http.StatusBadRequest || !strings.Contains(body, "The request could not be processed.") {
			t.Fatalf("%s ciphertext accepted on save: status=%d body=%s", attack.name, response.StatusCode, body)
		}
	}
	proxies, err := st.ListProxies(t.Context())
	if err != nil || len(proxies) != 0 {
		t.Fatalf("foreign ciphertext persisted: proxies=%+v err=%v", proxies, err)
	}
}

func TestProxyEndpointChangeRequiresNewPassword(t *testing.T) {
	_, st, testServer := newWebTestServer(t)
	client, csrf := setupAdminSession(t, testServer)
	response, err := client.PostForm(testServer.URL+"/settings/proxies", url.Values{
		"csrf_token": {csrf},
		"name":       {"Endpoint change"},
		"type":       {"http"},
		"address":    {"127.0.0.1:9"},
		"password":   {"secret"},
	})
	if err != nil {
		t.Fatalf("POST proxy create: %v", err)
	}
	_ = readResponseBody(t, response)
	proxies, err := st.ListProxies(t.Context())
	if err != nil || len(proxies) != 1 {
		t.Fatalf("proxies=%+v err=%v", proxies, err)
	}
	stored := proxies[0]
	for _, values := range []url.Values{
		{
			"csrf_token": {csrf},
			"name":       {"Endpoint change"},
			"type":       {"http"},
			"address":    {"127.0.0.1:10"},
		},
		{
			"csrf_token":          {csrf},
			"name":                {"Endpoint change"},
			"type":                {"http"},
			"address":             {"127.0.0.1:10"},
			"password_ciphertext": {stored.PasswordEnc},
		},
	} {
		response, err = client.PostForm(fmt.Sprintf("%s/settings/proxies/%d", testServer.URL, stored.ID), values)
		if err != nil {
			t.Fatalf("POST changed endpoint: %v", err)
		}
		body := readResponseBody(t, response)
		if response.StatusCode != http.StatusBadRequest || !strings.Contains(body, "Re-enter the proxy password") {
			t.Fatalf("changed endpoint status=%d body=%s", response.StatusCode, body)
		}
	}
	after, err := st.ProxyByID(t.Context(), stored.ID)
	if err != nil || after.Address != "127.0.0.1:9" || after.PasswordEnc != stored.PasswordEnc {
		t.Fatalf("proxy changed after rejected update: %+v err=%v", after, err)
	}
}

func TestProxyEditRoundTripKeepsStoredPassword(t *testing.T) {
	srv, st, testServer := newWebTestServer(t)
	client, csrf := setupAdminSession(t, testServer)
	response, err := client.PostForm(testServer.URL+"/settings/proxies", url.Values{
		"csrf_token": {csrf},
		"name":       {"Round trip"},
		"type":       {"http"},
		"address":    {"127.0.0.1:9"},
		"password":   {"store-me"},
	})
	if err != nil {
		t.Fatalf("POST proxy create: %v", err)
	}
	_ = readResponseBody(t, response)
	proxies, err := st.ListProxies(t.Context())
	if err != nil || len(proxies) != 1 {
		t.Fatalf("proxies=%+v err=%v", proxies, err)
	}
	stored := proxies[0]
	if password, err := srv.cipher.Open(secret.StorageProxyPassword, stored.ID, stored.PasswordEnc); err != nil || password != "store-me" {
		t.Fatalf("stored v3 password=%q err=%v", password, err)
	}
	response, err = client.PostForm(fmt.Sprintf("%s/settings/proxies/%d", testServer.URL, stored.ID), url.Values{
		"csrf_token": {csrf},
		"name":       {"Round trip"},
		"type":       {"http"},
		"address":    {"127.0.0.1:9"},
	})
	if err != nil {
		t.Fatalf("POST proxy update without password: %v", err)
	}
	body := readResponseBody(t, response)
	if response.StatusCode != http.StatusOK || !strings.Contains(body, "Outbound proxy updated.") {
		t.Fatalf("edit without password status=%d body=%s", response.StatusCode, body)
	}
	proxies, err = st.ListProxies(t.Context())
	if err != nil || len(proxies) != 1 {
		t.Fatalf("proxies after edit=%+v err=%v", proxies, err)
	}
	kept := proxies[0]
	if kept.PasswordEnc != stored.PasswordEnc {
		t.Fatal("edit without password replaced the stored ciphertext")
	}
	if password, err := st.ProxyPassword(t.Context(), kept); err != nil || password != "store-me" {
		t.Fatalf("stored password after edit=%q err=%v", password, err)
	}
	response, err = client.PostForm(fmt.Sprintf("%s/settings/proxies/%d", testServer.URL, stored.ID), url.Values{
		"csrf_token":          {csrf},
		"name":                {"Round trip"},
		"type":                {"http"},
		"address":             {"127.0.0.1:9"},
		"password_ciphertext": {stored.PasswordEnc},
	})
	if err != nil {
		t.Fatalf("POST proxy update with stored ciphertext: %v", err)
	}
	body = readResponseBody(t, response)
	if response.StatusCode != http.StatusBadRequest || !strings.Contains(body, "The request could not be processed.") {
		t.Fatalf("stored ciphertext accepted as form value: status=%d body=%s", response.StatusCode, body)
	}
	after, err := st.ProxyByID(t.Context(), stored.ID)
	if err != nil || after.PasswordEnc != stored.PasswordEnc {
		t.Fatalf("proxy changed after rejected stored ciphertext: %+v err=%v", after, err)
	}
	if password, err := st.ProxyPassword(t.Context(), after); err != nil || password != "store-me" {
		t.Fatalf("stored password after rejected update=%q err=%v", password, err)
	}
	response, err = client.PostForm(fmt.Sprintf("%s/settings/proxies/%d", testServer.URL, stored.ID), url.Values{
		"csrf_token": {csrf},
		"name":       {"Round trip"},
		"type":       {"http"},
		"address":    {"127.0.0.1:9"},
		"password":   {"new-store-me"},
	})
	if err != nil {
		t.Fatalf("POST proxy update with new password: %v", err)
	}
	body = readResponseBody(t, response)
	if response.StatusCode != http.StatusOK || !strings.Contains(body, "Outbound proxy updated.") {
		t.Fatalf("edit with new password status=%d body=%s", response.StatusCode, body)
	}
	changed, err := st.ProxyByID(t.Context(), stored.ID)
	if err != nil {
		t.Fatalf("ProxyByID after password change: %v", err)
	}
	if changed.PasswordEnc == stored.PasswordEnc {
		t.Fatal("password change kept the old ciphertext")
	}
	if password, err := srv.cipher.Open(secret.StorageProxyPassword, changed.ID, changed.PasswordEnc); err != nil || password != "new-store-me" {
		t.Fatalf("updated v3 password=%q err=%v", password, err)
	}
	if password, err := st.ProxyPassword(t.Context(), changed); err != nil || password != "new-store-me" {
		t.Fatalf("updated stored password=%q err=%v", password, err)
	}
}
