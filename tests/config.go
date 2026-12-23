package tests

import (
	"fmt"
	"strings"

	"github.com/dimaskiddo/rllmx/internal/platform/settings"
)

// Config is a configuration for a test, given by setting name. A name follows
// the shape the old table used ("http.server.idle_timeout"); Env maps it to the
// variable the loader reads ("HTTP_SERVER_IDLE_TIMEOUT").
type Config struct {
	Values map[string]any
}

// Env is the configuration as the loader reads it.
func (c Config) Env() settings.Env { return settings.FixedEnv(envValues(c.Values)) }

// Settings resolves the whole configuration over the defaults. A value that the
// start would refuse panics, so a test fails where it set it.
func (c Config) Settings() *settings.Config {
	cfg, err := settings.Load(c.Env())
	if err != nil {
		panic("tests: " + err.Error())
	}
	return cfg
}

// envValues maps the dotted names tests write to the variables they name.
func envValues(values map[string]any) map[string]string {
	out := make(map[string]string, len(values))
	for key, v := range values {
		name, ok := envName(key)
		if !ok {
			continue
		}
		out[name] = fmt.Sprint(v)
	}
	return out
}

func envName(key string) (string, bool) {
	switch key {
	case "app.data_dir":
		return "DATA_DIR", true
	case "app.env":
		return "APP_ENV", true
	case "http.host":
		return "APP_HOST", true
	case "http.port":
		return "APP_PORT", true
	case "http.url":
		return "APP_URL", true
	// The header cap is a constant now, so a test that sets it changes nothing.
	case "http.drivers.gin.header_limit":
		return "", false
	case "http.guard.max_body_mb":
		return "SERVER_MAX_BODY_MB", true
	case "http.guard.trust_loopback":
		return "SERVER_TRUST_LOOPBACK", true
	case "http.guard.trusted_proxies":
		return "SERVER_TRUSTED_PROXIES", true
	case "http.tls.ssl.cert":
		return "SERVER_TLS_CERT_FILE", true
	case "http.tls.ssl.key":
		return "SERVER_TLS_KEY_FILE", true
	case "logging.output":
		return "LOG_OUTPUT", true
	case "logging.level":
		return "LOG_LEVEL", true
	case "database.default":
		return "DB_CONNECTION", true
	case "database.encryption_secret":
		return "DB_ENCRYPTION_SECRET", true
	case "database.analytics.retention_days":
		return "ANALYTICS_RETENTION_DAYS", true
	case "jwt.secret":
		return "JWT_SECRET", true
	case "SCHEDULED_CRON_VACUUM":
		return "SCHEDULED_CRON_VACUUM", true
	case "database.connections.sqlite.database":
		return "DB_DATABASE", true
	case "database.connections.sqlite_analytics.database":
		return "DB_DATABASE_ANALYTICS", true
	}
	if rest, ok := strings.CutPrefix(key, "database.connections.postgres."); ok {
		if name, ok := map[string]string{
			"schema": "DB_SCHEMA", "host": "DB_HOST", "port": "DB_PORT", "username": "DB_USERNAME",
			"password": "DB_PASSWORD", "sslmode": "DB_SSLMODE", "database": "DB_DATABASE",
		}[rest]; ok {
			return name, true
		}
		return "", false
	}
	if rest, ok := strings.CutPrefix(key, "database.redis.default."); ok {
		if name, ok := map[string]string{
			"host": "REDIS_HOST", "port": "REDIS_PORT", "password": "REDIS_PASSWORD",
			"database": "REDIS_DB", "username": "REDIS_USERNAME", "tls_enabled": "REDIS_TLS",
			"tls_ca_file": "REDIS_TLS_CA_FILE", "tls_cert_file": "REDIS_TLS_CERT_FILE",
			"tls_key_file": "REDIS_TLS_KEY_FILE", "tls_server_name": "REDIS_TLS_SERVER_NAME",
		}[rest]; ok {
			return name, true
		}
		return "", false
	}
	if rest, ok := strings.CutPrefix(key, "oauth."); ok {
		if name, ok := oauthEnv[rest]; ok {
			return name, true
		}
	}
	group, rest, found := strings.Cut(key, ".")
	if !found {
		return "", false
	}
	switch group {
	case "auth", "cache", "catalog", "http", "logging", "media", "metrics", "saver", "scheduled", "stream", "trace", "upstream":
		return strings.ToUpper(group) + "_" + strings.ToUpper(strings.ReplaceAll(rest, ".", "_")), true
	}
	return "", false
}

// oauthEnv maps the dotted OAuth names to their variables.
var oauthEnv = map[string]string{
	"callback_host":                "OAUTH_CALLBACK_HOST",
	"background_refresh":           "OAUTH_BACKGROUND_REFRESH",
	"refresh_delay":                "OAUTH_REFRESH_DELAY",
	"refresh_google_delay":         "OAUTH_REFRESH_GOOGLE_DELAY",
	"claude_client_id":             "OAUTH_CLIENT_ID_CLAUDE",
	"codex_client_id":              "OAUTH_CLIENT_ID_CODEX",
	"chatgpt_client_id":            "OAUTH_CLIENT_ID_CHATGPT",
	"github_client_id":             "OAUTH_CLIENT_ID_GITHUB",
	"kimi_client_id":               "OAUTH_CLIENT_ID_KIMI",
	"muse_client_id":               "OAUTH_CLIENT_ID_MUSE",
	"minimax_code_client_id":       "OAUTH_CLIENT_ID_MINIMAX_CODE",
	"nous_client_id":               "OAUTH_CLIENT_ID_NOUS",
	"opencode_client_id":           "OAUTH_CLIENT_ID_OPENCODE",
	"xai_client_id":                "OAUTH_CLIENT_ID_XAI",
	"google_client_id":             "OAUTH_CLIENT_ID_GOOGLE",
	"google_client_secret":         "OAUTH_CLIENT_SECRET_GOOGLE",
	"antigravity_client_id":        "OAUTH_CLIENT_ID_ANTIGRAVITY",
	"antigravity_client_secret":    "OAUTH_CLIENT_SECRET_ANTIGRAVITY",
	"google_ai_plan_client_id":     "OAUTH_CLIENT_ID_GOOGLE_AI_PLAN",
	"google_ai_plan_client_secret": "OAUTH_CLIENT_SECRET_GOOGLE_AI_PLAN",
}

// ServerValues are the listener and guard settings at their defaults.
func ServerValues() map[string]any {
	return map[string]any{
		"http.host":                       "127.0.0.1",
		"http.port":                       "20128",
		"http.url":                        "",
		"http.server.read_header_timeout": "10s",
		"http.server.idle_timeout":        "120s",
		"http.server.shutdown_grace":      "30s",
		"auth.session_ttl":                "24h",
		"http.compression":                true,
		"http.h2c":                        false,
		"http.drivers.gin.header_limit":   64,
		"http.tls.ssl.cert":               "",
		"http.tls.ssl.key":                "",
		"http.guard.max_body_mb":          128,
		"http.guard.trust_loopback":       true,
		"http.guard.trusted_proxies":      "",
		"upstream.connect_timeout":        "60s",
		"upstream.allow_private":          "",
		"upstream.claude_cli_version":     "",
		"stream.first_chunk_timeout":      "200s",
		"stream.stall_timeout":            "360s",
		"stream.usage_wait":               "3s",
		"media.video_timeout":             "120s",
		"media.searxng_url":               "",
		"oauth.callback_host":             "127.0.0.1",
		"oauth.background_refresh":        true,
		"oauth.refresh_delay":             "1500ms",
		"app.data_dir":                    "/var/lib/rllmx",
		"database.redis.default.host":     "",
		"database.redis.default.port":     "6379",
		"database.redis.default.database": 0,
	}
}
