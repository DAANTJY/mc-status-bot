// Package config parses and validates all settings from the environment (fail fast).
// Error messages name keys and rules, never values, so secrets cannot leak through them.
package config

import (
	"errors"
	"fmt"
	"math"
	"net"
	"net/netip"
	"os"
	"regexp"
	"strconv"
	"strings"
	"time"
)

// Secret hides its value from fmt/%v/%+v and JSON.
type Secret struct{ v string }

func NewSecret(v string) Secret               { return Secret{v: v} }
func (s Secret) Value() string                { return s.v }
func (s Secret) String() string               { return "***" }
func (s Secret) GoString() string             { return "***" }
func (s Secret) MarshalText() ([]byte, error) { return []byte("***"), nil }

type Endpoint struct {
	Enabled       bool
	Host          string
	Port          uint16
	DisplayName   string
	PublicAddress string // shown to players in Discord and on the dashboard; empty = hidden
}

type Query struct {
	Enabled  bool
	Host     string
	Port     uint16
	Interval time.Duration
}

type Config struct {
	DiscordToken           Secret
	DiscordGuildID         string
	DiscordStatusChannelID string
	DiscordAlertChannelID  string
	DiscordStatusEnabled   bool
	DiscordAlertsEnabled   bool
	StatusMinEditInterval  time.Duration
	StatusPriorityInterval time.Duration
	StatusRefreshInterval  time.Duration
	LatencyChangeThreshold time.Duration
	AlertCooldown          time.Duration
	AlertBundle            time.Duration
	AlertMaxAge            time.Duration
	DiscordRetryMax        time.Duration
	DiscordForbiddenRetry  time.Duration
	AlertOnStartup         bool
	PlayerAlertThreshold   int

	MonitorInterval     time.Duration
	MonitorMinInterval  time.Duration
	MonitorTimeout      time.Duration
	MonitorJitterPct    float64
	FailureThreshold    int
	MonitorMaxBackoff   time.Duration
	MaxConcurrentChecks int
	StaleAfter          time.Duration
	VersionDebounce     int

	Java      Endpoint
	JavaQuery Query
	Bedrock   Endpoint

	DatabasePath     string
	RetentionDays    int
	StorePlayerNames bool
	PlayerNamesLimit int

	WebEnabled          bool
	WebListenAddress    string
	WebBasePath         string
	WebAuthEnabled      bool
	WebAuthUsername     string
	WebAuthPasswordHash Secret
	WebShowAddresses    bool

	LogLevel     string
	HealthFile   string
	HealthMaxAge time.Duration
}

var (
	hostnameRE = regexp.MustCompile(`^(?i)[a-z0-9]([a-z0-9-]{0,61}[a-z0-9])?(\.[a-z0-9]([a-z0-9-]{0,61}[a-z0-9])?)*\.?$`)
	basePathRE = regexp.MustCompile(`^/([A-Za-z0-9_-]+/)*$`)
	usernameRE = regexp.MustCompile(`^[A-Za-z0-9_.@-]{1,64}$`)
	displayRE  = regexp.MustCompile(`^[^\x00-\x1f\x7f]{1,64}$`)
)

type parser struct {
	get  func(string) (string, bool)
	errs []string
}

func (p *parser) raw(key string) (string, bool) {
	v, ok := p.get(key)
	v = strings.TrimSpace(v)
	if !ok || v == "" {
		return "", false
	}
	return v, true
}

func (p *parser) fail(format string, a ...any) { p.errs = append(p.errs, fmt.Sprintf(format, a...)) }

func (p *parser) str(key, def string) string {
	if v, ok := p.raw(key); ok {
		return v
	}
	return def
}

func (p *parser) boolean(key string, def bool) bool {
	v, ok := p.raw(key)
	if !ok {
		return def
	}
	switch strings.ToLower(v) {
	case "1", "true", "yes", "on":
		return true
	case "0", "false", "no", "off":
		return false
	}
	p.fail("%s must be a boolean (true/false)", key)
	return def
}

func (p *parser) integer(key string, def, lo, hi int) int {
	v, ok := p.raw(key)
	if !ok {
		return def
	}
	n, err := strconv.Atoi(v)
	if err != nil {
		p.fail("%s must be an integer", key)
		return def
	}
	if n < lo || n > hi {
		p.fail("%s must be between %d and %d", key, lo, hi)
	}
	return n
}

func (p *parser) seconds(key string, def, lo, hi float64) time.Duration {
	f := def
	if v, ok := p.raw(key); ok {
		n, err := strconv.ParseFloat(v, 64)
		if err != nil || math.IsNaN(n) || math.IsInf(n, 0) {
			p.fail("%s must be a number", key)
			return time.Duration(def * float64(time.Second))
		}
		if n < lo || n > hi {
			p.fail("%s must be between %g and %g", key, lo, hi)
		}
		f = n
	}
	return time.Duration(f * float64(time.Second))
}

func (p *parser) port(key string, def uint16) uint16 {
	return uint16(p.integer(key, int(def), 1, 65535))
}

func (p *parser) snowflake(key string, required bool) string {
	v, ok := p.raw(key)
	if !ok {
		if required {
			p.fail("%s is required", key)
		}
		return ""
	}
	n, err := strconv.ParseUint(v, 10, 64)
	if err != nil || n == 0 {
		p.fail("%s must be a numeric Discord ID", key)
		return ""
	}
	return strconv.FormatUint(n, 10)
}

func (p *parser) host(key, def string, required bool) string {
	v, ok := p.raw(key)
	if !ok {
		v = def
	}
	if v == "" {
		if required {
			p.fail("%s is required", key)
		}
		return ""
	}
	if !ValidHost(v) {
		p.fail("%s must be a hostname or IP address (no scheme, path or port)", key)
	}
	return v
}

// publicAddress reads an optional "host" or "host:port" that players use to connect.
func (p *parser) publicAddress(key string) string {
	v, ok := p.raw(key)
	if !ok {
		return ""
	}
	host := v
	if h, port, err := net.SplitHostPort(v); err == nil {
		if n, err := strconv.Atoi(port); err != nil || n < 1 || n > 65535 {
			p.fail("%s has an invalid port", key)
		}
		host = h
	}
	if !ValidHost(host) {
		p.fail("%s must be a hostname or IP, optionally with :port", key)
	}
	return v
}

// secretFrom reads KEY_FILE (Docker secret, preferred) or KEY.
func (p *parser) secretFrom(key string, required bool) string {
	if path, ok := p.raw(key + "_FILE"); ok {
		b, err := os.ReadFile(path) // path comes from the operator's environment, not from users
		if err != nil {
			p.fail("%s_FILE is set but the file cannot be read", key)
			return ""
		}
		return strings.TrimSpace(string(b))
	}
	v, ok := p.raw(key)
	if !ok && required {
		p.fail("%s (or %s_FILE) is required", key, key)
	}
	return v
}

// ValidHost accepts IPs and RFC 1123 hostnames only.
func ValidHost(v string) bool {
	if _, err := netip.ParseAddr(v); err == nil {
		return true
	}
	return len(v) <= 253 && hostnameRE.MatchString(v)
}

// Load reads the process environment.
func Load() (*Config, error) { return LoadFrom(os.LookupEnv) }

// LoadFrom reads settings using the given lookup function (tests pass a map).
func LoadFrom(get func(string) (string, bool)) (*Config, error) {
	p := &parser{get: get}
	c := &Config{}
	p.loadDiscord(c)
	p.loadMonitor(c)
	p.loadEditions(c)
	p.loadRuntime(c)
	p.loadWeb(c)
	p.validate(c)
	if len(p.errs) > 0 {
		return nil, errors.New("invalid configuration:\n  - " + strings.Join(p.errs, "\n  - "))
	}
	return c, nil
}

func (p *parser) loadDiscord(c *Config) {
	token := p.secretFrom("DISCORD_TOKEN", true)
	if token != "" && (len(token) < 20 || strings.ContainsAny(token, " \t\r\n")) {
		p.fail("DISCORD_TOKEN has an invalid format")
	}
	c.DiscordToken = NewSecret(token)
	c.DiscordGuildID = p.snowflake("DISCORD_GUILD_ID", true)
	c.DiscordStatusChannelID = p.snowflake("DISCORD_STATUS_CHANNEL_ID", true)
	c.DiscordAlertChannelID = p.snowflake("DISCORD_ALERT_CHANNEL_ID", false)
	if c.DiscordAlertChannelID == "" {
		c.DiscordAlertChannelID = c.DiscordStatusChannelID
	}
	c.DiscordStatusEnabled = p.boolean("DISCORD_STATUS_ENABLED", true)
	c.DiscordAlertsEnabled = p.boolean("DISCORD_ALERTS_ENABLED", true)
	c.StatusMinEditInterval = p.seconds("DISCORD_STATUS_MIN_EDIT_INTERVAL_SECONDS", 30, 5, 86400)
	c.StatusPriorityInterval = p.seconds("DISCORD_STATUS_PRIORITY_MIN_INTERVAL_SECONDS", 5, 1, 86400)
	c.StatusRefreshInterval = p.seconds("DISCORD_STATUS_LATENCY_REFRESH_SECONDS", 300, 30, 86400)
	c.LatencyChangeThreshold = time.Duration(p.integer("DISCORD_LATENCY_CHANGE_THRESHOLD_MS", 50, 0, 60000)) * time.Millisecond
	c.AlertCooldown = p.seconds("DISCORD_ALERT_COOLDOWN_SECONDS", 60, 0, 86400)
	c.AlertBundle = p.seconds("DISCORD_ALERT_BUNDLE_SECONDS", 3, 0, 300)
	c.AlertMaxAge = p.seconds("DISCORD_ALERT_MAX_AGE_SECONDS", 900, 0, 86400)
	c.DiscordRetryMax = p.seconds("DISCORD_RETRY_MAX_SECONDS", 300, 5, 86400)
	c.DiscordForbiddenRetry = p.seconds("DISCORD_FORBIDDEN_RETRY_SECONDS", 3600, 60, 7*86400)
	c.AlertOnStartup = p.boolean("ALERT_ON_STARTUP", false)
	c.PlayerAlertThreshold = p.integer("PLAYER_ALERT_THRESHOLD", 0, 0, 1_000_000)
}

func (p *parser) loadMonitor(c *Config) {
	c.MonitorMinInterval = p.seconds("MONITOR_MIN_INTERVAL_SECONDS", 3, 1, 3600)
	c.MonitorInterval = p.seconds("MONITOR_INTERVAL_SECONDS", 5, 0, 3600)
	c.MonitorTimeout = p.seconds("MONITOR_TIMEOUT_SECONDS", 3, 0.5, 60)
	c.MonitorJitterPct = float64(p.integer("MONITOR_JITTER_PERCENT", 10, 0, 50))
	c.FailureThreshold = p.integer("MONITOR_FAILURE_THRESHOLD", 2, 1, 100)
	c.MonitorMaxBackoff = p.seconds("MONITOR_MAX_BACKOFF_SECONDS", 15, 1, 300)
	c.MaxConcurrentChecks = p.integer("MAX_CONCURRENT_CHECKS", 2, 1, 16)
	c.StaleAfter = p.seconds("STALE_AFTER_SECONDS", 20, 1, 86400)
	c.VersionDebounce = p.integer("VERSION_DEBOUNCE_CHECKS", 2, 1, 100)
}

// endpoint reads PREFIX_HOST/_PORT/_DISPLAY_NAME/_ENABLED. An edition is monitored as soon as
// its host is filled in; PREFIX_ENABLED=false switches it off without removing the host.
func (p *parser) endpoint(prefix string, port uint16, name string) Endpoint {
	_, hasHost := p.raw(prefix + "_HOST")
	e := Endpoint{
		Enabled:     p.boolean(prefix+"_ENABLED", hasHost),
		Port:        p.port(prefix+"_PORT", port),
		DisplayName: p.str(prefix+"_DISPLAY_NAME", name),
	}
	if e.Enabled {
		e.Host = p.host(prefix+"_HOST", "", true)
	}
	e.PublicAddress = p.publicAddress(prefix + "_PUBLIC_ADDRESS")
	if !displayRE.MatchString(e.DisplayName) {
		p.fail("%s_DISPLAY_NAME must be 1-64 printable characters", prefix)
	}
	return e
}

func (p *parser) loadEditions(c *Config) {
	c.Java = p.endpoint("JAVA", 25565, "Java Edition")
	c.Bedrock = p.endpoint("BEDROCK", 19132, "Bedrock Edition")
	c.JavaQuery = Query{
		Enabled:  p.boolean("JAVA_QUERY_ENABLED", false),
		Port:     p.port("JAVA_QUERY_PORT", c.Java.Port),
		Interval: p.seconds("JAVA_QUERY_INTERVAL_SECONDS", 30, 1, 86400),
	}
	if c.JavaQuery.Enabled {
		c.JavaQuery.Host = p.host("JAVA_QUERY_HOST", c.Java.Host, true)
	}
}

func (p *parser) loadRuntime(c *Config) {
	c.DatabasePath = p.str("DATABASE_PATH", "/data/mc-status-bot.sqlite3")
	c.RetentionDays = p.integer("HISTORY_RETENTION_DAYS", 30, 1, 3650)
	c.StorePlayerNames = p.boolean("STORE_PLAYER_NAMES", false)
	c.PlayerNamesLimit = p.integer("PLAYER_NAMES_LIMIT", 20, 0, 100)
	c.LogLevel = strings.ToUpper(p.str("LOG_LEVEL", "INFO"))
	c.HealthFile = p.str("HEALTH_FILE", "/tmp/mc-status-bot-health.json")
	c.HealthMaxAge = p.seconds("HEALTH_MAX_CYCLE_AGE_SECONDS", 0, 0, 86400)
}

func (p *parser) loadWeb(c *Config) {
	c.WebEnabled = p.boolean("WEB_ENABLED", true)
	c.WebListenAddress = p.str("WEB_LISTEN_ADDRESS", "127.0.0.1:8080")
	c.WebBasePath = p.str("WEB_BASE_PATH", "/")
	c.WebAuthEnabled = p.boolean("WEB_AUTH_ENABLED", false)
	c.WebAuthUsername = p.str("WEB_AUTH_USERNAME", "")
	c.WebAuthPasswordHash = NewSecret(p.secretFrom("WEB_AUTH_PASSWORD_HASH", false))
	c.WebShowAddresses = p.boolean("WEB_SHOW_ADDRESSES", false)
}

// validate checks rules that involve more than one setting.
func (p *parser) validate(c *Config) {
	switch c.LogLevel {
	case "DEBUG", "INFO", "WARN", "WARNING", "ERROR":
	default:
		p.fail("LOG_LEVEL must be DEBUG, INFO, WARNING or ERROR")
	}
	if !c.Java.Enabled && !c.Bedrock.Enabled {
		p.fail("set JAVA_HOST and/or BEDROCK_HOST: at least one edition must be monitored")
	}
	if c.JavaQuery.Enabled && !c.Java.Enabled {
		p.fail("JAVA_QUERY_ENABLED requires JAVA_ENABLED=true")
	}
	if c.MonitorInterval < c.MonitorMinInterval {
		p.fail("MONITOR_INTERVAL_SECONDS must be >= MONITOR_MIN_INTERVAL_SECONDS")
	}
	if c.MonitorTimeout > c.MonitorInterval {
		p.fail("MONITOR_TIMEOUT_SECONDS must be <= MONITOR_INTERVAL_SECONDS")
	}
	if c.StaleAfter <= c.MonitorInterval+c.MonitorTimeout {
		p.fail("STALE_AFTER_SECONDS must be > MONITOR_INTERVAL_SECONDS + MONITOR_TIMEOUT_SECONDS")
	}
	if c.JavaQuery.Enabled && c.JavaQuery.Interval < c.MonitorMinInterval {
		p.fail("JAVA_QUERY_INTERVAL_SECONDS must be >= MONITOR_MIN_INTERVAL_SECONDS")
	}
	if c.MonitorMaxBackoff < c.MonitorInterval {
		p.fail("MONITOR_MAX_BACKOFF_SECONDS must be >= MONITOR_INTERVAL_SECONDS")
	}
	if c.StatusPriorityInterval > c.StatusMinEditInterval {
		p.fail("DISCORD_STATUS_PRIORITY_MIN_INTERVAL_SECONDS must be <= DISCORD_STATUS_MIN_EDIT_INTERVAL_SECONDS")
	}
	if c.StatusRefreshInterval < c.StatusMinEditInterval {
		p.fail("DISCORD_STATUS_LATENCY_REFRESH_SECONDS must be >= DISCORD_STATUS_MIN_EDIT_INTERVAL_SECONDS")
	}
	if strings.TrimSpace(c.DatabasePath) == "" {
		p.fail("DATABASE_PATH must not be empty")
	}
	if c.WebEnabled {
		p.validateWeb(c)
	}
}

func (p *parser) validateWeb(c *Config) {
	if _, port, err := net.SplitHostPort(c.WebListenAddress); err != nil || port == "" {
		p.fail("WEB_LISTEN_ADDRESS must be host:port")
	} else if n, err := strconv.Atoi(port); err != nil || n < 1 || n > 65535 {
		p.fail("WEB_LISTEN_ADDRESS has an invalid port")
	}
	if !basePathRE.MatchString(c.WebBasePath) {
		p.fail("WEB_BASE_PATH must start and end with '/' and contain only letters, digits, '-', '_'")
	}
	if c.WebAuthEnabled {
		if !usernameRE.MatchString(c.WebAuthUsername) {
			p.fail("WEB_AUTH_USERNAME is required when WEB_AUTH_ENABLED=true (letters, digits, _.@-)")
		}
		if !strings.HasPrefix(c.WebAuthPasswordHash.Value(), "$2") {
			p.fail("WEB_AUTH_PASSWORD_HASH (or _FILE) must be a bcrypt hash when WEB_AUTH_ENABLED=true")
		}
	}
}

// EffectiveHealthMaxAge is the oldest acceptable last poll cycle for the healthcheck.
func (c *Config) EffectiveHealthMaxAge() time.Duration {
	if c.HealthMaxAge > 0 {
		return c.HealthMaxAge
	}
	return max(30*time.Second, 2*c.MonitorMaxBackoff+2*c.MonitorTimeout)
}

// WebListenIsLoopback reports whether the web UI only listens on loopback.
func (c *Config) WebListenIsLoopback() bool {
	host, _, err := net.SplitHostPort(c.WebListenAddress)
	if err != nil {
		return false
	}
	if host == "localhost" {
		return true
	}
	ip, err := netip.ParseAddr(host)
	return err == nil && ip.IsLoopback()
}

// Summary returns non-secret settings for the startup log line.
func (c *Config) Summary() []any {
	return []any{
		"java_enabled", c.Java.Enabled, "java_port", c.Java.Port,
		"java_query_enabled", c.JavaQuery.Enabled, "bedrock_enabled", c.Bedrock.Enabled, "bedrock_port", c.Bedrock.Port,
		"interval", c.MonitorInterval, "timeout", c.MonitorTimeout, "jitter_pct", c.MonitorJitterPct,
		"failure_threshold", c.FailureThreshold, "stale_after", c.StaleAfter,
		"status_enabled", c.DiscordStatusEnabled, "alerts_enabled", c.DiscordAlertsEnabled,
		"min_edit_interval", c.StatusMinEditInterval, "refresh_interval", c.StatusRefreshInterval,
		"alert_cooldown", c.AlertCooldown, "retention_days", c.RetentionDays,
		"store_player_names", c.StorePlayerNames, "web_enabled", c.WebEnabled,
		"web_listen", c.WebListenAddress, "web_auth", c.WebAuthEnabled, "log_level", c.LogLevel,
	}
}
