// Package guardrail finds secrets and personal data in a request before it
// leaves for an upstream, and redacts, masks or refuses it. It reads and edits
// the hub request, so every client format shares one check. What it reports
// names rules and counts, never the text that matched.
package guardrail

import (
	"bytes"
	"errors"
	"fmt"
	"regexp"
	"strings"

	"github.com/dimaskiddo/rllmx/internal/platform/codec"
)

// Action is what a rule does to a match.
type Action string

const (
	// Off turns the whole policy off. It is a mode, never a rule action.
	Off Action = "off"
	// Detect counts a match and sends the request on as it is.
	Detect Action = "detect"
	// Redact replaces a match with a fixed typed placeholder.
	Redact Action = "redact"
	// Mask replaces a match with a per-request token that the answer turns back.
	Mask Action = "mask"
	// Block refuses the request.
	Block Action = "block"
	// Custom is a mode that leaves each detector its own action. It is never a
	// rule action.
	Custom Action = "custom"
)

// Limits on what an admin can save.
const (
	MaxRaw     = 32 << 10
	MaxRules   = 32
	MaxPattern = 512
	maxName    = 48
)

// Category names for the findings of the built-in detectors and custom rules.
const (
	CategorySecret = "secret"
	CategoryPII    = "pii"
	CategoryCustom = "custom"
)

var (
	namePattern = regexp.MustCompile(`^[a-z0-9_-]{1,48}$`)
	actions     = map[Action]bool{Detect: true, Redact: true, Mask: true, Block: true}
)

type config struct {
	Mode      string                  `json:"mode"`
	Detectors map[string]detectorConf `json:"detectors"`
	Rules     []ruleConf              `json:"rules"`
}

type detectorConf struct {
	Enabled *bool  `json:"enabled"`
	Action  string `json:"action"`
}

type ruleConf struct {
	Name    string `json:"name"`
	Kind    string `json:"kind"`
	Pattern string `json:"pattern"`
	Action  string `json:"action"`
	Enabled *bool  `json:"enabled"`
}

// rule is one compiled detector or custom rule.
type rule struct {
	id       string
	label    string
	category string
	action   Action
	custom   bool
	re       *regexp.Regexp
	// group is the submatch to replace; 0 is the whole match.
	group int
	// need holds lower-case literals; the rule runs only on text that contains
	// one, which keeps a large tool output from running every pattern.
	need   []string
	digits bool
	check  func(span string) bool
}

// Policy is a compiled configuration. It is immutable and shared by requests.
type Policy struct {
	mode      Action
	rules     []rule
	enforcing bool
}

// Parse validates and compiles a guardrails document. Empty input, or a document
// with no mode, is a policy that detects. It is the one validator: the settings
// write and the request path both call it, so a saved document always compiles.
func Parse(raw []byte) (*Policy, error) {
	if len(raw) > MaxRaw {
		return nil, fmt.Errorf("the guardrail settings are over %d KiB", MaxRaw>>10)
	}
	var c config
	if len(bytes.TrimSpace(raw)) > 0 {
		dec := codec.NewDecoder(bytes.NewReader(raw))
		dec.DisallowUnknownFields()
		if err := dec.Decode(&c); err != nil {
			return nil, errors.New("the guardrail settings are not valid")
		}
	}
	p := &Policy{mode: Detect}
	switch c.Mode {
	case "":
	case string(Off), string(Detect), string(Redact), string(Mask), string(Block), string(Custom):
		p.mode = Action(c.Mode)
	default:
		return nil, errors.New("mode must be off, detect, redact, mask, block or custom")
	}
	known := map[string]bool{}
	for _, s := range builtins {
		known[s.id] = true
	}
	for id, d := range c.Detectors {
		if !known[id] {
			return nil, fmt.Errorf("unknown detector %q", cut(id))
		}
		if d.Action != "" && !actions[Action(d.Action)] {
			return nil, fmt.Errorf("detector %s: action must be detect, redact, mask or block", id)
		}
	}
	for _, s := range builtins {
		d := c.Detectors[s.id]
		if (d.Enabled == nil && s.off) || (d.Enabled != nil && !*d.Enabled) {
			continue
		}
		p.rules = append(p.rules, s.compile(p.detectorAction(s, d.Action)))
	}
	if err := p.addCustom(c.Rules); err != nil {
		return nil, err
	}
	for _, r := range p.rules {
		if r.action == Redact || r.action == Mask || r.action == Block {
			p.enforcing = true
		}
	}
	return p, nil
}

// detectorAction is what a built-in detector does: its own action under the
// custom mode or when it keeps one, else the mode's, so a fixed mode cannot be
// undone by a stored per-detector choice.
func (p *Policy) detectorAction(s spec, own string) Action {
	if p.mode == Custom || s.own {
		if own != "" {
			return Action(own)
		}
		return Detect
	}
	return p.mode
}

// actionFor is what a custom rule does: its own action, else the mode's.
func (p *Policy) actionFor(own string) Action {
	if own != "" {
		return Action(own)
	}
	if p.mode == Off || p.mode == Custom {
		return Detect
	}
	return p.mode
}

func (p *Policy) addCustom(rules []ruleConf) error {
	if len(rules) > MaxRules {
		return fmt.Errorf("at most %d custom rules", MaxRules)
	}
	seen := map[string]bool{}
	for i, rc := range rules {
		at := fmt.Sprintf("rule %d", i+1)
		switch {
		case !namePattern.MatchString(rc.Name):
			return fmt.Errorf("%s: name must be 1 to %d characters of a-z, 0-9, _ or -", at, maxName)
		case seen[rc.Name]:
			return fmt.Errorf("%s: name %s is used twice", at, rc.Name)
		case rc.Pattern == "" || len(rc.Pattern) > MaxPattern:
			return fmt.Errorf("%s: pattern must be 1 to %d bytes", rc.Name, MaxPattern)
		case rc.Action != "" && !actions[Action(rc.Action)]:
			return fmt.Errorf("%s: action must be detect, redact, mask or block", rc.Name)
		}
		seen[rc.Name] = true
		if rc.Enabled != nil && !*rc.Enabled {
			continue
		}
		pattern := rc.Pattern
		switch rc.Kind {
		case "regex":
		case "keyword":
			pattern = "(?i)" + regexp.QuoteMeta(pattern)
		default:
			return fmt.Errorf("%s: kind must be regex or keyword", rc.Name)
		}
		re, err := regexp.Compile(pattern)
		if err != nil {
			return fmt.Errorf("%s: the pattern is not valid RE2", rc.Name)
		}
		if re.MatchString("") {
			return fmt.Errorf("%s: the pattern must not match empty text", rc.Name)
		}
		p.rules = append(p.rules, rule{
			id: rc.Name, label: "CUSTOM_" + strings.ToUpper(strings.ReplaceAll(rc.Name, "-", "_")),
			category: CategoryCustom, custom: true, action: p.actionFor(rc.Action), re: re,
		})
	}
	return nil
}

func cut(s string) string {
	if len(s) > 32 {
		return s[:32]
	}
	return s
}

// Active reports whether the policy looks at requests at all.
func (p *Policy) Active() bool { return p != nil && p.mode != Off && len(p.rules) > 0 }

// Enforcing reports whether any rule changes or refuses a request. A policy that
// only detects fails open; an enforcing one fails closed.
func (p *Policy) Enforcing() bool { return p.Active() && p.enforcing }

// Mode is the policy's global mode.
func (p *Policy) Mode() Action {
	if p == nil {
		return Off
	}
	return p.mode
}
