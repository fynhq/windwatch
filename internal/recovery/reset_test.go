package recovery

import (
	"context"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/fynhq/windwatch/internal/model"
	"github.com/fynhq/windwatch/internal/secret"
	"github.com/fynhq/windwatch/internal/store"
)

func seedRecoveryDatabase(t *testing.T, users ...model.Admin) string {
	t.Helper()
	dir := t.TempDir()
	st, err := store.Open(filepath.Join(dir, "windwatch.db"))
	if err != nil {
		t.Fatalf("store.Open: %v", err)
	}
	if err := st.Migrate(t.Context()); err != nil {
		_ = st.Close()
		t.Fatalf("Migrate: %v", err)
	}
	now := time.Now().UTC()
	for index, user := range users {
		created, err := st.CreateUser(t.Context(), user.Username, user.PasswordHash, user.Role, now.Add(time.Duration(index)*time.Second))
		if err != nil {
			_ = st.Close()
			t.Fatalf("CreateUser(%s): %v", user.Username, err)
		}
		if user.Disabled {
			if err := st.SetUserDisabled(t.Context(), created.ID, true, now); err != nil {
				_ = st.Close()
				t.Fatalf("SetUserDisabled(%s): %v", user.Username, err)
			}
		}
	}
	if err := st.Close(); err != nil {
		t.Fatalf("store.Close: %v", err)
	}
	return dir
}

func runPasswordReset(t *testing.T, args []string, input string) error {
	t.Helper()
	oldStdin, oldStdout := os.Stdin, os.Stdout
	reader, writer, err := os.Pipe()
	if err != nil {
		t.Fatalf("stdin pipe: %v", err)
	}
	if _, err := writer.WriteString(input); err != nil {
		t.Fatalf("write stdin: %v", err)
	}
	if err := writer.Close(); err != nil {
		t.Fatalf("close stdin writer: %v", err)
	}
	output, err := os.CreateTemp(t.TempDir(), "reset-output")
	if err != nil {
		reader.Close()
		t.Fatalf("stdout file: %v", err)
	}
	os.Stdin, os.Stdout = reader, output
	resetErr := ResetPassword(args, nil)
	os.Stdin, os.Stdout = oldStdin, oldStdout
	reader.Close()
	output.Close()
	return resetErr
}

func TestResetPasswordRejectsInvalidInvocation(t *testing.T) {
	missingDir := filepath.Join(t.TempDir(), "missing")
	if err := runPasswordReset(t, []string{"--data-dir", missingDir}, ""); err == nil || !strings.Contains(err.Error(), "database not found") {
		t.Fatalf("missing database error = %v", err)
	}
	if err := runPasswordReset(t, []string{"unexpected"}, ""); err == nil || !strings.Contains(err.Error(), "unexpected arguments") {
		t.Fatalf("unexpected argument error = %v", err)
	}
	emptyDir := seedRecoveryDatabase(t)
	if err := runPasswordReset(t, []string{"--data-dir", emptyDir, "--password-stdin"}, "new-password-123\n"); err == nil || !strings.Contains(err.Error(), "no user accounts") {
		t.Fatalf("empty database error = %v", err)
	}
}

func TestResetPasswordSelectsEnablesAndInvalidatesSessions(t *testing.T) {
	initialHash, err := secret.HashPassword("initial-password-123")
	if err != nil {
		t.Fatalf("HashPassword: %v", err)
	}
	dir := seedRecoveryDatabase(t,
		model.Admin{Username: "admin", PasswordHash: initialHash, Role: model.RoleAdmin},
		model.Admin{Username: "viewer", PasswordHash: initialHash, Role: model.RoleViewer, Disabled: true},
	)
	st, err := store.Open(filepath.Join(dir, "windwatch.db"))
	if err != nil {
		t.Fatalf("reopen store: %v", err)
	}
	now := time.Now().UTC()
	viewer, err := st.AdminByUsername(t.Context(), "viewer")
	if err != nil {
		t.Fatalf("AdminByUsername(viewer): %v", err)
	}
	if err := st.CreateSession(t.Context(), model.Session{
		TokenHash: "viewer-session", AdminID: viewer.ID, CSRFToken: "csrf",
		CreatedAt: now, ExpiresAt: now.Add(time.Hour),
	}); err != nil {
		t.Fatalf("CreateSession: %v", err)
	}
	if err := st.Close(); err != nil {
		t.Fatalf("close seed store: %v", err)
	}

	const newPassword = "recovered-password-456"
	if err := runPasswordReset(t, []string{"--data-dir", dir, "--username", "viewer", "--password-stdin"}, newPassword+"\n"); err != nil {
		t.Fatalf("ResetPassword: %v", err)
	}

	st, err = store.Open(filepath.Join(dir, "windwatch.db"))
	if err != nil {
		t.Fatalf("open after reset: %v", err)
	}
	defer st.Close()
	viewer, err = st.AdminByUsername(t.Context(), "viewer")
	if err != nil {
		t.Fatalf("AdminByUsername after reset: %v", err)
	}
	if viewer.Disabled {
		t.Fatal("recovered account remained disabled")
	}
	valid, err := secret.VerifyPasswordContext(context.Background(), viewer.PasswordHash, newPassword)
	if err != nil || !valid {
		t.Fatalf("new password valid=%v err=%v", valid, err)
	}
	oldValid, err := secret.VerifyPasswordContext(context.Background(), viewer.PasswordHash, "initial-password-123")
	if err != nil {
		t.Fatalf("verify old password: %v", err)
	}
	if oldValid {
		t.Fatal("old password still verifies")
	}
	if _, err := st.SessionByTokenHash(t.Context(), "viewer-session", now); err == nil {
		t.Fatal("viewer session survived password recovery")
	}
	admin, err := st.AdminByUsername(t.Context(), "admin")
	if err != nil {
		t.Fatalf("AdminByUsername(admin): %v", err)
	}
	if admin.PasswordHash != initialHash || admin.Disabled {
		t.Fatal("reset changed another account")
	}
}

func TestResetPasswordRejectsAmbiguousIdentityAndInvalidInput(t *testing.T) {
	initialHash, err := secret.HashPassword("initial-password-123")
	if err != nil {
		t.Fatalf("HashPassword: %v", err)
	}
	dir := seedRecoveryDatabase(t,
		model.Admin{Username: "admin", PasswordHash: initialHash, Role: model.RoleAdmin},
		model.Admin{Username: "viewer", PasswordHash: initialHash, Role: model.RoleViewer},
	)
	if err := runPasswordReset(t, []string{"--data-dir", dir, "--password-stdin"}, "new-password-123\n"); err == nil || !strings.Contains(err.Error(), "multiple accounts exist") {
		t.Fatalf("ambiguous account error = %v", err)
	}
	if err := runPasswordReset(t, []string{"--data-dir", dir, "--username", "missing", "--password-stdin"}, "new-password-123\n"); err == nil || !strings.Contains(err.Error(), "not found") {
		t.Fatalf("unknown account error = %v", err)
	}
	if err := runPasswordReset(t, []string{"--data-dir", dir, "--username", "viewer", "--password-stdin"}, "short\n"); err == nil || !strings.Contains(err.Error(), "at least") {
		t.Fatalf("short password error = %v", err)
	}
	if err := runPasswordReset(t, []string{"--data-dir", dir, "--username", "viewer", "--password-stdin"}, "line-one-123\nline-two-123\n"); err == nil || !strings.Contains(err.Error(), "single line") {
		t.Fatalf("multiline password error = %v", err)
	}
	if err := runPasswordReset(t, []string{"--data-dir", dir, "--username", "viewer", "--password-stdin"}, strings.Repeat("x", 4097)); err == nil || !strings.Contains(err.Error(), "too long") {
		t.Fatalf("oversized password error = %v", err)
	}

	st, err := store.Open(filepath.Join(dir, "windwatch.db"))
	if err != nil {
		t.Fatalf("open store: %v", err)
	}
	defer st.Close()
	viewer, err := st.AdminByUsername(t.Context(), "viewer")
	if err != nil {
		t.Fatalf("AdminByUsername(viewer): %v", err)
	}
	if viewer.PasswordHash != initialHash {
		t.Fatal("failed reset changed the password hash")
	}
}
