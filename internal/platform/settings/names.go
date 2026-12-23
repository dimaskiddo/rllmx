// Package settings validates the configuration names and values the env file
// carries. A misspelled variable in a group the product owns is refused here.
package settings

import (
	"fmt"
	"regexp"
	"slices"
	"strings"
)

var namePattern = regexp.MustCompile(`^[A-Z]+(_[A-Z0-9]+)+$`)

// ownedGroups are the prefixes whose variables the product owns. An entry in
// one of them that the code does not read is a typo, not another program's name.
var ownedGroups = []string{
	"SERVER_", "HTTP_", "AUTH_", "DB_", "ANALYTICS_", "CACHE_", "LOG_", "STREAM_",
	"UPSTREAM_", "OAUTH_", "MEDIA_", "SAVER_", "CATALOG_", "TRANSLATOR_", "PROVIDER_", "TRACE_",
	"SCHEDULED_", "GUARDRAIL_", "UPTIME_",
}

// known lists every variable a config file reads. A variable joins the list in
// the same change that starts reading it; a test compares the two directions.
var known = []string{
	"CACHE_RESPONSE_MAX_ENTRIES", "CACHE_RESPONSE_MAX_MB",
	"APP_ENV", "APP_HOST", "APP_PORT", "APP_URL",
	"ANALYTICS_RETENTION_DAYS",
	"CATALOG_SYNC",
	"AUTH_ADMIN_USERNAME", "AUTH_API_KEY_SECRET", "AUTH_CAPTCHA_PROVIDER", "AUTH_CAPTCHA_SECRET", "AUTH_CAPTCHA_SITE_KEY",
	"AUTH_COOKIE_SECURE", "AUTH_INITIAL_PASSWORD", "AUTH_IP_CONCURRENCY", "AUTH_IP_RATE_LIMIT_RPM",
	"AUTH_MACHINE_ID_SALT", "AUTH_REFUSE_DEFAULT_PASSWORD", "AUTH_SSO_ADMIN", "AUTH_MAX_USERS", "AUTH_SESSION_TTL",
	"DATA_DIR", "JWT_SECRET",
	"DB_CONNECTION", "DB_DATABASE", "DB_DATABASE_ANALYTICS", "DB_ENCRYPTION_SECRET", "DB_HOST", "DB_MAX_OPEN_CONNS",
	"DB_PASSWORD", "DB_PORT", "DB_SCHEMA", "DB_SSLMODE", "DB_USERNAME",
	"GUARDRAIL_ALLOW_HOSTS", "GUARDRAIL_ALLOW_MODELS", "GUARDRAIL_ALLOW_PROVIDERS",
	"HTTP_COMPRESSION", "HTTP_H2C", "HTTP_HEALTH_BUILD_INFO",
	"HTTP_SERVER_IDLE_TIMEOUT", "HTTP_SERVER_READ_HEADER_TIMEOUT", "HTTP_SERVER_SHUTDOWN_GRACE",
	"LOG_LEVEL", "LOG_OUTPUT",
	"MEDIA_SEARXNG_URL", "MEDIA_VIDEO_TIMEOUT",
	"METRICS_PASSWORD", "METRICS_TOKEN", "METRICS_USERNAME",
	"OAUTH_BACKGROUND_REFRESH", "OAUTH_CALLBACK_HOST", "OAUTH_CLIENT_ID_CLAUDE", "OAUTH_CLIENT_ID_CODEX", "OAUTH_CLIENT_ID_CHATGPT", "OAUTH_CLIENT_ID_ANTIGRAVITY", "OAUTH_CLIENT_ID_GITHUB", "OAUTH_CLIENT_ID_GOOGLE", "OAUTH_CLIENT_ID_GOOGLE_AI_PLAN",
	"OAUTH_CLIENT_ID_KIMI", "OAUTH_CLIENT_ID_MINIMAX_CODE", "OAUTH_CLIENT_ID_MUSE", "OAUTH_CLIENT_ID_NOUS", "OAUTH_CLIENT_ID_OPENCODE", "OAUTH_CLIENT_ID_XAI",
	"OAUTH_CLIENT_SECRET_ANTIGRAVITY", "OAUTH_CLIENT_SECRET_GOOGLE", "OAUTH_CLIENT_SECRET_GOOGLE_AI_PLAN", "OAUTH_REFRESH_DELAY", "OAUTH_REFRESH_GOOGLE_DELAY",
	"REDIS_DB", "REDIS_HOST", "REDIS_PASSWORD", "REDIS_PORT", "REDIS_TLS", "REDIS_TLS_CA_FILE", "REDIS_TLS_CERT_FILE",
	"REDIS_TLS_KEY_FILE", "REDIS_TLS_SERVER_NAME", "REDIS_USERNAME",
	"SAVER_HEADROOM_URL",
	"SCHEDULED_AGENT_VERSIONS", "SCHEDULED_CRON_AGENT_VERSION", "SCHEDULED_CRON_ANALYTICS_RETENTION", "SCHEDULED_CRON_HOUSEKEEPING", "SCHEDULED_CRON_PROVIDER_MODELS", "SCHEDULED_ENABLED", "SCHEDULED_PROVIDER_MODELS",
	"SERVER_MAX_BODY_MB", "SERVER_TRUSTED_PROXIES", "SERVER_TRUST_LOOPBACK",
	"SERVER_TLS_CERT_FILE", "SERVER_TLS_KEY_FILE",
	"STREAM_EMPTY_PEEK_DEADLINE", "STREAM_FIRST_CHUNK_TIMEOUT", "STREAM_KEEPALIVE", "STREAM_RESPONSES_JSON_IDLE", "STREAM_STALL_TIMEOUT", "STREAM_USAGE_WAIT",
	"TRACE_ENABLED", "TRACE_ENDPOINT", "TRACE_HEADERS", "TRACE_PROPAGATE_UPSTREAM", "TRACE_SAMPLE_RATIO", "TRACE_SERVICE_NAME",
	"UPSTREAM_ALLOW_PRIVATE", "UPSTREAM_ANTIGRAVITY_MAX_429", "UPSTREAM_CLAUDE_CLI_VERSION", "UPSTREAM_CONNECT_TIMEOUT", "UPSTREAM_HTTP3", "UPSTREAM_KIRO_CREATE_RESPONSE", "UPSTREAM_MINIMAX_SIGN_SECRET", "UPSTREAM_TLS_CURVE", "UPSTREAM_TLS_FINGERPRINT",
	"UPSTREAM_RATE_LIMIT_BURST", "UPSTREAM_RATE_LIMIT_MAX_WAIT", "UPSTREAM_RATE_LIMIT_RPM",
	"UPTIME_HEARTBEAT_INTERVAL", "UPTIME_HEARTBEAT_TIMEOUT", "UPTIME_HEARTBEAT_URL",
}

// retired lists variables an older release read and this one does not. They
// are accepted so an existing file still starts, and reported by the loader
// that replaced them; they are not required to be listed anywhere.
var retired = []string{
	"LOG_CHANNEL", "SCHEDULED_CRON_VACUUM",
}

// CheckNames refuses a name in an owned group that the code does not read, and
// a lower-case or mixed-case spelling of a name it does. Other names pass: the
// file may be shared with other programs. The error names the variable only.
func CheckNames(names []string) error {
	for _, name := range names {
		if strings.HasPrefix(name, "=") {
			continue
		}
		upper := strings.ToUpper(name)
		if slices.Contains(known, name) || slices.Contains(retired, name) {
			continue
		}
		if slices.Contains(known, upper) || hasOwnedPrefix(upper) {
			return fmt.Errorf("settings: unknown variable %s", name)
		}
	}
	return nil
}

func hasOwnedPrefix(upper string) bool {
	return slices.ContainsFunc(ownedGroups, func(g string) bool { return strings.HasPrefix(upper, g) })
}
