package settings

import (
	"errors"
	"net/netip"
	"net/url"
	"strconv"
	"strings"
	"time"

	"github.com/dimaskiddo/rllmx/internal/platform/network"
)

const (
	minReadHeaderTimeout = time.Second
	maxReadHeaderTimeout = 5 * time.Minute
	minIdleTimeout       = time.Second
	maxIdleTimeout       = time.Hour
	minShutdownGrace     = time.Second
	maxShutdownGrace     = 10 * time.Minute

	// headerLimitKiB bounds one request line and its headers.
	headerLimitKiB = 64
)

// Server is the validated view of the listener and guard settings.
type Server struct {
	Notices

	Host string
	Port int
	// URL is the base address people reach the gateway at, or empty.
	URL string

	ReadHeaderTimeout time.Duration
	IdleTimeout       time.Duration
	ShutdownGrace     time.Duration
	HeaderLimitKiB    int

	// CertFile and KeyFile turn the listener into a TLS one when both are set.
	CertFile string
	KeyFile  string

	MaxBodyMB      int
	TrustLoopback  bool
	TrustedProxies []netip.Prefix

	// Compression turns on gzip and Brotli for the answers worth compressing.
	// A proxy that compresses already makes it redundant, not harmful: a
	// response that carries an encoding is never compressed twice.
	Compression bool
	// H2C lets the plain listener speak HTTP/2 without TLS, for a reverse proxy
	// that multiplexes streams to the router.
	H2C bool
	// HealthBuildInfo names the version and commit in GET /health. Off answers
	// only {"ok":true}, so a probe cannot fingerprint the deployment.
	HealthBuildInfo bool
}

// LoadServer reads and checks the server settings. Errors name the variable and
// never repeat its value.
func LoadServer(env Env) (*Server, error) {
	s := &Server{
		Host:           env.String("APP_HOST", "127.0.0.1"),
		Port:           20128,
		HeaderLimitKiB: headerLimitKiB,
		CertFile:       text(env, "SERVER_TLS_CERT_FILE"),
		KeyFile:        text(env, "SERVER_TLS_KEY_FILE"),
		TrustLoopback:  true,
	}
	var err error
	if s.Port, err = port(env, "APP_PORT", s.Port); err != nil {
		return nil, err
	}
	if (s.CertFile == "") != (s.KeyFile == "") {
		return nil, errors.New("settings: SERVER_TLS_CERT_FILE and SERVER_TLS_KEY_FILE: set both the certificate and the key, or neither")
	}
	if raw, ok := env.Lookup("SERVER_TRUST_LOOPBACK"); ok {
		b, err := strconv.ParseBool(strings.TrimSpace(raw))
		if err != nil {
			return nil, errors.New("settings: SERVER_TRUST_LOOPBACK: must be true or false")
		}
		s.TrustLoopback = b
	}
	s.MaxBodyMB = number(env, "SERVER_MAX_BODY_MB", 1, 1<<20, 128, &s.Notices)
	s.ReadHeaderTimeout = duration(env, "HTTP_SERVER_READ_HEADER_TIMEOUT", minReadHeaderTimeout, maxReadHeaderTimeout, 10*time.Second, &s.Notices)
	s.IdleTimeout = duration(env, "HTTP_SERVER_IDLE_TIMEOUT", minIdleTimeout, maxIdleTimeout, 2*time.Minute, &s.Notices)
	s.ShutdownGrace = duration(env, "HTTP_SERVER_SHUTDOWN_GRACE", minShutdownGrace, maxShutdownGrace, 30*time.Second, &s.Notices)
	s.Compression = switchOf(env, "HTTP_COMPRESSION", true, &s.Notices)
	s.H2C = switchOf(env, "HTTP_H2C", false, &s.Notices)
	s.HealthBuildInfo = switchOf(env, "HTTP_HEALTH_BUILD_INFO", true, &s.Notices)

	if s.TrustedProxies, err = parseProxies(env.String("SERVER_TRUSTED_PROXIES", "")); err != nil {
		return nil, err
	}
	if s.URL, err = parseURL(env.String("APP_URL", "")); err != nil {
		return nil, err
	}
	return s, nil
}

// parseProxies accepts addresses and CIDR ranges separated by commas. A bare
// address becomes a single-host range.
func parseProxies(raw string) ([]netip.Prefix, error) {
	var out []netip.Prefix
	for item := range strings.SplitSeq(raw, ",") {
		item = strings.TrimSpace(item)
		if item == "" {
			continue
		}
		if p, err := netip.ParsePrefix(item); err == nil {
			out = append(out, p)
			continue
		}
		a, err := netip.ParseAddr(item)
		if err != nil {
			return nil, errors.New("settings: SERVER_TRUSTED_PROXIES: an entry is not an address or CIDR range")
		}
		out = append(out, netip.PrefixFrom(a, a.BitLen()))
	}
	return out, nil
}

// parseURL returns the base URL in canonical form (lower-case scheme and host,
// no trailing slash). It is http or https with a host and nothing else, and
// https unless the host is this machine.
func parseURL(raw string) (string, error) {
	raw = strings.TrimSpace(raw)
	if raw == "" {
		return "", nil
	}
	bad := errors.New("settings: APP_URL: must be an http or https base URL such as https://gw.example.com")
	u, err := url.Parse(raw)
	if err != nil || u.Host == "" || u.Hostname() == "" || u.User != nil || u.RawQuery != "" || u.Fragment != "" || u.ForceQuery {
		return "", bad
	}
	if u.Path != "" && u.Path != "/" {
		return "", bad
	}
	scheme := strings.ToLower(u.Scheme)
	switch scheme {
	case "https":
	case "http":
		if !network.IsLoopbackHost(u.Hostname()) {
			return "", errors.New("settings: APP_URL: must use https unless the host is this machine")
		}
	default:
		return "", bad
	}
	return scheme + "://" + strings.ToLower(u.Host), nil
}
