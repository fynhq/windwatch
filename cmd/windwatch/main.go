package main

import (
	"context"
	"errors"
	"flag"
	"fmt"
	"io"
	"log/slog"
	"net/http"
	"os"
	"os/signal"
	"strings"
	"time"
	_ "time/tzdata"

	"github.com/fynhq/windwatch/internal/app"
	"github.com/fynhq/windwatch/internal/config"
	"github.com/fynhq/windwatch/internal/logfile"
	"github.com/fynhq/windwatch/internal/recovery"
	"github.com/fynhq/windwatch/internal/version"
)

func main() {
	if err := run(os.Args[1:]); err != nil {
		fmt.Fprintf(os.Stderr, "windwatch: %v\n", err)
		os.Exit(1)
	}
}

func run(args []string) error {
	command := "serve"
	remaining := args
	if len(args) > 0 && !strings.HasPrefix(args[0], "-") {
		command = args[0]
		remaining = args[1:]
	}

	switch command {
	case "serve":
		return runServe(remaining)
	case "healthcheck":
		return runHealthcheck(remaining)
	case "reset-password":
		return runResetPassword(remaining)
	case "version":
		if len(remaining) > 0 {
			return fmt.Errorf("unexpected arguments: %s", strings.Join(remaining, " "))
		}
		printVersion()
		return nil
	case "help":
		if len(remaining) > 0 {
			return fmt.Errorf("unexpected arguments: %s", strings.Join(remaining, " "))
		}
		printUsage()
		return nil
	default:
		printUsage()
		return fmt.Errorf("unknown command %q", command)
	}
}

func runServe(args []string) error {
	cfg, err := config.ParseServe(args, os.Getenv)
	if errors.Is(err, flag.ErrHelp) {
		printUsage()
		return nil
	}
	if err != nil {
		return err
	}

	fileLog, err := logfile.New(cfg.LogDir)
	if err != nil {
		return err
	}
	defer func() { _ = fileLog.Close() }()
	logger := slog.New(slog.NewTextHandler(io.MultiWriter(os.Stderr, fileLog), &slog.HandlerOptions{Level: cfg.LogLevel}))
	application, err := app.New(cfg, logger)
	if err != nil {
		return err
	}

	ctx, stop := signal.NotifyContext(context.Background(), shutdownSignals()...)
	defer stop()
	return application.Run(ctx)
}

func runResetPassword(args []string) error {
	err := recovery.ResetPassword(args, os.Getenv)
	if errors.Is(err, flag.ErrHelp) {
		printUsage()
		return nil
	}
	return err
}

func runHealthcheck(args []string) error {
	fs := flag.NewFlagSet("healthcheck", flag.ContinueOnError)
	fs.SetOutput(io.Discard)
	defaultURL := "http://127.0.0.1:8080/healthz"
	if value := os.Getenv("WINDWATCH_HEALTH_URL"); value != "" {
		defaultURL = value
	}
	url := fs.String("url", defaultURL, "health endpoint URL")
	if err := fs.Parse(args); err != nil {
		if errors.Is(err, flag.ErrHelp) {
			printUsage()
			return nil
		}
		return err
	}
	if fs.NArg() > 0 {
		return fmt.Errorf("unexpected arguments: %s", strings.Join(fs.Args(), " "))
	}

	transport := http.DefaultTransport.(*http.Transport).Clone()
	transport.Proxy = nil
	client := &http.Client{Transport: transport, Timeout: 3 * time.Second}
	response, err := client.Get(*url)
	if err != nil {
		return fmt.Errorf("healthcheck request: %w", err)
	}
	defer response.Body.Close()
	_, _ = io.Copy(io.Discard, response.Body)

	if response.StatusCode < 200 || response.StatusCode >= 300 {
		return fmt.Errorf("healthcheck returned HTTP %d", response.StatusCode)
	}
	return nil
}

func printVersion() {
	fmt.Println(versionLine())
}

func versionLine() string {
	line := "windwatch " + version.Version
	var details []string
	if version.Commit != "" && version.Commit != "unknown" && !strings.HasSuffix(version.Version, "+"+version.Commit) {
		details = append(details, "commit "+version.Commit)
	}
	if version.BuildTime != "" && version.BuildTime != "unknown" {
		details = append(details, "built "+version.BuildTime)
	}
	if len(details) > 0 {
		line += " (" + strings.Join(details, ", ") + ")"
	}
	return line
}

func printUsage() {
	fmt.Fprintln(os.Stderr, `Usage:
  windwatch [serve] [flags]             Start the web service
  windwatch healthcheck [flags]         Check a running instance
  windwatch reset-password [flags]      Reset an account password
  windwatch version                     Print the version

Serve flags:
  --addr string              HTTP listen address (default ":8080")
  --data-dir string          persistent data directory (default "./data")
  --log-level string         debug, info, warn, error (default "info")
  --log-dir string           daily log file directory, kept 30 days (default "<data-dir>/logs")
  --trusted-proxies string   comma-separated trusted proxy IPs or CIDRs

Healthcheck flags:
  --url string               health endpoint URL (default "http://127.0.0.1:8080/healthz")

Reset-password flags:
  --data-dir string    persistent data directory (default "./data")
  --username string    account to reset when multiple users exist
  --password-stdin     read the new password from stdin`)
}
