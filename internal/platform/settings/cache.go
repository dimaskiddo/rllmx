package settings

import (
	"crypto/tls"
	"crypto/x509"
	"errors"
	"net"
	"os"
	"strconv"
	"strings"
	"unicode"

	"github.com/dimaskiddo/rllmx/internal/platform/file"
	"github.com/dimaskiddo/rllmx/internal/platform/network"
)

const (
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
	// Addr, Username, Password and DB name the shared store.
	Addr     string
	Username string
	Password string
	DB       int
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
func LoadCache(env Env) (*Cache, error) {
	c := &Cache{}
	c.ResponseMaxEntries = number(env, "CACHE_RESPONSE_MAX_ENTRIES", 1, maxResponseEntries, 1000, &c.Notices)
	c.ResponseMaxBytes = int64(number(env, "CACHE_RESPONSE_MAX_MB", 1, maxResponseMB, 64, &c.Notices)) << 20
	host := text(env, "REDIS_HOST")
	if host == "" {
		return c, nil
	}
	p, err := port(env, "REDIS_PORT", 6379)
	if err != nil {
		return nil, err
	}
	db, err := redisDB(env)
	if err != nil {
		return nil, err
	}
	c.Shared = true
	c.Addr = net.JoinHostPort(host, strconv.Itoa(p))
	c.Username = text(env, "REDIS_USERNAME")
	c.Password = text(env, "REDIS_PASSWORD")
	c.DB = db
	if c.TLS, err = redisTLS(env, host); err != nil {
		return nil, err
	}
	if c.TLS == nil && !network.IsLoopbackHost(host) {
		c.Warnings = append(c.Warnings, "REDIS_HOST is not this machine and the connection is not encrypted: cached values and the Redis password cross the network in clear text; set REDIS_TLS=true")
	}
	return c, nil
}

// redisDB reads REDIS_DB. It is a number and never negative.
func redisDB(env Env) (int, error) {
	raw, ok := env.Lookup("REDIS_DB")
	if !ok {
		return 0, nil
	}
	n, err := strconv.Atoi(strings.TrimSpace(raw))
	if err != nil || n < 0 {
		return 0, errors.New("settings: REDIS_DB: must not be negative")
	}
	return n, nil
}

// maxTLSFile bounds a certificate or key file: a real one is a few kilobytes.
const maxTLSFile = 1 << 20

// redisTLS builds the client TLS configuration from the REDIS_TLS* settings. It
// answers nil when TLS is off. The server certificate and its name are always
// checked, against the system roots or the configured CA file, and nothing here
// can switch that off. A problem names the variable and never its value.
func redisTLS(env Env, host string) (*tls.Config, error) {
	on, err := strictBool(env, "REDIS_TLS")
	if err != nil {
		return nil, err
	}
	if !on {
		for _, name := range []string{"REDIS_TLS_CA_FILE", "REDIS_TLS_CERT_FILE", "REDIS_TLS_KEY_FILE", "REDIS_TLS_SERVER_NAME"} {
			if text(env, name) != "" {
				return nil, errors.New("settings: " + name + ": is set but REDIS_TLS is not true")
			}
		}
		return nil, nil
	}
	out := &tls.Config{MinVersion: tls.VersionTLS12, ServerName: host}
	if name := text(env, "REDIS_TLS_SERVER_NAME"); name != "" {
		if strings.ContainsFunc(name, func(r rune) bool { return unicode.IsSpace(r) || unicode.IsControl(r) }) || len(name) > 253 {
			return nil, errors.New("settings: REDIS_TLS_SERVER_NAME: must be one host name")
		}
		out.ServerName = name
	}
	if path := text(env, "REDIS_TLS_CA_FILE"); path != "" {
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
	certPath, keyPath := text(env, "REDIS_TLS_CERT_FILE"), text(env, "REDIS_TLS_KEY_FILE")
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
