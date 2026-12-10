package guardrail

import (
	"math"
	"net/netip"
	"regexp"
	"strconv"
	"strings"

	"github.com/dimaskiddo/rllmx/internal/platform/redactor"
)

// spec is a built-in detector before an action is chosen for it.
type spec struct {
	id       string
	category string
	re       *regexp.Regexp
	group    int
	need     []string
	digits   bool
	// off marks a detector that is enabled only when the admin turns it on,
	// because its matches are too common in ordinary text.
	off bool
	// own marks a detector that keeps its own action under a fixed mode, because
	// rewriting or refusing it breaks too much ordinary text.
	own   bool
	check func(string) bool
}

func (s spec) compile(a Action) rule {
	return rule{
		id: s.id, label: strings.ToUpper(s.id), category: s.category, action: a,
		re: s.re, group: s.group, need: s.need, digits: s.digits, check: s.check,
	}
}

// builtins are tried in this order, which settles a tie between two detectors
// that match the same span. The secret table is the logger's own.
var builtins = buildBuiltins()

func buildBuiltins() []spec {
	var out []spec
	for _, p := range redactor.Secrets {
		s := spec{id: p.ID, category: CategorySecret, re: p.Re}
		switch p.ID {
		case "private_key":
			s.need = []string{"private key"}
		case "jwt":
			s.need = []string{"eyj"}
		case "gcp_api_key":
			s.need = []string{"aiza"}
		}
		out = append(out, s)
	}
	out = append(out,
		spec{id: "aws_secret_key", category: CategorySecret, group: 1, need: []string{"aws"},
			re: regexp.MustCompile(`(?i)aws[_-]?secret[_-]?(?:access[_-]?)?key["']?\s*[:=]\s*["']?([A-Za-z0-9/+=]{40})\b`)},
		spec{id: "azure_storage_key", category: CategorySecret, group: 1, need: []string{"accountkey"},
			re: regexp.MustCompile(`(?i)\bAccountKey=([A-Za-z0-9+/]{40,}={0,2})`)},
		spec{id: "url_credentials", category: CategorySecret, group: 1, need: []string{"://"},
			re: regexp.MustCompile(`\b[A-Za-z][A-Za-z0-9+.-]*://([^\s/:@"\\]+:[^\s/@"\\]+)@`)},
		spec{id: "auth_header", category: CategorySecret, group: 1, need: []string{"bearer", "basic"}, digits: true,
			re: regexp.MustCompile(`(?i)\b(?:bearer|basic)\s+([A-Za-z0-9._~+/=-]{16,})`), check: hasDigit},
		spec{id: "secret_assignment", category: CategorySecret, group: 1, need: []string{"pass", "pwd", "secret", "token", "key", "auth", "credential"},
			re:    regexp.MustCompile(`(?i)\b[\w.-]*(?:password|passwd|pwd|secret|token|api[_-]?key|access[_-]?key|private[_-]?key|credential|auth)[\w.-]*["']?\s*[:=]\s*["']?([^\s"'<>,;\\]{16,})`),
			check: looksLikeSecret},
	)
	return append(out, piiSpecs()...)
}

func piiSpecs() []spec {
	return []spec{
		{id: "email", category: CategoryPII, need: []string{"@"},
			re: regexp.MustCompile(`[A-Za-z0-9._%+-]{1,64}@[A-Za-z0-9-]{1,63}(?:\.[A-Za-z0-9-]{1,63})*\.[A-Za-z]{2,24}`)},
		{id: "id_nik", category: CategoryPII, digits: true,
			re: regexp.MustCompile(`\b\d{16}\b`), check: validNIK},
		{id: "payment_card", category: CategoryPII, digits: true,
			re: regexp.MustCompile(`\b(?:\d[ -]?){12,18}\d\b`), check: validCard},
		{id: "iban", category: CategoryPII, digits: true,
			re: regexp.MustCompile(`\b[A-Z]{2}\d{2}(?: ?[A-Z0-9]{4}){2,7}(?: ?[A-Z0-9]{1,3})?\b`), check: validIBAN},
		{id: "id_npwp", category: CategoryPII, digits: true,
			re: regexp.MustCompile(`\b\d{2}\.\d{3}\.\d{3}\.\d-\d{3}\.\d{3}\b`)},
		{id: "us_ssn", category: CategoryPII, digits: true,
			re: regexp.MustCompile(`\b\d{3}-\d{2}-\d{4}\b`), check: validSSN},
		{id: "uk_nino", category: CategoryPII, digits: true,
			re: regexp.MustCompile(`\b[A-CEGHJ-PR-TW-Z][A-CEGHJ-NPR-TW-Z] ?\d{2} ?\d{2} ?\d{2} ?[A-D]\b`), check: validNINO},
		{id: "phone", category: CategoryPII, digits: true,
			re:    regexp.MustCompile(`\+\d[\d\s().-]{6,18}\d|\(\d{3}\)\s?\d{3}[\s.-]\d{4}|\b\d{3}[\s.-]\d{3}[\s.-]\d{4}\b|\b0\d{1,3}[\s.-]?\d{3,4}[\s.-]?\d{3,5}\b`),
			check: validPhone},
		{id: "ipv4", category: CategoryPII, digits: true, off: true, own: true,
			re:    regexp.MustCompile(`\b(?:(?:25[0-5]|2[0-4]\d|1?\d?\d)\.){3}(?:25[0-5]|2[0-4]\d|1?\d?\d)\b`),
			check: validIP},
		{id: "ipv6", category: CategoryPII, off: true, own: true, need: []string{":"},
			re:    regexp.MustCompile(`(?i)\b(?:[0-9a-f]{1,4}:){1,6}(?::[0-9a-f]{1,4}){1,6}\b|\b(?:[0-9a-f]{1,4}:){7}[0-9a-f]{1,4}\b`),
			check: validIP},
	}
}

// DetectorIDs lists the built-in detector ids in order, with the ones that are
// off until an admin enables them marked.
func DetectorIDs() []DetectorInfo {
	out := make([]DetectorInfo, len(builtins))
	for i, s := range builtins {
		out[i] = DetectorInfo{ID: s.id, Category: s.category, DefaultOn: !s.off, OwnAction: s.own}
	}
	return out
}

// DetectorInfo describes one built-in detector for the dashboard.
type DetectorInfo struct {
	ID        string
	Category  string
	DefaultOn bool
	// OwnAction is true when the detector keeps its own action under a fixed mode.
	OwnAction bool
}

func hasDigit(s string) bool { return strings.ContainsAny(s, "0123456789") }

func digitsOf(s string) string {
	b := make([]byte, 0, len(s))
	for i := 0; i < len(s); i++ {
		if s[i] >= '0' && s[i] <= '9' {
			b = append(b, s[i])
		}
	}
	return string(b)
}

// luhn is the card checksum: every second digit from the right doubled.
func luhn(d string) bool {
	sum, double := 0, false
	for i := len(d) - 1; i >= 0; i-- {
		n := int(d[i] - '0')
		if double {
			if n *= 2; n > 9 {
				n -= 9
			}
		}
		sum += n
		double = !double
	}
	return sum%10 == 0
}

func validCard(span string) bool {
	d := digitsOf(span)
	if len(d) < 13 || len(d) > 19 || d[0] < '2' || d[0] > '6' {
		return false
	}
	// One repeated digit passes the checksum for some lengths and is never a card.
	if strings.Count(d, d[:1]) == len(d) {
		return false
	}
	return luhn(d)
}

func validIBAN(span string) bool {
	s := strings.ReplaceAll(span, " ", "")
	if len(s) < 15 || len(s) > 34 {
		return false
	}
	s = s[4:] + s[:4]
	rem := 0
	for i := 0; i < len(s); i++ {
		c := s[i]
		switch {
		case c >= '0' && c <= '9':
			rem = (rem*10 + int(c-'0')) % 97
		case c >= 'A' && c <= 'Z':
			rem = (rem*100 + int(c-'A') + 10) % 97
		default:
			return false
		}
	}
	return rem == 1
}

// The provinces of Indonesia's civil registry, by the first two digits.
const nikProvinceList = "11 12 13 14 15 16 17 18 19 21 31 32 33 34 35 36 51 52 53 61 62 63 64 65 71 72 73 74 75 76 81 82 91 92 93 94 95 96"

func validNIK(span string) bool {
	if !strings.Contains(" "+nikProvinceList+" ", " "+span[:2]+" ") {
		return false
	}
	day, _ := strconv.Atoi(span[6:8])
	month, _ := strconv.Atoi(span[8:10])
	// A woman's day of birth is written with 40 added.
	if day > 40 {
		day -= 40
	}
	return day >= 1 && day <= 31 && month >= 1 && month <= 12
}

func validSSN(span string) bool {
	area, _ := strconv.Atoi(span[:3])
	return area != 0 && area != 666 && area < 900 && span[4:6] != "00" && span[7:] != "0000"
}

func validNINO(span string) bool {
	switch strings.ReplaceAll(span, " ", "")[:2] {
	case "BG", "GB", "NK", "KN", "TN", "NT", "ZZ":
		return false
	}
	return true
}

func validPhone(span string) bool {
	n := len(digitsOf(span))
	if strings.HasPrefix(span, "+") {
		return n >= 8 && n <= 15
	}
	return n >= 9 && n <= 13
}

func validIP(span string) bool {
	_, err := netip.ParseAddr(span)
	return err == nil
}

// looksLikeSecret keeps an assignment whose value reads as random: long, mixed
// in kind, and high in entropy. It lets a word such as a mode name, a path or a
// template reference pass.
func looksLikeSecret(value string) bool {
	if strings.ContainsAny(value[:1], "${%") {
		return false
	}
	var lower, upper, digit bool
	for i := 0; i < len(value); i++ {
		switch c := value[i]; {
		case c >= 'a' && c <= 'z':
			lower = true
		case c >= 'A' && c <= 'Z':
			upper = true
		case c >= '0' && c <= '9':
			digit = true
		}
	}
	kinds := 0
	for _, k := range []bool{lower, upper, digit} {
		if k {
			kinds++
		}
	}
	return kinds >= 2 && entropy(value) >= 3.5
}

// entropy is the Shannon entropy of the bytes, in bits per byte.
func entropy(s string) float64 {
	var counts [256]int
	for i := 0; i < len(s); i++ {
		counts[s[i]]++
	}
	var h float64
	n := float64(len(s))
	for _, c := range counts {
		if c == 0 {
			continue
		}
		p := float64(c) / n
		h -= p * math.Log2(p)
	}
	return h
}
