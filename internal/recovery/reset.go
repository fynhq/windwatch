package recovery

import (
	"context"
	"errors"
	"flag"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"strings"
	"time"

	"golang.org/x/term"

	"github.com/fynhq/windwatch/internal/model"
	"github.com/fynhq/windwatch/internal/secret"
	"github.com/fynhq/windwatch/internal/store"
)

func ResetPassword(args []string, getenv func(string) string) error {
	fs := flag.NewFlagSet("reset-password", flag.ContinueOnError)
	fs.SetOutput(io.Discard)
	defaultDataDir := "./data"
	if getenv != nil {
		if value := getenv("WINDWATCH_DATA_DIR"); value != "" {
			defaultDataDir = value
		}
	}
	dataDir := fs.String("data-dir", defaultDataDir, "persistent data directory")
	username := fs.String("username", "", "account to reset when multiple users exist")
	passwordStdin := fs.Bool("password-stdin", false, "read the new password from stdin")
	if err := fs.Parse(args); err != nil {
		return err
	}
	if fs.NArg() > 0 {
		return fmt.Errorf("unexpected arguments: %s", strings.Join(fs.Args(), " "))
	}

	dbPath := filepath.Join(strings.TrimSpace(*dataDir), "windwatch.db")
	if _, err := os.Stat(dbPath); errors.Is(err, os.ErrNotExist) {
		return fmt.Errorf("database not found: %s", dbPath)
	} else if err != nil {
		return fmt.Errorf("inspect database: %w", err)
	}

	ctx := context.Background()
	st, err := store.Open(dbPath)
	if err != nil {
		return fmt.Errorf("open data store: %w", err)
	}
	defer func() { _ = st.Close() }()
	if err := st.Migrate(ctx); err != nil {
		return fmt.Errorf("migrate database: %w", err)
	}

	users, err := st.ListUsers(ctx)
	if err != nil {
		return fmt.Errorf("list users: %w", err)
	}
	if len(users) == 0 {
		return errors.New("no user accounts exist; start the service and complete setup first")
	}

	target, err := selectUser(users, strings.TrimSpace(*username))
	if err != nil {
		return err
	}

	password, err := readPassword(*passwordStdin)
	if err != nil {
		return err
	}
	if err := model.ValidatePassword(password); err != nil {
		return err
	}

	hash, err := secret.HashPassword(password)
	if err != nil {
		return fmt.Errorf("hash password: %w", err)
	}
	if err := st.RecoverUserPassword(ctx, target.ID, hash, time.Now()); err != nil {
		return fmt.Errorf("reset password: %w", err)
	}
	_, _ = fmt.Fprintf(os.Stdout, "Password reset for %q; the account was enabled and all its sessions were invalidated.\n", target.Username)
	return nil
}

func selectUser(users []model.Admin, username string) (model.Admin, error) {
	if username == "" {
		if len(users) == 1 {
			return users[0], nil
		}
		names := make([]string, 0, len(users))
		for _, user := range users {
			names = append(names, user.Username)
		}
		return model.Admin{}, fmt.Errorf("multiple accounts exist; specify --username (%s)", strings.Join(names, ", "))
	}
	for _, user := range users {
		if user.Username == username {
			return user, nil
		}
	}
	return model.Admin{}, fmt.Errorf("account %q not found", username)
}

func readPassword(fromStdin bool) (string, error) {
	if fromStdin {
		data, err := io.ReadAll(io.LimitReader(os.Stdin, 4097))
		if err != nil {
			return "", fmt.Errorf("read password from stdin: %w", err)
		}
		if len(data) > 4096 {
			return "", errors.New("password from stdin is too long")
		}
		password := strings.TrimRight(string(data), "\r\n")
		if strings.ContainsAny(password, "\r\n") {
			return "", errors.New("password from stdin must be a single line")
		}
		return password, nil
	}
	if !term.IsTerminal(int(os.Stdin.Fd())) {
		return "", errors.New("stdin is not a terminal; use --password-stdin")
	}
	fmt.Fprint(os.Stderr, "New password: ")
	first, err := term.ReadPassword(int(os.Stdin.Fd()))
	fmt.Fprintln(os.Stderr)
	if err != nil {
		return "", fmt.Errorf("read password: %w", err)
	}
	fmt.Fprint(os.Stderr, "Confirm password: ")
	second, err := term.ReadPassword(int(os.Stdin.Fd()))
	fmt.Fprintln(os.Stderr)
	if err != nil {
		return "", fmt.Errorf("read password confirmation: %w", err)
	}
	if string(first) != string(second) {
		return "", errors.New("passwords do not match")
	}
	return string(first), nil
}
