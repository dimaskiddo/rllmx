package settings

import (
	"errors"
	"net/netip"
	"net/url"
	"strings"
	"time"

	"github.com/dimaskiddo/rllmx/internal/platform/network"
)

const (
	minHeartbeatInterval = 10 * time.Second
	maxHeartbeatInterval = 24 * time.Hour
	minHeartbeatTimeout  = time.Second
	maxHeartbeatTimeout  = 60 * time.Second
	maxHeartbeatURL      = 2048
)

// Heartbeat is the validated view of the UPTIME_HEARTBEAT_* settings.
type Heartbeat struct {
	Notices

	// URL is the push monitor's address. It carries the monitor's token, so it is
	// a secret and never leaves this struct except in the request itself.
	URL      string
	Interval time.Duration
	Timeout  time.Duration
}

// LoadHeartbeat reads the UPTIME_HEARTBEAT_* settings. An empty URL returns nil
// and reads nothing else. A URL that is unreadable or would send the token in
// clear text off this machine stops the start; the interval and the timeout
// are tuning, so a bad value falls back with a notice.
func LoadHeartbeat(env Env, allow *network.Allow) (*Heartbeat, error) {
	raw := text(env, "UPTIME_HEARTBEAT_URL")
	if raw == "" {
		return nil, nil
	}
	target, err := heartbeatURL(raw, allow)
	if err != nil {
		return nil, err
	}
	h := &Heartbeat{URL: target}
	h.Interval = duration(env, "UPTIME_HEARTBEAT_INTERVAL", minHeartbeatInterval, maxHeartbeatInterval, time.Minute, &h.Notices)
	h.Timeout = duration(env, "UPTIME_HEARTBEAT_TIMEOUT", minHeartbeatTimeout, maxHeartbeatTimeout, 10*time.Second, &h.Notices)
	return h, nil
}

// heartbeatURL checks the monitor address. Its errors never echo the value: the
// path or query is the monitor's token. Clear text is accepted only for this
// machine or a host the operator listed in UPSTREAM_ALLOW_PRIVATE.
func heartbeatURL(raw string, allow *network.Allow) (string, error) {
	bad := errors.New("settings: UPTIME_HEARTBEAT_URL: must be an https address with a host and no credentials or fragment")
	if len(raw) > maxHeartbeatURL {
		return "", errors.New("settings: UPTIME_HEARTBEAT_URL: is too long")
	}
	u, err := url.Parse(raw)
	if err != nil || u.Hostname() == "" || u.User != nil || u.Fragment != "" {
		return "", bad
	}
	switch u.Scheme {
	case "https":
	case "http":
		if !clearTextAllowed(u.Hostname(), allow) {
			return "", errors.New("settings: UPTIME_HEARTBEAT_URL: a clear-text http address is accepted only for this machine or a host in UPSTREAM_ALLOW_PRIVATE; use https")
		}
	default:
		return "", bad
	}
	return u.String(), nil
}

func clearTextAllowed(host string, allow *network.Allow) bool {
	if network.IsLoopbackHost(host) || allow.Permits(strings.ToLower(host)) {
		return true
	}
	ip, err := netip.ParseAddr(host)
	return err == nil && allow.PermitsAddr(ip)
}
