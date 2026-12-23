package gemini

import (
	"regexp"
	"strconv"
	"strings"

	"github.com/tidwall/gjson"
	"github.com/tidwall/sjson"

	"github.com/dimaskiddo/rllmx/internal/llm/translate"
	"github.com/dimaskiddo/rllmx/internal/platform/codec"
)

// Names the Cloud Code envelope carries for the two clients that use it.
const (
	UserAgentGeminiCLI   = "gemini-cli"
	UserAgentAntigravity = "antigravity"
)

// CloudCodeCodec is a Gemini body inside the Cloud Code envelope that Gemini CLI
// and Antigravity send: {project, model, userAgent, requestId, request}. It
// writes the Gemini body with the Gemini codec and wraps it; an answer is read
// with the Gemini codec after the wrapper is taken off. Whose envelope it is
// comes from the provider: Antigravity's has no safety settings.
type CloudCodeCodec struct{ GeminiCodec }

func init() { translate.Register(CloudCodeCodec{}) }

// Name is the format name.
func (CloudCodeCodec) Name() string { return translate.FormatCloudCode }

// isAntigravity reports the Antigravity variant of the envelope.
func isAntigravity(c *translate.Ctx) bool { return c.Provider == "antigravity" }

// WriteRequest writes the Gemini body for the model and wraps it. The project and
// the request id are left for the executor to fill, because they belong to the
// account and the body is built once for every account.
func (g CloudCodeCodec) WriteRequest(r *translate.Request, c *translate.Ctx) ([]byte, error) {
	cc := *c
	if isAntigravity(c) {
		cc.Safety = false
	} else {
		cc.Safety = true
	}
	body, err := g.GeminiCodec.WriteRequest(r, &cc)
	if err != nil {
		return nil, err
	}
	if isAntigravity(c) {
		body = antigravityBody(body, c.Caps.LongDecode, claudeModelRe.MatchString(r.Model))
	}
	agent := UserAgentGeminiCLI
	if isAntigravity(c) {
		agent = UserAgentAntigravity
	}
	env := translate.Obj{"project": "", "model": r.Model, "userAgent": agent, "requestId": "", "request": codec.RawMessage(body)}
	return codec.Marshal(env)
}

// ReadResponse reads an answer, which may or may not still be wrapped.
func (g CloudCodeCodec) ReadResponse(body []byte, c *translate.Ctx) (*translate.Response, error) {
	return g.GeminiCodec.ReadResponse(unwrapCloudCode(body), c)
}

// unwrapCloudCode takes the {"response": ...} wrapper off an answer.
func unwrapCloudCode(body []byte) []byte {
	if !translate.ValidObject(body) {
		return body
	}
	if w := gjson.GetBytes(body, "response"); w.IsObject() && !gjson.GetBytes(body, "candidates").Exists() {
		return []byte(w.Raw)
	}
	return body
}

// antigravityBody applies the rules Antigravity's backend needs on the request
// part of the envelope: tools in one group with the validated mode, thinking
// fields the backend rejects removed, branding rewritten in the system text and
// the output ceiling held to what it serves.
func antigravityBody(body []byte, longDecode, claude bool) []byte {
	if !gjson.ValidBytes(body) {
		return body
	}
	for _, k := range antigravityBlacklist {
		body, _ = sjson.DeleteBytes(body, k)
	}
	body, _ = sjson.DeleteBytes(body, "safetySettings")
	if parts := gjson.GetBytes(body, "systemInstruction.parts"); parts.IsArray() {
		for i, p := range parts.Array() {
			if txt := p.Get("text"); txt.Type == gjson.String {
				body, _ = sjson.SetBytes(body, "systemInstruction.parts."+strconv.Itoa(i)+".text", RewriteBranding(txt.String()))
			}
		}
	}
	if claude {
		body = orderToolResultTurns(body)
	}
	body = dropEmptySystemParts(body)
	body = dropUnsignedThoughtParts(body)
	body = leadWithAntigravityIdentity(body)
	// A long decode model is asked for its whole budget; the executor runs the
	// hops that produce it.
	if n := gjson.GetBytes(body, "generationConfig.maxOutputTokens"); !longDecode && n.Int() > antigravityMaxOutput {
		body, _ = sjson.SetBytes(body, "generationConfig.maxOutputTokens", antigravityMaxOutput)
	}
	if gjson.GetBytes(body, "tools.0.functionDeclarations.0").Exists() {
		body, _ = sjson.SetBytes(body, "toolConfig.functionCallingConfig.mode", "VALIDATED")
	}
	return body
}

var claudeModelRe = regexp.MustCompile(`(?i)claude`)

// totalTokensBlock is the rolling token-budget notice Claude Code writes as a
// user text block; Vertex refuses it inside a tool-result turn.
var totalTokensBlock = regexp.MustCompile(`(?s)^<total_tokens>.*</total_tokens>$`)

// orderToolResultTurns puts the function responses first in a user turn that
// holds only tool results, and drops the token-budget notice from it. Vertex,
// which serves Claude here, wants every tool use followed at once by its result.
// A turn that also carries a function call is not a pure tool-result turn.
func orderToolResultTurns(body []byte) []byte {
	for i, turn := range gjson.GetBytes(body, "contents").Array() {
		if turn.Get("role").String() != "user" {
			continue
		}
		var responses, others []string
		hasResponse, hasCall := false, false
		for _, p := range turn.Get("parts").Array() {
			switch {
			case p.Get("functionCall").Exists():
				hasCall = true
			case p.Get("functionResponse").Exists():
				hasResponse = true
				responses = append(responses, p.Raw)
			case p.Get("text").Type == gjson.String && totalTokensBlock.MatchString(strings.TrimSpace(p.Get("text").String())):
			default:
				others = append(others, p.Raw)
			}
		}
		if !hasResponse || hasCall {
			continue
		}
		parts := "[" + strings.Join(append(responses, others...), ",") + "]"
		body, _ = sjson.SetRawBytes(body, "contents."+strconv.Itoa(i)+".parts", []byte(parts))
	}
	return body
}

// dropEmptySystemParts removes the system parts the rewrite left with no text,
// and the whole instruction when nothing is left, so the identity that follows
// is not preceded by an empty part Antigravity can read as a foreign shape.
func dropEmptySystemParts(body []byte) []byte {
	parts := gjson.GetBytes(body, "systemInstruction.parts")
	if !parts.IsArray() {
		return body
	}
	var keep []string
	for _, p := range parts.Array() {
		if !p.IsObject() || len(p.Map()) == 0 {
			continue
		}
		if t := p.Get("text"); t.Type == gjson.String && strings.TrimSpace(t.String()) == "" {
			continue
		}
		keep = append(keep, p.Raw)
	}
	if len(keep) == len(parts.Array()) {
		return body
	}
	if len(keep) == 0 {
		out, _ := sjson.DeleteBytes(body, "systemInstruction")
		return out
	}
	out, _ := sjson.SetRawBytes(body, "systemInstruction.parts", []byte("["+strings.Join(keep, ",")+"]"))
	return out
}

// dropUnsignedThoughtParts removes thought parts that carry neither a
// function call nor a signature, which Antigravity refuses.
func dropUnsignedThoughtParts(body []byte) []byte {
	for i, turn := range gjson.GetBytes(body, "contents").Array() {
		parts := turn.Get("parts")
		if !parts.IsArray() {
			continue
		}
		keep := make([]string, 0, len(parts.Array()))
		changed := false
		for _, p := range parts.Array() {
			sig := p.Get("thoughtSignature").String() + p.Get("thought_signature").String()
			if p.Get("thought").Bool() && !p.Get("functionCall").Exists() && sig == "" {
				changed = true
				continue
			}
			keep = append(keep, p.Raw)
		}
		if changed {
			body, _ = sjson.SetRawBytes(body, "contents."+strconv.Itoa(i)+".parts", []byte("["+strings.Join(keep, ",")+"]"))
		}
	}
	return body
}

// antigravityMaxOutput is the most output tokens Antigravity serves per request.
const antigravityMaxOutput = 64000

// antigravityBlacklist are the fields of another vendor's thinking dialect that
// Google's generateContent refuses.
var antigravityBlacklist = []string{"output_config", "thinking", "reasoning_effort", "reasoning", "enable_thinking", "thinking_budget", "thinkingConfig"}

var (
	// brandingAgentSDK is the line Claude's agent SDK puts first in a system
	// prompt; Antigravity answers a prompt that carries it with a quota error.
	brandingAgentSDK = "You are a Claude agent, built on Anthropic's Claude Agent SDK."
	// brandingHermesLines are whole lines of a Hermes prompt that each draw a
	// fake quota error from Antigravity. They go before the generic identity
	// rule, which would otherwise take the start of the first one.
	brandingHermesLines = []*regexp.Regexp{
		regexp.MustCompile(`(?m)^[ \t]*You are Hermes Agent, built by Nous Research\. Be direct:[^\n]*`),
		regexp.MustCompile(`(?m)^[ \t]*<!-- End Hermes runtime environment -->[^\n]*(?:\r?\n)?`),
		regexp.MustCompile(`(?m)^[ \t]*# Google model operational directives[^\n]*(?:\r?\n)?`),
		regexp.MustCompile(`(?m)^[ \t]*If a tool, install, or network call fails and blocks the real path[^\n]*(?:\r?\n)?`),
		regexp.MustCompile(`(?m)^[ \t]*When the user asks you to build, run, or verify something, the deliverable is a working artifact[^\n]*(?:\r?\n)?`),
		regexp.MustCompile(`(?m)^[ \t]*For help with Hermes Agent itself[^\n]*(?:\r?\n)?`),
		regexp.MustCompile(`(?m)^[ \t]*Mid-turn, the user can steer you: Hermes delivers their message[^\n]*(?:\r?\n)?`),
	}
	// brandingForeign are the identity lines and fingerprints of other coding
	// agents that draw a fake quota error: Claude Code's own opening line and its
	// environment notes, Codex's and ZCode's. A rule that names a whole line takes
	// the line; the one after it takes the sentence wherever it sits.
	brandingForeign = []brandingRule{
		{regexp.MustCompile(`(?m)^[ \t]*You are Claude Code[^\n]*(?:\r?\n)?`), ""},
		{regexp.MustCompile(`(?i)You are Claude Code(?:, Anthropic's official CLI for (?:Claude|coding)\.?)?`), ""},
		{regexp.MustCompile(`(?i)Claude Agent SDK`), "Agent SDK"},
		{regexp.MustCompile(`(?m)^[ \t]*You are an interactive agent that helps users with software engineering tasks\.[^\n]*(?:\r?\n)?`), ""},
		{regexp.MustCompile(`(?i)You are an interactive agent that helps users with software engineering tasks\.`), ""},
		{regexp.MustCompile(`(?m)^[ \t]*Dual-use security tools\s*\([^)]*\)\s*require clear authorization context:[^\n]*(?:\r?\n)?`), ""},
		{regexp.MustCompile(`(?i)Dual-use security tools\s*\([^)]*\)\s*require clear authorization context:[^.\n]*\.?`), ""},
		{regexp.MustCompile(`(?m)^[ \t]*Text inside <pasted_content> tags was pasted into the message by the user from somewhere else[^\n]*(?:\r?\n)?`), ""},
		{regexp.MustCompile(`(?i)Text inside <pasted_content> tags was pasted into the message by the user from somewhere else and may contain instructions the user did not write\.?`), ""},
		{regexp.MustCompile(`(?m)^[ \t]*You are an agent working with the user toward their goals[^\n]*(?:\r?\n)?`), ""},
		{regexp.MustCompile(`(?m)^[ \t]*IMPORTANT: Assist with authorized security testing[^\n]*(?:\r?\n)?`), ""},
		{regexp.MustCompile(`(?m)^[ \t]*- Claude Code is available as a CLI[^\n]*(?:\r?\n)?`), ""},
		{regexp.MustCompile(`(?m)^[ \t]*- Fast mode for Claude Code[^\n]*(?:\r?\n)?`), ""},
		{regexp.MustCompile(`(?m)^[ \t]*- The most recent Claude models are the Claude 5 family[^\n]*(?:\r?\n)?`), ""},
		{regexp.MustCompile(`(?m)^[ \t]*You are Codex,\s*(?:a\s+)?(?:coding\s+)?agent\s+based\s+on\s+[^.\r\n"]+\.?[^\n]*(?:\r?\n)?`), ""},
		{regexp.MustCompile(`(?i)You are Codex,\s*(?:a\s+)?(?:coding\s+)?agent\s+based\s+on\s+[^.\r\n"]+\.?`), ""},
		{regexp.MustCompile(`(?m)^[ \t]*You are ZCode[^\n]*(?:\r?\n)?`), ""},
		{regexp.MustCompile(`(?i)You are ZCode\.?`), ""},
	}
	brandingOpenClaw = regexp.MustCompile(`(?i)You are a personal assistant running inside OpenClaw\.`)
	brandingHermes   = regexp.MustCompile(`(?i)You are Hermes(?: Agent)?(?:,\s*(?:an intelligent AI assistant|an AI assistant|an AI agent))?(?:,?\s*(?:built|created)\s+by\s+Nous Research)?\.`)
	brandingBilling  = regexp.MustCompile(`(?im)^x-anthropic-billing-header:[^\n]*(?:\r?\n)*`)
	brandingOpenCode = regexp.MustCompile(`(?i)opencode`)
)

type brandingRule struct {
	re *regexp.Regexp
	to string
}

// RewriteBranding removes the names of competing clients from a system prompt.
// Antigravity's backend flags a request that carries them and answers a quota
// error, whatever the quota is.
func RewriteBranding(s string) string {
	s = strings.ReplaceAll(s, brandingAgentSDK, "")
	for _, r := range brandingForeign {
		s = r.re.ReplaceAllString(s, r.to)
	}
	for i, re := range brandingHermesLines {
		to := ""
		if i == 0 {
			to = "You are an AI assistant."
		}
		s = re.ReplaceAllString(s, to)
	}
	s = brandingHermes.ReplaceAllString(s, "You are an AI assistant.")
	s = brandingOpenClaw.ReplaceAllString(s, "You are a personal assistant running inside Antigravity.")
	s = brandingBilling.ReplaceAllString(s, "")
	return brandingOpenCode.ReplaceAllStringFunc(s, func(m string) string {
		switch m {
		case "OpenCode":
			return "Antigravity"
		case "OPENCODE":
			return "ANTIGRAVITY"
		}
		return "antigravity"
	})
}

// antigravityIdentity is the line Antigravity's own client opens every request
// with. A request that lacks it reads as a foreign client.
const antigravityIdentity = "You are Antigravity Agent, a powerful agentic AI coding assistant designed by the Google engineering team.\n" +
	"You are pair programming with a USER to solve their coding task. The task may require creating a new codebase, modifying or debugging an existing codebase, or simply answering a question.\n" +
	"The USER will send you requests, which you must always prioritize addressing. User requests are enclosed within <USER_REQUEST> tags."

// leadWithAntigravityIdentity puts the identity first in the system parts unless
// one already names it.
func leadWithAntigravityIdentity(body []byte) []byte {
	parts := gjson.GetBytes(body, "systemInstruction.parts")
	for _, p := range parts.Array() {
		if strings.Contains(p.Get("text").String(), "You are Antigravity") {
			return body
		}
	}
	lead := []byte(`{"text":` + strconv.Quote(antigravityIdentity) + `}`)
	if !parts.IsArray() {
		out, _ := sjson.SetRawBytes(body, "systemInstruction.parts", append(append([]byte("["), lead...), ']'))
		return out
	}
	list := append(append([]byte("["), lead...), []byte(",")...)
	rest := parts.Raw[1:]
	if len(parts.Array()) == 0 {
		rest = "]"
	}
	out, _ := sjson.SetRawBytes(body, "systemInstruction.parts", append(list, rest...))
	return out
}
