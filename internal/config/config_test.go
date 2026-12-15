package config

import (
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

const fakeToken = "MTIzNDU2Nzg5MDEyMzQ1Njc4OQ.GabcdE.abcdefghijklmnopqrstuvwxyz0123456"

func env(over map[string]string) func(string) (string, bool) {
	base := map[string]string{
		"DISCORD_TOKEN": fakeToken, "DISCORD_GUILD_ID": "111111111111111111",
		"DISCORD_STATUS_CHANNEL_ID": "222222222222222222", "JAVA_HOST": "mc.example.test", "BEDROCK_HOST": "10.0.0.5",
	}
	for k, v := range over {
		base[k] = v
	}
	return func(k string) (string, bool) { v, ok := base[k]; return v, ok }
}

func TestDefaults(t *testing.T) {
	c, err := LoadFrom(env(nil))
	if err != nil {
		t.Fatal(err)
	}
	if c.MonitorInterval != 5*time.Second || c.MonitorTimeout != 3*time.Second || c.StatusMinEditInterval != 30*time.Second {
		t.Fatalf("unexpected defaults: %+v", c)
	}
	if c.DiscordAlertChannelID != c.DiscordStatusChannelID || c.WebListenAddress != "127.0.0.1:8080" || !c.WebListenIsLoopback() {
		t.Fatal("alert channel / web defaults wrong")
	}
}

func TestSecretsNeverPrinted(t *testing.T) {
	c, _ := LoadFrom(env(nil))
	for _, s := range []string{fmt.Sprintf("%v", c), fmt.Sprintf("%+v", c), fmt.Sprintf("%#v", c), fmt.Sprint(c.Summary()...)} {
		if strings.Contains(s, fakeToken) {
			t.Fatal("token leaked through formatting")
		}
	}
}

func TestInvalidConfigFailsFast(t *testing.T) {
	cases := []struct {
		over map[string]string
		want string
	}{
		{map[string]string{"DISCORD_TOKEN": ""}, "DISCORD_TOKEN"},
		{map[string]string{"DISCORD_GUILD_ID": "abc"}, "DISCORD_GUILD_ID"},
		{map[string]string{"DISCORD_STATUS_CHANNEL_ID": "-5"}, "DISCORD_STATUS_CHANNEL_ID"},
		{map[string]string{"JAVA_PORT": "70000"}, "JAVA_PORT"},
		{map[string]string{"JAVA_PORT": "abc"}, "JAVA_PORT"},
		{map[string]string{"MONITOR_INTERVAL_SECONDS": "1"}, "MONITOR_INTERVAL_SECONDS"},
		{map[string]string{"MONITOR_INTERVAL_SECONDS": "NaN"}, "MONITOR_INTERVAL_SECONDS"},
		{map[string]string{"MONITOR_TIMEOUT_SECONDS": "10"}, "MONITOR_TIMEOUT_SECONDS"},
		{map[string]string{"STALE_AFTER_SECONDS": "6"}, "STALE_AFTER_SECONDS"},
		{map[string]string{"JAVA_HOST": "http://evil/x"}, "JAVA_HOST"},
		{map[string]string{"JAVA_HOST": "host;rm -rf /"}, "JAVA_HOST"},
		{map[string]string{"JAVA_ENABLED": "maybe"}, "JAVA_ENABLED"},
		{map[string]string{"JAVA_ENABLED": "false", "JAVA_QUERY_ENABLED": "true"}, "JAVA_QUERY_ENABLED requires"},
		{map[string]string{"JAVA_ENABLED": "false", "BEDROCK_ENABLED": "false"}, "at least one"},
		{map[string]string{"JAVA_HOST": "", "BEDROCK_HOST": ""}, "at least one"},
		{map[string]string{"JAVA_ENABLED": "true", "JAVA_HOST": ""}, "JAVA_HOST is required"},
		{map[string]string{"DISCORD_STATUS_MIN_EDIT_INTERVAL_SECONDS": "2"}, "DISCORD_STATUS_MIN_EDIT_INTERVAL_SECONDS"},
		{map[string]string{"LOG_LEVEL": "LOUD"}, "LOG_LEVEL"},
		{map[string]string{"WEB_LISTEN_ADDRESS": "nope"}, "WEB_LISTEN_ADDRESS"},
		{map[string]string{"WEB_BASE_PATH": "/../x"}, "WEB_BASE_PATH"},
		{map[string]string{"WEB_AUTH_ENABLED": "true"}, "WEB_AUTH_USERNAME"},
		{map[string]string{"WEB_AUTH_ENABLED": "true", "WEB_AUTH_USERNAME": "admin", "WEB_AUTH_PASSWORD_HASH": "plain"}, "WEB_AUTH_PASSWORD_HASH"},
	}
	for _, tc := range cases {
		_, err := LoadFrom(env(tc.over))
		if err == nil || !strings.Contains(err.Error(), tc.want) {
			t.Errorf("%v: expected error mentioning %q, got %v", tc.over, tc.want, err)
		}
		if err != nil && strings.Contains(err.Error(), fakeToken) {
			t.Error("token leaked in error")
		}
	}
}

func TestDisabledEditionNeedsNoHost(t *testing.T) {
	get := env(map[string]string{"BEDROCK_ENABLED": "false"})
	c, err := LoadFrom(func(k string) (string, bool) {
		if k == "BEDROCK_HOST" {
			return "", false
		}
		return get(k)
	})
	if err != nil || c.Bedrock.Enabled {
		t.Fatalf("err=%v", err)
	}
}

func TestQueryDefaultsAndOwnInterval(t *testing.T) {
	c, err := LoadFrom(env(map[string]string{"JAVA_QUERY_ENABLED": "true", "JAVA_QUERY_INTERVAL_SECONDS": "30"}))
	if err != nil || c.JavaQuery.Host != "mc.example.test" || c.JavaQuery.Interval != 30*time.Second {
		t.Fatalf("err=%v cfg=%+v", err, c.JavaQuery)
	}
}

func TestTokenFromFile(t *testing.T) {
	p := filepath.Join(t.TempDir(), "tok")
	if err := os.WriteFile(p, []byte(fakeToken+"\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	c, err := LoadFrom(env(map[string]string{"DISCORD_TOKEN": "", "DISCORD_TOKEN_FILE": p}))
	if err != nil || c.DiscordToken.Value() != fakeToken {
		t.Fatalf("err=%v", err)
	}
	_, err = LoadFrom(env(map[string]string{"DISCORD_TOKEN_FILE": p + ".missing"}))
	if err == nil || !strings.Contains(err.Error(), "DISCORD_TOKEN_FILE") {
		t.Fatalf("expected file error, got %v", err)
	}
}

func TestPublicAddress(t *testing.T) {
	c, err := LoadFrom(env(map[string]string{"JAVA_PUBLIC_ADDRESS": "play.example.nl:25566"}))
	if err != nil || c.Java.PublicAddress != "play.example.nl:25566" || c.Bedrock.PublicAddress != "" {
		t.Fatalf("err=%v cfg=%+v", err, c.Java)
	}
	for _, bad := range []string{"http://x", "a b", "host:99999"} {
		if _, err := LoadFrom(env(map[string]string{"JAVA_PUBLIC_ADDRESS": bad})); err == nil {
			t.Errorf("%q accepted", bad)
		}
	}
}

func TestEditionEnabledByHost(t *testing.T) {
	c, err := LoadFrom(env(map[string]string{"BEDROCK_HOST": ""}))
	if err != nil || !c.Java.Enabled || c.Bedrock.Enabled {
		t.Fatalf("err=%v java=%v bedrock=%v", err, c.Java.Enabled, c.Bedrock.Enabled)
	}
	c, err = LoadFrom(env(map[string]string{"JAVA_ENABLED": "false"}))
	if err != nil || c.Java.Enabled || !c.Bedrock.Enabled {
		t.Fatalf("explicit JAVA_ENABLED=false ignored: err=%v", err)
	}
}
