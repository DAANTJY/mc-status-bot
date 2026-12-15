// Command mc-status-bot runs MC Status Bot: always-on Java/Bedrock monitoring, a rate-limit-aware
// Discord bot and a small read-only web dashboard, in one process.
//
//	mc-status-bot                 run the service
//	mc-status-bot healthcheck     container healthcheck (exit 0 = healthy)
//	mc-status-bot hash-password   read a password from stdin, print a bcrypt hash for WEB_AUTH_PASSWORD_HASH
//	mc-status-bot version
package main

import (
	"bufio"
	"context"
	"fmt"
	"io"
	"log/slog"
	"net"
	"net/http"
	"os"
	"os/signal"
	"strings"
	"syscall"
	"time"

	"mc-status-bot/internal/config"
	"mc-status-bot/internal/monitor"
	"mc-status-bot/internal/security"
)

// Set at build time with -ldflags "-X main.version=... -X main.commit=...".
var (
	version = "dev"
	commit  = "unknown"
)

func main() { os.Exit(run(os.Args[1:])) }

func run(args []string) int {
	if len(args) > 0 {
		switch args[0] {
		case "healthcheck":
			return healthcheck()
		case "hash-password":
			return hashPassword(os.Stdin, os.Stdout)
		case "version":
			fmt.Println(version, commit)
			return 0
		default:
			fmt.Fprintln(os.Stderr, "unknown command; usage: mc-status-bot [healthcheck|hash-password|version]")
			return 2
		}
	}

	cfg, err := config.Load()
	if err != nil {
		fmt.Fprintln(os.Stderr, err) // contains key names and rules only, never values
		return 2
	}
	security.RegisterSecret(cfg.DiscordToken.Value())
	security.RegisterSecret(cfg.WebAuthPasswordHash.Value())
	level, _ := security.ParseLevel(cfg.LogLevel)
	log := security.NewLogger(os.Stdout, level)
	slog.SetDefault(log)
	log.Info("configuration loaded", append([]any{"version", version, "commit", commit}, cfg.Summary()...)...)
	if cfg.WebEnabled && !cfg.WebAuthEnabled && !cfg.WebListenIsLoopback() {
		log.Warn("web interface listens on a non-loopback address without authentication; " +
			"only do this when the port is published to 127.0.0.1 or protected by a reverse proxy")
	}

	ctx, stop := signal.NotifyContext(context.Background(), syscall.SIGINT, syscall.SIGTERM)
	defer stop()
	app := &App{cfg: cfg, log: log, version: version, commit: commit}
	if err := app.Run(ctx); err != nil {
		log.Error("fatal", "error", err)
		return 1
	}
	return 0
}

// healthcheck probes /healthz when the web UI is enabled, otherwise the health file.
// It reads only the few env vars it needs, so it works without secrets.
func healthcheck() int {
	webEnabled := !strings.EqualFold(strings.TrimSpace(os.Getenv("WEB_ENABLED")), "false")
	if webEnabled {
		addr := envOr("WEB_LISTEN_ADDRESS", "127.0.0.1:8080")
		host, port, err := net.SplitHostPort(addr)
		if err != nil {
			fmt.Println("invalid WEB_LISTEN_ADDRESS")
			return 1
		}
		if host == "" || host == "0.0.0.0" || host == "::" {
			host = "127.0.0.1"
		}
		url := "http://" + net.JoinHostPort(host, port) + envOr("WEB_BASE_PATH", "/") + "healthz"
		client := &http.Client{Timeout: 3 * time.Second}
		resp, err := client.Get(url) //nolint:noctx // short-lived CLI probe with client timeout
		if err != nil {
			fmt.Println("healthz unreachable")
			return 1
		}
		_, _ = io.Copy(io.Discard, io.LimitReader(resp.Body, 1024))
		_ = resp.Body.Close()
		if resp.StatusCode != http.StatusOK {
			fmt.Println("unhealthy")
			return 1
		}
		fmt.Println("ok")
		return 0
	}
	ok, reason := monitor.CheckFile(envOr("HEALTH_FILE", "/tmp/mc-status-bot-health.json"), 30*time.Second)
	fmt.Println(reason)
	if !ok {
		return 1
	}
	return 0
}

func envOr(k, def string) string {
	if v := strings.TrimSpace(os.Getenv(k)); v != "" {
		return v
	}
	return def
}

func hashPassword(in io.Reader, out io.Writer) int {
	line, err := bufio.NewReader(in).ReadString('\n')
	if err != nil && err != io.EOF {
		fmt.Fprintln(os.Stderr, "cannot read password from stdin")
		return 1
	}
	h, err := security.HashPassword(strings.TrimRight(line, "\r\n"))
	if err != nil {
		fmt.Fprintln(os.Stderr, err)
		return 1
	}
	fmt.Fprintln(out, h)
	return 0
}
