package main

import (
	"os"
	"path/filepath"
	"regexp"
	"strings"
	"testing"

	"mc-status-bot/internal/config"
)

func repoFile(t *testing.T, name string) string {
	t.Helper()
	b, err := os.ReadFile(filepath.Join("..", "..", name))
	if err != nil {
		t.Skipf("%s not available in this build context", name)
	}
	return string(b)
}

// Scenario 18: .env and secrets stay out of Git and image layers.
func TestSecretsExcludedFromGitAndImage(t *testing.T) {
	for _, f := range []string{".gitignore", ".dockerignore"} {
		body := repoFile(t, f)
		for _, want := range []string{".env", "secrets/", "*.sqlite3", "!.env.example"} {
			if !strings.Contains(body, want) {
				t.Errorf("%s must contain %q", f, want)
			}
		}
	}
	env := repoFile(t, ".env.example")
	if regexp.MustCompile(`(?m)^(DISCORD_TOKEN|WEB_AUTH_PASSWORD_HASH)=\S`).MatchString(env) {
		t.Fatal(".env.example must not contain secret values")
	}
	df := repoFile(t, "Dockerfile")
	if strings.Contains(df, "COPY . ") || strings.Contains(df, "COPY .env") {
		t.Fatal("Dockerfile must copy explicit paths only")
	}
}

func TestComposeHardening(t *testing.T) {
	c := repoFile(t, "docker-compose.yml")
	for _, want := range []string{
		"restart: unless-stopped", "read_only: true", "no-new-privileges:true", "- ALL", "user: \"65532:65532\"",
		"noexec,nosuid,nodev", "mem_limit:", "cpus:", "pids_limit:", "healthcheck:", "stop_grace_period:",
		"\"127.0.0.1:8080:8080\"",
	} {
		if !strings.Contains(c, want) {
			t.Errorf("compose missing %q", want)
		}
	}
	for _, bad := range []string{"privileged: true", "network_mode: host", "pid: host", "ipc: host", "docker.sock", "redis"} {
		if strings.Contains(strings.ToLower(c), bad) {
			t.Errorf("compose must not contain %q", bad)
		}
	}
	// Every published port must be bound to loopback.
	for _, m := range regexp.MustCompile(`(?m)^\s*-\s*"?([^"\n]+:\d+:\d+)"?\s*$`).FindAllStringSubmatch(c, -1) {
		if !strings.HasPrefix(m[1], "127.0.0.1:") {
			t.Errorf("port %q is not bound to 127.0.0.1", m[1])
		}
	}
}

// The simple .env.example must be a working configuration once the secrets and IDs are filled in.
func TestEnvExampleIsValid(t *testing.T) {
	vals := map[string]string{}
	for _, line := range strings.Split(repoFile(t, ".env.example"), "\n") {
		line = strings.TrimSpace(line)
		if k, v, ok := strings.Cut(line, "="); ok && !strings.HasPrefix(line, "#") {
			vals[k] = v
		}
	}
	vals["DISCORD_TOKEN"] = "MTIzNDU2Nzg5MDEyMzQ1Njc4OQ.GabcdE.abcdefghijklmnopqrstuvwxyz0123456"
	vals["DISCORD_GUILD_ID"] = "111111111111111111"
	vals["DISCORD_STATUS_CHANNEL_ID"] = "222222222222222222"
	cfg, err := config.LoadFrom(func(k string) (string, bool) { v, ok := vals[k]; return v, ok })
	if err != nil {
		t.Fatalf(".env.example is not a valid configuration: %v", err)
	}
	if !cfg.Java.Enabled || !cfg.Bedrock.Enabled || !cfg.WebEnabled {
		t.Fatal("example should monitor both editions with the dashboard on")
	}
}
