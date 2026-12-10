package guardrail

import (
	"strconv"
	"strings"
	"sync"

	"github.com/dimaskiddo/rllmx/internal/llm/translate"
	"github.com/dimaskiddo/rllmx/internal/platform/codec"
)

const (
	tokenOpen   = "<<RLLMX_"
	tokenPrefix = tokenOpen + "SECRET_"
	tokenClose  = ">>"
	// maxToken is the longest placeholder a vault can hand out: the prefix, the
	// replacement cap in digits and the closing marks.
	maxToken = len(tokenPrefix) + 4 + len(tokenClose)
)

// Vault holds the secrets one request masked, so the answer can name them
// again. It lives and dies with the request: it is never logged, stored or
// pooled, and Drop empties it. Go cannot overwrite a string, so Drop only
// releases the references.
type Vault struct {
	mu   sync.Mutex
	tok  map[string]string
	orig map[string]string
}

// NewVault returns an empty vault.
func NewVault() *Vault {
	return &Vault{tok: map[string]string{}, orig: map[string]string{}}
}

// Token returns the placeholder for a value, the same one every time.
func (v *Vault) Token(value string) string {
	v.mu.Lock()
	defer v.mu.Unlock()
	if t, ok := v.tok[value]; ok {
		return t
	}
	t := tokenPrefix + strconv.Itoa(len(v.tok)+1) + tokenClose
	v.tok[value] = t
	v.orig[t] = value
	return t
}

// Len is the number of secrets held.
func (v *Vault) Len() int {
	if v == nil {
		return 0
	}
	v.mu.Lock()
	defer v.mu.Unlock()
	return len(v.tok)
}

// Drop forgets every secret.
func (v *Vault) Drop() {
	if v == nil {
		return
	}
	v.mu.Lock()
	clear(v.tok)
	clear(v.orig)
	v.mu.Unlock()
}

// Prefix is what every placeholder starts with.
func (v *Vault) Prefix() string { return tokenOpen }

// MaxToken is the longest a placeholder can be.
func (v *Vault) MaxToken() int { return maxToken }

// Replace puts the secrets back into text.
func (v *Vault) Replace(s string) string { return v.replace(s, false) }

// ReplaceArgs is Replace for text inside a JSON string, such as a tool call's
// arguments, so a restored value keeps the document valid.
func (v *Vault) ReplaceArgs(s string) string { return v.replace(s, true) }

func (v *Vault) replace(s string, escape bool) string {
	if v == nil || !strings.Contains(s, tokenOpen) {
		return s
	}
	v.mu.Lock()
	defer v.mu.Unlock()
	if len(v.orig) == 0 {
		return s
	}
	var b strings.Builder
	b.Grow(len(s))
	for {
		i := strings.Index(s, tokenOpen)
		if i < 0 {
			break
		}
		b.WriteString(s[:i])
		s = s[i:]
		// Only a token's own length is searched: a longer one is no token, and an
		// answer full of unclosed openers would otherwise cost a scan of the rest
		// of the text for each.
		end := strings.Index(s[:min(len(s), maxToken)], tokenClose)
		if end < 0 || end+len(tokenClose) > maxToken {
			b.WriteString(tokenOpen)
			s = s[len(tokenOpen):]
			continue
		}
		t := s[:end+len(tokenClose)]
		orig, ok := v.orig[t]
		if !ok {
			b.WriteString(tokenOpen)
			s = s[len(tokenOpen):]
			continue
		}
		if escape {
			orig = jsonInner(orig)
		}
		b.WriteString(orig)
		s = s[len(t):]
	}
	b.WriteString(s)
	return b.String()
}

// jsonInner is a string as it reads between the quotes of a JSON string.
func jsonInner(s string) string {
	q, err := codec.Marshal(s)
	if err != nil || len(q) < 2 {
		return s
	}
	return string(q[1 : len(q)-1])
}

// RestoreResponse puts the secrets back into a finished answer.
func (v *Vault) RestoreResponse(ans *translate.Response) {
	if v.Len() == 0 || ans == nil {
		return
	}
	m := &ans.Message
	for i := range m.Content {
		if m.Content[i].Type == translate.PartText {
			m.Content[i].Text = v.Replace(m.Content[i].Text)
		}
	}
	m.Reasoning = v.Replace(m.Reasoning)
	for i := range m.ToolCalls {
		m.ToolCalls[i].Arguments = v.ReplaceArgs(m.ToolCalls[i].Arguments)
	}
}
