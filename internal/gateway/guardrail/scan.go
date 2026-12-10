package guardrail

import (
	"errors"
	"slices"
	"strconv"
	"strings"

	"github.com/dimaskiddo/rllmx/internal/llm/translate"
	"github.com/dimaskiddo/rllmx/internal/platform/codec"
	"github.com/dimaskiddo/rllmx/internal/platform/text"
)

// What one request may cost to check.
const (
	maxField   = 2 << 20
	maxTotal   = 16 << 20
	maxReplace = 1024
)

var (
	// ErrLimit means the request is larger than the check is willing to read.
	ErrLimit = errors.New("guardrail: the request is over the scan limit")
	// ErrUnsafe means the request holds a match the check cannot rewrite or the
	// check itself failed, so an enforcing policy cannot vouch for it.
	ErrUnsafe = errors.New("guardrail: the request cannot be checked safely")
)

// Finding is one rule's hits in a request: the rule, what it did, how many
// times. It never carries the matched text.
type Finding struct {
	Rule     string
	Category string
	Action   Action
	Count    int
}

// Findings are what a check found, in the order the rules were first hit.
type Findings []Finding

// Blocking is the first finding whose action refuses the request.
func (f Findings) Blocking() (Finding, bool) {
	for _, x := range f {
		if x.Action == Block {
			return x, true
		}
	}
	return Finding{}, false
}

// Rewrites reports whether any finding changes the request.
func (f Findings) Rewrites() bool {
	for _, x := range f {
		if x.Action == Redact || x.Action == Mask {
			return true
		}
	}
	return false
}

// changes reports whether any finding would rewrite or refuse a request.
func (f Findings) changes() bool {
	for _, x := range f {
		if x.Action != Detect {
			return true
		}
	}
	return false
}

// Names lists the rules hit, for a log line: ids only.
func (f Findings) Names() string {
	var b strings.Builder
	for i, x := range f {
		if i > 0 {
			b.WriteByte(',')
		}
		b.WriteString(x.Rule + ":" + string(x.Action) + "×" + strconv.Itoa(x.Count))
	}
	return b.String()
}

type scanner struct {
	p       *Policy
	v       *Vault
	apply   bool
	total   int
	replace int
	found   Findings
}

// Scan reports what is in the request and changes nothing.
func Scan(req *translate.Request, p *Policy) (Findings, error) {
	return run(req, p, nil, false)
}

// Apply rewrites the request as the policy says and reports what it did. A mask
// rule stores each secret in v; a nil v turns a mask rule into a redaction.
func Apply(req *translate.Request, p *Policy, v *Vault) (Findings, error) {
	return run(req, p, v, true)
}

// Text checks one string, for the dashboard's dry run. It answers the text as the
// request path would send it: each match is handled by its rule's action.
func Text(s string, p *Policy) (string, Findings, error) {
	if !p.Active() {
		return s, nil, nil
	}
	sc := &scanner{p: p, v: NewVault(), apply: true}
	var out string
	err := sc.guard(func() error {
		var err error
		out, err = sc.text(s, false)
		return err
	})
	return out, sc.found, err
}

func run(req *translate.Request, p *Policy, v *Vault, apply bool) (Findings, error) {
	if !p.Active() || req == nil {
		return nil, nil
	}
	sc := &scanner{p: p, v: v, apply: apply}
	err := sc.guard(func() error { return sc.request(req) })
	return sc.found, err
}

// guard turns a panic in a pattern into ErrUnsafe, which an enforcing policy
// answers with a refusal.
func (s *scanner) guard(f func() error) (err error) {
	defer func() {
		if recover() != nil {
			err = ErrUnsafe
		}
	}()
	return f()
}

func (s *scanner) request(req *translate.Request) error {
	for i := range req.Messages {
		m := &req.Messages[i]
		for j := range m.Content {
			if m.Content[j].Type != translate.PartText {
				continue
			}
			out, err := s.text(m.Content[j].Text, false)
			if err != nil {
				return err
			}
			m.Content[j].Text = out
		}
		var err error
		// A signed block is checked by its provider against the exact text, so a
		// rewrite would make the next turn fail.
		if m.ReasoningSignature == "" {
			if m.Reasoning, err = s.text(m.Reasoning, false); err != nil {
				return err
			}
		}
		if m.MidSystem, err = s.text(m.MidSystem, false); err != nil {
			return err
		}
		for j := range m.ToolCalls {
			if m.ToolCalls[j].Arguments, err = s.text(m.ToolCalls[j].Arguments, true); err != nil {
				return err
			}
		}
		if err := s.extra(m.Extra); err != nil {
			return err
		}
	}
	user, err := s.text(req.Params.User, false)
	if err != nil {
		return err
	}
	req.Params.User = user
	return s.extra(req.Extra)
}

// extra looks at the fields the hub does not model. They go out as they came, so
// a match there cannot be rewritten: an enforcing policy refuses the request.
func (s *scanner) extra(m map[string]codec.RawMessage) error {
	for _, raw := range m {
		probe := &scanner{p: s.p, total: s.total}
		if _, err := probe.text(string(raw), true); err != nil {
			return err
		}
		s.total = probe.total
		for _, f := range probe.found {
			s.add(rule{id: f.Rule, category: f.Category, action: f.Action}, f.Count)
		}
		if s.apply && probe.found.changes() {
			return ErrUnsafe
		}
	}
	return nil
}

type hit struct {
	start, end int
	rule       int
}

// text checks one string and returns it, rewritten when the scanner applies. js
// marks text that sits inside a JSON string, whose secrets are stored in their
// plain form.
func (s *scanner) text(in string, js bool) (string, error) {
	if in == "" {
		return in, nil
	}
	// A detect-only policy reads what fits and sends the rest on untouched: it
	// must never shorten what it was only asked to look at.
	view := in
	if len(in) > maxField || s.total+len(in) > maxTotal {
		if s.p.Enforcing() {
			return in, ErrLimit
		}
		view = text.CutBytes(in, min(maxField, max(0, maxTotal-s.total)))
	}
	s.total += len(view)
	hits := s.hits(view, js)
	if len(hits) == 0 {
		return in, nil
	}
	var b strings.Builder
	last := 0
	for _, h := range hits {
		r := s.p.rules[h.rule]
		if r.action != Detect {
			if s.replace++; s.replace > maxReplace {
				return in, ErrLimit
			}
		}
		s.add(r, 1)
		if !s.apply {
			continue
		}
		b.WriteString(in[last:h.start])
		b.WriteString(s.render(r, in[h.start:h.end], js))
		last = h.end
	}
	if !s.apply {
		return in, nil
	}
	b.WriteString(in[last:])
	return b.String(), nil
}

func (s *scanner) render(r rule, span string, js bool) string {
	switch r.action {
	case Mask:
		if s.v == nil {
			return "[REDACTED:" + r.label + "]"
		}
		if js {
			span = unjson(span)
		}
		return s.v.Token(span)
	case Redact:
		return "[REDACTED:" + r.label + "]"
	}
	return span
}

// unjson reads text taken from inside a JSON string back to its plain form.
func unjson(span string) string {
	if !strings.Contains(span, `\`) {
		return span
	}
	var out string
	if codec.Unmarshal([]byte(`"`+span+`"`), &out) != nil {
		return span
	}
	return out
}

// hits is every non-overlapping match in the text, leftmost first, the longer
// one winning a shared start and the earlier rule a tie.
func (s *scanner) hits(in string, js bool) []hit {
	var cand []hit
	var lower string
	haveLower, digits, haveDigits := false, false, false
	scan := in
	if js {
		scan = blankEscapes(in)
	}
	for i := range s.p.rules {
		r := &s.p.rules[i]
		if len(r.need) > 0 {
			if !haveLower {
				lower, haveLower = strings.ToLower(in), true
			}
			if !containsAny(lower, r.need) {
				continue
			}
		}
		if r.digits {
			if !haveDigits {
				digits, haveDigits = strings.ContainsAny(in, "0123456789"), true
			}
			if !digits {
				continue
			}
		}
		cand = s.matches(cand, scan, in, i, r)
		if len(cand) > 4*maxReplace {
			break
		}
	}
	if len(cand) == 0 {
		return nil
	}
	slices.SortFunc(cand, func(a, b hit) int {
		switch {
		case a.start != b.start:
			return a.start - b.start
		case a.end != b.end:
			return b.end - a.end
		}
		return a.rule - b.rule
	})
	out := cand[:0]
	end := 0
	for _, h := range cand {
		if h.start < end {
			continue
		}
		out = append(out, h)
		end = h.end
	}
	return out
}

// matches runs the rule on scan, which has the length of in: a check reads the
// span of in itself. At most one past the cap is taken, because a rule that
// runs over it refuses the request anyway.
func (s *scanner) matches(dst []hit, scan, in string, idx int, r *rule) []hit {
	if r.group == 0 {
		for _, loc := range r.re.FindAllStringIndex(scan, 4*maxReplace+1) {
			if r.check == nil || r.check(in[loc[0]:loc[1]]) {
				dst = append(dst, hit{loc[0], loc[1], idx})
			}
		}
		return dst
	}
	for _, loc := range r.re.FindAllStringSubmatchIndex(scan, 4*maxReplace+1) {
		a, b := loc[2*r.group], loc[2*r.group+1]
		if a < 0 || (r.check != nil && !r.check(in[a:b])) {
			continue
		}
		dst = append(dst, hit{a, b, idx})
	}
	return dst
}

// blankEscapes puts spaces over each JSON escape, so a word boundary that the
// escape hides (the n of a \n sits against the text after it) is seen again. The
// length is kept, which keeps every offset.
func blankEscapes(in string) string {
	b := []byte(in)
	for i := 0; i < len(b); i++ {
		if b[i] != '\\' {
			continue
		}
		n := 1
		switch {
		case i+1 < len(b) && b[i+1] == 'u':
			n = min(6, len(b)-i)
		case i+1 < len(b) && b[i+1] < 0x80:
			n = 2
		}
		for j := 0; j < n; j++ {
			b[i+j] = ' '
		}
		i += n - 1
	}
	return string(b)
}

func containsAny(s string, subs []string) bool {
	for _, x := range subs {
		if strings.Contains(s, x) {
			return true
		}
	}
	return false
}

func (s *scanner) add(r rule, n int) {
	for i := range s.found {
		if s.found[i].Rule == r.id && s.found[i].Action == r.action {
			s.found[i].Count += n
			return
		}
	}
	s.found = append(s.found, Finding{Rule: r.id, Category: r.category, Action: r.action, Count: n})
}
