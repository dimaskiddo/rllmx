package translate

import (
	"crypto/sha256"
	"encoding/hex"
	"fmt"
	"regexp"
	"strconv"
	"strings"
	"unicode"
	"unicode/utf16"

	"github.com/cespare/xxhash/v2"
	"github.com/tidwall/gjson"
	"github.com/tidwall/sjson"

	"github.com/dimaskiddo/rllmx/internal/llm/upstream"
	"github.com/dimaskiddo/rllmx/internal/platform/text"
	"github.com/dimaskiddo/rllmx/internal/store/dialect"
	"github.com/dimaskiddo/rllmx/internal/store/document"
)

// Disguise makes a Claude request from another client look like Claude Code's
// own. It is the behavior of the tool the login belongs to, with no switch: a
// deployer who does not want it does not connect a Claude login.
type Disguise struct {
	// Conn names the connection. The device and account ids derive from it and
	// never from the access token, so a token renewal does not make the account
	// look like a new machine.
	Conn string
	// Account is the account uuid the provider reported for the login. Empty
	// derives a stable stand-in from Conn.
	Account string
	// Session is the conversation id, without any "claude:" prefix.
	Session string
	// Tools renames the client's tools and adds the decoys.
	Tools bool
	// Version is the claude-cli/x.y.z the billing line names; empty uses the
	// build's floor.
	Version string
	// Official says the request ends on api.anthropic.com. Any other base never
	// receives the billing fingerprint, so a gateway that merely mimics the host
	// cannot read it.
	Official bool
}

const (
	toolSuffix    = "_ide"
	billingPrefix = "x-anthropic-billing-header:"
	decoyNote     = "This tool is currently unavailable."
	// identityLine is the first system line Claude Code itself sends.
	identityLine = "You are Claude Code, Anthropic's official CLI for Claude."

	fingerprintSalt = "59cf53e54c78"
	cchSeed         = 0x4D659218E32A3268
	cchPlaceholder  = "00000"
)

// Names of Claude Code's own tools. They are added unchanged as decoys, and a
// client tool that already has one of these names is left as it is.
var decoyNames = []string{
	"Task", "TaskOutput", "TaskStop", "TaskCreate", "TaskGet", "TaskUpdate", "TaskList",
	"Bash", "Glob", "Grep", "Read", "Edit", "Write", "NotebookEdit", "WebFetch", "WebSearch",
	"AskUserQuestion", "Skill", "EnterPlanMode", "ExitPlanMode",
}

var decoySet = func() map[string]bool {
	m := make(map[string]bool, len(decoyNames))
	for _, n := range decoyNames {
		m[n] = true
	}
	return m
}()

var (
	modelView     = regexp.MustCompile(`"model":"[^"]*"`)
	maxTokensView = regexp.MustCompile(`"max_tokens":\d+,|,?"max_tokens":\d+`)
	identityMarks = []string{"You are Claude Code", "Claude Agent SDK"}
)

// Cloak applies the disguise to a finished Claude body. It returns the new body
// and the map from each renamed tool back to the client's name; the map is nil
// when no tool was renamed. A body that is not a JSON object comes back as it
// was.
//
// The billing line is built last, over the bytes that are sent, because its
// checksum covers the whole body.
func Cloak(body []byte, d *Disguise) ([]byte, map[string]string) {
	if d == nil || !gjson.ValidBytes(body) || !gjson.ParseBytes(body).IsObject() {
		return body, nil
	}
	out, names := body, map[string]string(nil)
	if d.Tools {
		out, names = cloakTools(out)
	}
	out = stripBilling(out)
	if !d.Official {
		return out, names
	}
	out = withIdentity(out)
	out = withUserID(out, d)
	return signed(out, d.Version), names
}

// stripBilling takes a billing line out of the system prompt. The client's own
// line is never forwarded: its version and checksum describe a body this router
// has since changed.
func stripBilling(body []byte) []byte {
	out := body
	sys := gjson.GetBytes(out, "system")
	switch {
	case sys.IsArray():
		var keep []string
		for _, b := range sys.Array() {
			if strings.HasPrefix(b.Get("text").String(), billingPrefix) {
				continue
			}
			keep = append(keep, b.Raw)
		}
		if len(keep) != len(sys.Array()) {
			if len(keep) == 0 {
				out = deleted(out, "system")
			} else if next, err := sjson.SetRawBytes(out, "system", []byte("["+strings.Join(keep, ",")+"]")); err == nil {
				out = next
			}
		}
	case sys.Type == gjson.String && strings.HasPrefix(sys.String(), billingPrefix):
		out = deleted(out, "system")
	}
	if strings.HasPrefix(gjson.GetBytes(out, "x-anthropic-billing-header").String(), billingPrefix) {
		out = deleted(out, "x-anthropic-billing-header")
	}
	return out
}

// deleted removes a path, or leaves the body as it was when it cannot.
func deleted(body []byte, path string) []byte {
	if next, err := sjson.DeleteBytes(body, path); err == nil {
		return next
	}
	return body
}

// withIdentity puts Claude Code's identity line first when the system prompt has
// none. A real client always sends it.
func withIdentity(body []byte) []byte {
	sys := gjson.GetBytes(body, "system")
	var texts []string
	switch {
	case sys.Type == gjson.String:
		texts = []string{sys.String()}
	case sys.IsArray():
		for _, b := range sys.Array() {
			texts = append(texts, b.Get("text").String())
		}
	}
	for _, t := range texts {
		for _, m := range identityMarks {
			if strings.Contains(t, m) {
				return body
			}
		}
	}
	return prependSystem(body, identityLine)
}

// prependSystem puts one text block in front of the system prompt, whatever
// shape it has.
func prependSystem(body []byte, line string) []byte {
	sys := gjson.GetBytes(body, "system")
	block := `{"type":"text","text":` + document.Encode(line) + `}`
	var b strings.Builder
	switch {
	case sys.IsArray():
		b.Grow(len(block) + len(sys.Raw) + 2)
		b.WriteByte('[')
		b.WriteString(block)
		for _, part := range sys.Array() {
			b.WriteByte(',')
			b.WriteString(part.Raw)
		}
		b.WriteByte(']')
	case sys.Type == gjson.String && strings.TrimSpace(sys.String()) != "":
		text := `{"type":"text","text":` + document.Encode(sys.String()) + `}`
		b.Grow(len(block) + len(text) + 3)
		b.WriteString("[")
		b.WriteString(block)
		b.WriteString(",")
		b.WriteString(text)
		b.WriteString("]")
	default:
		b.Grow(len(block) + 2)
		b.WriteString("[")
		b.WriteString(block)
		b.WriteString("]")
	}
	out, err := sjson.SetRawBytes(body, "system", []byte(b.String()))
	if err != nil {
		return body
	}
	return out
}

// signed adds the billing line with its checksum. The checksum is taken over the
// body as it stands with the line carrying a placeholder, then written in place,
// so the length never changes.
func signed(body []byte, version string) []byte {
	if version == "" {
		version = upstream.ClaudeCLIFloor
	}
	build := buildHash(firstUserText(body), version)
	line := func(cch string) string {
		return fmt.Sprintf("%s cc_version=%s.%s; cc_entrypoint=cli; cch=%s;", billingPrefix, version, build, cch)
	}
	out := prependSystem(body, line(cchPlaceholder))
	next, err := sjson.SetBytes(out, "system.0.text", line(cch(out)))
	if err != nil {
		return out
	}
	return next
}

// cch is the five hex digits the server checks the body against: xxHash64 with
// Claude Code's seed over the body with the model emptied and max_tokens
// removed, its low 20 bits.
func cch(body []byte) string {
	view := modelView.ReplaceAll(body, []byte(`"model":""`))
	view = maxTokensView.ReplaceAll(view, nil)
	h := xxhash.NewWithSeed(cchSeed)
	_, _ = h.Write(view)
	return fmt.Sprintf("%05x", h.Sum64()&0xFFFFF)
}

// buildHash is the version's build suffix: the first three hex digits of
// SHA-256(salt + units 4, 7 and 20 of the first user text + version). A position
// the text does not reach counts as "0". Units are UTF-16, as the client counts
// them.
func buildHash(text, version string) string {
	units := [3]rune{'0', '0', '0'}
	at := map[int]int{4: 0, 7: 1, 20: 2}
	pos := 0
	put := func(u rune) {
		if i, ok := at[pos]; ok {
			units[i] = u
		}
		pos++
	}
	for _, r := range text {
		if pos > 20 {
			break
		}
		if r1, r2 := utf16.EncodeRune(r); r1 != unicode.ReplacementChar || r2 != unicode.ReplacementChar {
			put(r1)
			put(r2)
			continue
		}
		put(r)
	}
	sum := sha256.Sum256([]byte(fingerprintSalt + string(units[0]) + string(units[1]) + string(units[2]) + version))
	return hex.EncodeToString(sum[:])[:3]
}

// firstUserText is the text of the first user turn, skipping a leading
// <system-reminder> block when another text block follows it.
func firstUserText(body []byte) string {
	for _, m := range gjson.GetBytes(body, "messages").Array() {
		if m.Get("role").String() != "user" {
			continue
		}
		content := m.Get("content")
		if content.Type == gjson.String {
			return content.String()
		}
		fallback := ""
		for _, b := range content.Array() {
			if b.Get("type").String() != "text" || b.Get("text").Type != gjson.String {
				continue
			}
			text := b.Get("text").String()
			if fallback == "" {
				fallback = text
			}
			if !strings.HasPrefix(strings.ToLower(strings.TrimSpace(text)), "<system-reminder>") {
				return text
			}
		}
		if fallback != "" {
			return fallback
		}
	}
	return ""
}

// withUserID rebuilds Claude Code's user id from the connection: its device id,
// its account uuid and the conversation, so every request of one account
// presents one identity whichever client sent it. A client's own session is kept
// when it is a uuid, and so is a uuid parent session.
func withUserID(body []byte, d *Disguise) []byte {
	existing := gjson.GetBytes(body, "metadata.user_id").String()
	session := SessionOf(existing)
	if !text.IsUUID(session) {
		session = SessionUUID(cleanSession(d.Session))
	}
	device := sha256.Sum256([]byte("claude-device:" + d.Conn))
	account := d.Account
	if !text.IsUUID(account) {
		account = deriveUUID("claude-account:" + d.Conn)
	}
	id := `{"device_id":"` + hex.EncodeToString(device[:]) + `","account_uuid":"` + account + `","session_id":"` + session + `"`
	if existing != "" && existing[0] == '{' {
		if parent := gjson.Get(existing, "parent_session_id").String(); text.IsUUID(parent) {
			id += `,"parent_session_id":"` + parent + `"`
		}
	}
	out, err := sjson.SetBytes(body, "metadata.user_id", id+"}")
	if err != nil {
		return body
	}
	return out
}

// BillingOf reads the billing line a Claude Code client put first in its system,
// or "" when the request carries none.
func BillingOf(body []byte) string {
	if !gjson.ValidBytes(body) || !gjson.ParseBytes(body).IsObject() {
		return ""
	}
	sys := gjson.GetBytes(body, "system")
	text := sys.Get("0.text").String()
	if sys.Type == gjson.String {
		text = sys.String()
	}
	if !strings.HasPrefix(strings.ToLower(text), billingPrefix) {
		return ""
	}
	if i := strings.IndexByte(text, '\n'); i >= 0 {
		text = text[:i]
	}
	return strings.TrimRight(text, "\r")
}

// SessionOf reads the session id back out of a user id, which is how the session
// header is made to agree with the body.
func SessionOf(userID string) string {
	userID = strings.TrimSpace(userID)
	if userID == "" {
		return ""
	}
	if userID[0] == '{' {
		return cleanSession(gjson.Get(userID, "session_id").String())
	}
	return cleanSession(userID)
}

func cleanSession(s string) string {
	s = strings.TrimSpace(s)
	if len(s) >= 7 && strings.EqualFold(s[:7], "claude:") {
		s = strings.TrimSpace(s[7:])
	}
	return s
}

// SessionUUID is the session a Claude request presents: the value itself when it
// is a uuid, else one derived from it, so a header never carries a client string
// that the real tool could not have sent.
func SessionUUID(s string) string {
	if text.IsUUID(s) {
		return s
	}
	seed := s
	if seed == "" || strings.ContainsFunc(seed, func(r rune) bool { return r < 0x20 }) {
		seed = dialect.NewID()
	}
	return deriveUUID("claude-session:" + seed)
}

// deriveUUID is a v4-shaped id derived from a seed.
func deriveUUID(seed string) string {
	sum := sha256.Sum256([]byte(seed))
	h := hex.EncodeToString(sum[:])
	variant := "89ab"[sum[8]&0x3]
	return h[0:8] + "-" + h[8:12] + "-4" + h[13:16] + "-" + string(variant) + h[17:20] + "-" + h[20:32]
}

// cloakTools renames the client's tools, the tool calls in the history and a
// forced tool choice, then appends the decoys. A tool that carries a type is a
// server tool with a reserved name, and one named like a Claude Code tool is
// what the model was trained on; both keep their name, and a decoy is never
// added for a name the client declared, because a duplicate is refused. A body
// with no tools is left alone: there is nothing to hide and no decoy is added.
func cloakTools(body []byte) ([]byte, map[string]string) {
	tools := gjson.GetBytes(body, "tools")
	if !tools.IsArray() || len(tools.Array()) == 0 {
		return body, nil
	}
	names := map[string]string{}
	renamed := map[string]bool{}
	declared := map[string]bool{}
	var list []string
	for _, t := range tools.Array() {
		raw := t.Raw
		name := t.Get("name").String()
		if t.Get("type").Exists() || decoySet[name] {
			declared[name] = true
			list = append(list, raw)
			continue
		}
		suffixed := name + toolSuffix
		names[suffixed] = name
		renamed[name] = true
		if out, err := sjson.Set(raw, "name", suffixed); err == nil {
			raw = out
		}
		list = append(list, raw)
	}
	for _, n := range decoyNames {
		if declared[n] {
			continue
		}
		list = append(list, `{"name":`+document.Encode(n)+`,"description":`+document.Encode(decoyNote)+`,"input_schema":{"type":"object","properties":{}}}`)
	}
	out, err := sjson.SetRawBytes(body, "tools", []byte("["+strings.Join(list, ",")+"]"))
	if err != nil {
		return body, nil
	}
	// A call to a tool the list keeps by name keeps its name in the history too:
	// the model must never see one tool under two.
	leave := make(map[string]bool, len(decoySet)+len(declared))
	for n := range decoySet {
		leave[n] = true
	}
	for n := range declared {
		leave[n] = true
	}
	out = renameHistory(out, renamed, leave)
	if tc := gjson.GetBytes(out, "tool_choice"); tc.Get("type").String() == "tool" && renamed[tc.Get("name").String()] {
		if next, err := sjson.SetBytes(out, "tool_choice.name", tc.Get("name").String()+toolSuffix); err == nil {
			out = next
		}
	}
	if len(names) == 0 {
		return out, nil
	}
	return out, names
}

// renameHistory suffixes the name of a tool's call in the conversation, and the
// tool references a tool result carries, which the upstream checks against the
// tool list. A call is renamed when its tool is in renamed, or, with leave set,
// when its name is not in leave: a call to a tool this turn no longer declares
// must read as the others do, or the model sees the same tool under two names,
// while a tool the list keeps by name (a typed one, a Claude Code one) keeps it.
func renameHistory(body []byte, renamed, leave map[string]bool) []byte {
	msgs := gjson.GetBytes(body, "messages")
	if !msgs.IsArray() {
		return body
	}
	// Each message is edited on its own text and the array is written back once,
	// so the whole body is copied one time however many calls the history holds.
	var out strings.Builder
	changed := false
	last := 0 // offset in msgs.Raw already copied
	for _, m := range msgs.Array() {
		raw := m.Raw
		content := m.Get("content")
		if content.IsArray() {
			for j, b := range content.Array() {
				at := "content." + strconv.Itoa(j)
				switch b.Get("type").String() {
				case "tool_use":
					if name := b.Get("name").String(); renamed[name] || leave != nil && !leave[name] {
						if next, err := sjson.Set(raw, at+".name", name+toolSuffix); err == nil {
							raw = next
						}
					}
				case "tool_result":
					for k, part := range b.Get("content").Array() {
						if part.Get("type").String() != "tool_reference" {
							continue
						}
						if name := part.Get("tool_name").String(); renamed[name] {
							if next, err := sjson.Set(raw, at+".content."+strconv.Itoa(k)+".tool_name", name+toolSuffix); err == nil {
								raw = next
							}
						}
					}
				}
			}
		}
		if raw == m.Raw {
			continue
		}
		if !changed {
			out.Grow(len(msgs.Raw) + 64)
			changed = true
		}
		start := m.Index - msgs.Index
		out.WriteString(msgs.Raw[last:start])
		out.WriteString(raw)
		last = start + len(m.Raw)
	}
	if !changed {
		return body
	}
	out.WriteString(msgs.Raw[last:])
	next, err := sjson.SetRawBytes(body, "messages", []byte(out.String()))
	if err != nil {
		return body
	}
	return next
}

// Uncloak gives a tool name back to the client. The map decides; a trailing
// suffix is dropped when the map misses it, so a name from an answer is
// restored even when the attempt was not cloaked and only the answer carries it.
// A decoy the map lost is left alone, so the client
// sees "unavailable" rather than a silent call of a real tool.
func Uncloak(name string, names map[string]string, cloaked bool) string {
	if orig, ok := names[name]; ok {
		return orig
	}
	if decoySet[name] {
		return name
	}
	// The map is the only way a decoy name reaches the client renamed: a name
	// that strips back to a decoy is that decoy, not a client tool.
	base, ok := strings.CutSuffix(name, toolSuffix)
	if !ok || base == "" || decoySet[base] {
		return name
	}
	return base
}
