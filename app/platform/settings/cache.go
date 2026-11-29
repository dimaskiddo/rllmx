package settings

import (
	"crypto/tls"
	"crypto/x509"
	"errors"
	"fmt"
	"os"
	"strconv"
	"strings"
	"unicode"

	"github.com/goravel/framework/contracts/config"

	"rllmx/app/platform/file"
	"rllmx/app/platform/network"
)

const (
	responseEntriesKey = "cache.response.max_entries"
	responseMBKey      = "cache.response.max_mb"

	maxResponseEntries = 100000
	maxResponseMB      = 4096
)

// Cache is the validated view of the cache settings: whether Redis is used, and
// how much the in-process response cache may hold. Redis is optional: with no
// host the shared groups stay in the process memory store.
type Cache struct {
	Notices

	// Shared is true when a Redis (or Valkey) host is configured.
	Shared bool
	// TLS is the client configuration for an encrypted connection to Redis, or
	// nil for a plain one. It always verifies the server's certificate and name.
	TLS *tls.Config
	// ResponseMaxEntries and ResponseMaxBytes bound the response cache in the
	// process memory store. They do not apply when Shared is true.
	ResponseMaxEntries int
	ResponseMaxBytes   int64
}

// LoadCache reads the cache settings. The sizes are tuning values and fall back
// to their defaults; the REDIS_* endpoint is not checked while REDIS_HOST is
// empty, because nothing reads it then.
func LoadCache(cfg config.Config) (*Cache, error) {
	c := &Cache{}
	c.ResponseMaxEntries = number(cfg, responseEntriesKey, "CACHE_RESPONSE_MAX_ENTRIES", 1, maxResponseEntries, 1000, &c.Notices)
	c.ResponseMaxBytes = int64(number(cfg, responseMBKey, "CACHE_RESPONSE_MAX_MB", 1, maxResponseMB, 64, &c.Notices)) << 20
	host := cfg.GetString("database.redis.default.host")
	if host == "" {
		return c, nil
	}
	if p, err := strconv.Atoi(cfg.GetString("database.redis.default.port", "6379")); err != nil || p < 1 || p > 65535 {
		return nil, errors.New("settings: REDIS_PORT: must be between 1 and 65535")
	}
	if cfg.GetInt("database.redis.default.database") < 0 {
		return nil, errors.New("settings: REDIS_DB: must not be negative")
	}
	c.Shared = true
	var err error
	if c.TLS, err = redisTLS(cfg, host); err != nil {
		return nil, err
	}
	if c.TLS == nil && !network.IsLoopbackHost(host) {
		c.Warnings = append(c.Warnings, "REDIS_HOST is not this machine and the connection is not encrypted: cached values and the Redis password cross the network in clear text; set REDIS_TLS=true")
	}
	return c, nil
}

// maxTLSFile bounds a certificate or key file: a real one is a few kilobytes.
const maxTLSFile = 1 << 20

// redisTLS builds the client TLS configuration from the REDIS_TLS* settings. It
// answers nil when TLS is off. The server certificate and its name are always
// checked, against the system roots or the configured CA file, and nothing here
// can switch that off. A problem names the variable and never its value.
func redisTLS(cfg config.Config, host string) (*tls.Config, error) {
	on, err := tlsSwitch(cfg)
	if err != nil {
		return nil, err
	}
	if !on {
		for _, key := range []string{"ca_file", "cert_file", "key_file", "server_name"} {
			if text(cfg, "database.redis.default.tls_"+key) != "" {
				return nil, errors.New("settings: REDIS_TLS_" + strings.ToUpper(key) + ": is set but REDIS_TLS is not true")
			}
		}
		return nil, nil
	}
	out := &tls.Config{MinVersion: tls.VersionTLS12, ServerName: host}
	if name := text(cfg, "database.redis.default.tls_server_name"); name != "" {
		if strings.ContainsFunc(name, func(r rune) bool { return unicode.IsSpace(r) || unicode.IsControl(r) }) || len(name) > 253 {
			return nil, errors.New("settings: REDIS_TLS_SERVER_NAME: must be one host name")
		}
		out.ServerName = name
	}
	if path := text(cfg, "database.redis.default.tls_ca_file"); path != "" {
		pem, err := readTLSFile(path)
		if err != nil {
			return nil, errors.New("settings: REDIS_TLS_CA_FILE: " + err.Error())
		}
		pool := x509.NewCertPool()
		if !pool.AppendCertsFromPEM(pem) {
			return nil, errors.New("settings: REDIS_TLS_CA_FILE: holds no PEM certificate")
		}
		out.RootCAs = pool
	}
	certPath, keyPath := text(cfg, "database.redis.default.tls_cert_file"), text(cfg, "database.redis.default.tls_key_file")
	switch {
	case certPath == "" && keyPath == "":
	case certPath == "" || keyPath == "":
		return nil, errors.New("settings: REDIS_TLS_CERT_FILE and REDIS_TLS_KEY_FILE: set both or neither")
	default:
		certPEM, err := readTLSFile(certPath)
		if err != nil {
			return nil, errors.New("settings: REDIS_TLS_CERT_FILE: " + err.Error())
		}
		keyPEM, err := readTLSFile(keyPath)
		if err != nil {
			return nil, errors.New("settings: REDIS_TLS_KEY_FILE: " + err.Error())
		}
		pair, err := tls.X509KeyPair(certPEM, keyPEM)
		if err != nil {
			return nil, errors.New("settings: REDIS_TLS_CERT_FILE and REDIS_TLS_KEY_FILE: do not form a certificate and key pair")
		}
		out.Certificates = []tls.Certificate{pair}
	}
	return out, nil
}

// readTLSFile reads one certificate or key file, bounded. The error says what
// went wrong without repeating the path.
func readTLSFile(path string) ([]byte, error) {
	f, err := os.Open(path)
	if err != nil {
		if errors.Is(err, os.ErrNotExist) {
			return nil, errors.New("the file does not exist")
		}
		return nil, errors.New("the file cannot be read")
	}
	defer f.Close()
	data, err := file.ReadCapped(f, maxTLSFile)
	if err != nil {
		return nil, errors.New("the file is too large or cannot be read")
	}
	return data, nil
}

func text(cfg config.Config, key string) string { return strings.TrimSpace(cfg.GetString(key)) }

// tlsSwitch reads REDIS_TLS. An unreadable value stops the start instead of
// meaning "off": a typo must never send the password in clear text.
func tlsSwitch(cfg config.Config) (bool, error) {
	v := cfg.Get("database.redis.default.tls_enabled")
	if b, ok := v.(bool); ok {
		return b, nil
	}
	raw := ""
	if v != nil {
		raw = strings.TrimSpace(fmt.Sprint(v))
	}
	if raw == "" {
		return false, nil
	}
	b, err := strconv.ParseBool(raw)
	if err != nil {
		return false, errors.New("settings: REDIS_TLS: must be true or false")
	}
	return b, nil
}
