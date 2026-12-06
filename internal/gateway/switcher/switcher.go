// Package switcher decides whether a request for a watched model should be sent
// to another one: the settings it reads and the count of requests one task has
// made. It holds no I/O and no state.
package switcher

import (
	"strings"

	"github.com/dimaskiddo/rllmx/internal/platform/codec"
	"github.com/dimaskiddo/rllmx/internal/store/document"
)

// BypassHeader turns the switcher off for one request.
const BypassHeader = "x-9router-auto-switch"

// The bounds a rule is read and written under. The settings API validates a
// write against the same values this reader enforces.
const (
	MaxRules   = 32
	MaxNameLen = 128
	MinLimit   = 1
	MaxLimit   = 100000
)

// Rule moves the rest of a task to Target once the task has sent Limit requests
// for Model.
type Rule struct {
	Model  string `json:"model"`
	Target string `json:"target"`
	Limit  int    `json:"limit"`
}

// Settings is the switcher's configuration for one request.
type Settings struct {
	Enabled bool
	Rules   []Rule
}

// Read projects the settings row. A rule outside its bounds is dropped rather
// than clamped: a limit nobody chose is not one to enforce. A field a rule once
// had and no longer has is ignored.
func Read(doc document.Doc) Settings {
	s := Settings{Enabled: doc.Bool("autoSwitchEnabled", false)}
	raw, ok := doc.GetRaw("autoSwitchRules")
	if !s.Enabled || !ok {
		return s
	}
	var rules []Rule
	if codec.Unmarshal([]byte(raw), &rules) != nil {
		return s
	}
	for _, r := range rules {
		if len(s.Rules) == MaxRules {
			break
		}
		if Valid(r) {
			s.Rules = append(s.Rules, r)
		}
	}
	return s
}

// Valid reports whether a rule is within every bound.
func Valid(r Rule) bool {
	return nameOK(r.Model) && nameOK(r.Target) && r.Model != r.Target &&
		r.Limit >= MinLimit && r.Limit <= MaxLimit
}

func nameOK(n string) bool {
	return n != "" && len(n) <= MaxNameLen && n == strings.TrimSpace(n)
}
