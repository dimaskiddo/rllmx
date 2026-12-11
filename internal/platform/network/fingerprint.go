package network

import (
	utls "github.com/refraction-networking/utls"
)

// Profile names a browser ClientHello a lane may present. The set is closed on
// purpose: a data file or a database row names one of these words, never a raw
// JA3 or JA4 string, so no stored value can shape a handshake.
type Profile string

const (
	// ProfileNone is the standard library's handshake.
	ProfileNone Profile = "none"
	// ProfileChromeAuto is the current Chrome handshake the pinned uTLS carries.
	ProfileChromeAuto Profile = "chrome_auto"
	// ProfileEdgeAuto is the Chromium family's handshake under the Edge name.
	ProfileEdgeAuto Profile = "edge_auto"
	// ProfileClaudeCode is the handshake and the request layout Claude Code sends
	// to Anthropic's own API: HTTP/1.1 only, no GREASE, a fixed extension order.
	ProfileClaudeCode Profile = "claude_code"
)

// ParseProfile reads a declared profile. An empty declaration is none; any word
// outside the set is refused.
func ParseProfile(raw string) (Profile, bool) {
	switch p := Profile(raw); p {
	case "", ProfileNone:
		return ProfileNone, true
	case ProfileChromeAuto, ProfileEdgeAuto, ProfileClaudeCode:
		return p, true
	}
	return ProfileNone, false
}

// Active reports whether the profile replaces the standard handshake.
func (p Profile) Active() bool {
	return p == ProfileChromeAuto || p == ProfileEdgeAuto || p == ProfileClaudeCode
}

// helloID is the uTLS preset behind a profile. Edge sends Chrome's handshake of
// the same version, so edge_auto shares the Chrome preset: uTLS's own Edge preset
// is a 2020 build and would sit beside a current Edge user agent.
func (p Profile) helloID() utls.ClientHelloID {
	return utls.HelloChrome_Auto
}
