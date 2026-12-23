package oauth

import (
	"errors"
	"net/url"
	"strings"
	"unicode"
)

// ErrInput means pasted text holds no usable code.
var ErrInput = errors.New("oauth: the pasted text holds no authorization code")

// A code may carry the tokens themselves (Cline's does), so it can be as long as
// two JWTs.
const (
	MaxInput = 32 << 10
	maxCode  = 16 << 10
	// maxClientID bounds the client id a callback may carry.
	maxClientID = 256
)

// Input is what a browser brings back from the provider.
type Input struct {
	Code string
	// State is the state found in the input, or "" when it carried none.
	State string
	// Failed is set when the provider reported an error. Its text is dropped.
	Failed bool
	// ClientID is the client id the callback carried, for a provider that issues
	// one per sign-in. A dialect checks it; nothing else reads it.
	ClientID string
}

// ParseInput reads what a user pasted from the address bar, or what the
// callback page forwards: a full address with the code in the query or the
// fragment, a bare code, or `code#state`.
func ParseInput(raw string) (Input, error) {
	raw = strings.TrimSpace(raw)
	if raw == "" || len(raw) > MaxInput {
		return Input{}, ErrInput
	}
	if looksLikeURL(raw) {
		u, err := url.Parse(raw)
		if err != nil {
			return Input{}, ErrInput
		}
		in := fromValues(u.Query())
		if in.Code == "" && !in.Failed {
			if frag, err := url.ParseQuery(u.Fragment); err == nil {
				in = fromValues(frag)
			}
		}
		return check(in)
	}
	code, state, _ := strings.Cut(raw, "#")
	return check(Input{Code: code, State: state})
}

// fromValues reads a decoded query. Decoding turns the plus sign of a base64
// code into a space and no code holds a real space, so a space is put back as
// the plus sign. Pasted text that was never decoded keeps its spaces and is
// refused. A login whose callback carries the credential itself names the
// parameter `token`; it is read only when no `code` was sent.
func fromValues(v url.Values) Input {
	code := strings.ReplaceAll(v.Get("code"), " ", "+")
	if code == "" {
		code = strings.ReplaceAll(v.Get("token"), " ", "+")
	}
	return Input{Code: code, State: v.Get("state"), Failed: v.Get("error") != "", ClientID: v.Get("client_id")}
}

func check(in Input) (Input, error) {
	if in.Failed {
		in.Code = ""
		return in, nil
	}
	if in.Code == "" || len(in.Code) > maxCode || len(in.State) > maxCode || len(in.ClientID) > maxClientID || hasSpace(in.Code) || hasSpace(in.State) || hasSpace(in.ClientID) {
		return Input{}, ErrInput
	}
	return in, nil
}

// looksLikeURL reports text an address bar would hold: a scheme, then a host.
// A provider that answers a custom scheme (Kiro's `kiro://`) is pasted this way
// too, and its code sits in the same query.
func looksLikeURL(raw string) bool {
	i := strings.Index(raw, "://")
	return i > 0 && i <= 16 && !hasSpace(raw[:i])
}

func hasSpace(s string) bool {
	return strings.ContainsFunc(s, func(r rune) bool { return unicode.IsSpace(r) || unicode.IsControl(r) })
}
