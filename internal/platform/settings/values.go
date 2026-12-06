package settings

import (
	"errors"
	"strconv"
	"strings"
	"time"
)

// duration reads a time setting. A value that cannot be read or is out of range
// falls back to its default and is reported: none of these settings decides
// where the program connects or whom it trusts.
func duration(env Env, name string, lo, hi, def time.Duration, n *Notices) time.Duration {
	raw, ok := env.Lookup(name)
	if !ok {
		return def
	}
	raw = strings.TrimSpace(raw)
	if raw == "" {
		return def
	}
	d, err := time.ParseDuration(raw)
	if err != nil {
		n.warn(name, "must be a duration between "+lo.String()+" and "+hi.String(), def.String())
		return def
	}
	if d < lo || d > hi {
		n.warn(name, "must be a duration between "+lo.String()+" and "+hi.String(), def.String())
		return def
	}
	return d
}

// number reads an integer setting within its bounds, with the same fallback.
func number(env Env, name string, lo, hi, def int, n *Notices) int {
	raw, ok := env.Lookup(name)
	if !ok {
		return def
	}
	got, err := strconv.Atoi(strings.TrimSpace(raw))
	if err != nil {
		n.warn(name, "must be a number between "+strconv.Itoa(lo)+" and "+strconv.Itoa(hi), strconv.Itoa(def))
		return def
	}
	if got < lo || got > hi {
		n.warn(name, "must be between "+strconv.Itoa(lo)+" and "+strconv.Itoa(hi), strconv.Itoa(def))
		return def
	}
	return got
}

// port reads a TCP port. A port is a dial or listen target, so a value that is
// not a number between 1 and 65535 stops the load instead of becoming the
// default.
func port(env Env, name string, def int) (int, error) {
	raw, ok := env.Lookup(name)
	if !ok {
		return def, nil
	}
	n, err := strconv.Atoi(strings.TrimSpace(raw))
	if err != nil || n < 1 || n > 65535 {
		return 0, errors.New("settings: " + name + ": must be between 1 and 65535")
	}
	return n, nil
}

// switchOf reads an on-or-off setting. A word it does not know would switch a
// feature off on a typo, so it is reported and the default applies instead.
func switchOf(env Env, name string, def bool, n *Notices) bool {
	raw, ok := env.Lookup(name)
	if !ok {
		return def
	}
	b, err := strconv.ParseBool(strings.TrimSpace(raw))
	if err != nil {
		n.warn(name, "must be true or false", strconv.FormatBool(def))
		return def
	}
	return b
}

// strictBool reads a true or false setting. An empty one is false, and one that
// is neither stops the start: a typo must never turn a safety switch off, or a
// switch that sends a secret on.
func strictBool(env Env, name string) (bool, error) {
	raw, ok := env.Lookup(name)
	if !ok {
		return false, nil
	}
	b, err := strconv.ParseBool(strings.TrimSpace(raw))
	if err != nil {
		return false, errors.New("settings: " + name + ": must be true or false")
	}
	return b, nil
}

// text reads a trimmed string setting.
func text(env Env, name string) string { return strings.TrimSpace(env.String(name, "")) }
