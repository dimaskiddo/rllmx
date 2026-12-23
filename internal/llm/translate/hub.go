// Package translate converts a request or an answer between the formats a
// client can speak. OpenAI Chat is the hub: every conversion goes source, hub,
// target, so a new format needs one codec and no pair.
package translate

import (
	"strings"

	"github.com/dimaskiddo/rllmx/internal/platform/codec"
)

// Role is who a message is from.
type Role string

const (
	RoleSystem    Role = "system"
	RoleUser      Role = "user"
	RoleAssistant Role = "assistant"
	RoleTool      Role = "tool"
)

// partType is the kind of one piece of message content.
type partType string

const (
	PartText  partType = "text"
	PartImage partType = "image"
	PartAudio partType = "audio"
	PartFile  partType = "file"
)

// Part is one piece of content. An image, audio clip or file is either a URL
// (remote or a data URI) or inline base64 with its media type.
type Part struct {
	Type      partType
	Text      string
	URL       string
	MediaType string
	Data      string
	Detail    string
	Name      string
	// Cache is the prompt-cache marker a Claude client put on a text block, kept
	// only for an upstream whose data asks for it.
	Cache codec.RawMessage
}

// ToolCall is a function the model asked to run. Arguments is the JSON text of
// the arguments, exactly as the model produced them.
type ToolCall struct {
	ID        string
	Name      string
	Arguments string
	// Declared is the name the client gave the tool, when Name is a flat alias.
	Declared string
	// Custom marks a Responses custom tool, whose single string argument is sent
	// to a chat upstream as the parameter "input".
	Custom bool
	// Signature is a provider's proof for this call (a Gemini thought signature)
	// that must come back with it.
	Signature string
}

// Message is one turn.
type Message struct {
	Role       Role
	Content    []Part
	Name       string
	ToolCalls  []ToolCall
	ToolCallID string
	// Error marks a tool result the client reported as a failure.
	Error bool
	// Reasoning is the model's visible thinking text, kept apart from Content.
	Reasoning string
	// ReasoningSignature signs Reasoning for providers that check it.
	ReasoningSignature string
	// Thinking holds the signed blocks of a Claude turn that one signature cannot
	// say: several of them, or a redacted one. A Claude wire takes these in place
	// of Reasoning.
	Thinking []ThinkingSegment
	// MidSystem is the text of a system turn that came after the conversation
	// started. The turn itself is a user instruction for every upstream; a Claude
	// writer on a model that accepts the beta sends the text as a system turn.
	MidSystem string
	Extra     map[string]codec.RawMessage
}

// Tool is a function or custom tool a request offers.
type Tool struct {
	Name        string
	Description string
	// Parameters is the JSON Schema of the arguments.
	Parameters codec.RawMessage
	Custom     bool
	// Raw holds a tool the hub has no model for (a hosted tool): it is passed on
	// to a same-format upstream and dropped for any other.
	Raw codec.RawMessage
	// Source is a Responses declaration the flat fields cannot say, sent as it
	// came to a Responses upstream. Group is its namespace, without the tools.
	Source codec.RawMessage
	Group  codec.RawMessage
}

// ToolChoice constrains which tool the model may call.
type ToolChoice struct {
	// Mode is auto, none, required or tool.
	Mode string
	Name string
}

// Thinking is the reasoning the request asks for. The zero value asks nothing.
type Thinking struct {
	// Mode is none, auto, level or budget.
	Mode   string
	Level  string
	Budget int
	// Display is how thinking is shown ("summarized", "omitted"), carried only
	// between Claude clients and Claude upstreams.
	Display string
}

// Set reports whether anything was asked.
func (t Thinking) Set() bool { return t.Mode != "" }

// Params are the sampling and limit settings every format shares.
type Params struct {
	MaxTokens        *int
	Temperature      *float64
	TopP             *float64
	TopK             *int
	Stop             []string
	Seed             *int64
	FrequencyPenalty *float64
	PresencePenalty  *float64
	User             string
	ResponseFormat   codec.RawMessage
}

// Request is a chat request in the hub.
type Request struct {
	Model      string
	Messages   []Message
	Tools      []Tool
	ToolChoice *ToolChoice
	Params     Params
	Stream     bool
	Thinking   Thinking
	// Extra holds the top-level fields of the source body the hub does not model,
	// so a body that goes out in its own format keeps them.
	Extra map[string]codec.RawMessage
}

// Usage is what a request cost in tokens. Prompt includes the cached and
// cache-creation counts, Completion includes Reasoning.
type Usage struct {
	Prompt     int64
	Completion int64
	Cached     int64
	CacheWrite int64
	// CacheWrite1h is the part of CacheWrite written for an hour, which is
	// billed at a higher rate than the five-minute write.
	CacheWrite1h int64
	Reasoning    int64
	// Estimated marks counts the gateway guessed because none were reported.
	Estimated bool
}

// Response is a finished (non-stream) answer. The hub carries the first choice
// only: no client format the router serves asks for more.
type Response struct {
	ID           string
	Model        string
	Created      int64
	Message      Message
	FinishReason string
	Usage        Usage
	Extra        map[string]codec.RawMessage
}

// Finish reasons in the hub's vocabulary, which is OpenAI's.
const (
	FinishStop      = "stop"
	FinishLength    = "length"
	FinishToolCalls = "tool_calls"
	FinishFilter    = "content_filter"
	// FinishAborted is an upstream ending its own generation, which is not an
	// answer even when it arrives with a success status.
	FinishAborted = "aborted"
)

// ToolCallDelta is one fragment of a streamed tool call. A fragment that opens
// an index carries the id and name; later ones carry argument text only.
type ToolCallDelta struct {
	Index     int
	ID        string
	Name      string
	Arguments string
	// Signature is a Gemini thought signature that rode on the call.
	Signature string
	// Custom marks a Responses custom tool call.
	Custom bool
}

// ChunkError is an error the upstream reported inside a stream.
type ChunkError struct {
	Type    string
	Message string
}

// Chunk is one stream delta in the hub. The codecs' stream readers produce it
// and their stream writers consume it. The first chunk of a stream carries the
// role, at most one carries a finish reason, and usage arrives as a report the
// consumer merges field by field.
type Chunk struct {
	ID        string
	Model     string
	Created   int64
	Role      Role
	Text      string
	Reasoning string
	// Signature is a thinking signature a Claude block closed with.
	Signature string
	// AnotherSignedBlock marks the first delta of a second signed thinking
	// block. One hub message holds one reasoning text, so the signatures of two
	// blocks cannot both stand for it.
	AnotherSignedBlock bool
	Images             []Part
	ToolCalls          []ToolCallDelta
	FinishReason       string
	Usage              *Usage
	Err                *ChunkError
}

// Text joins the text parts of a message.
func (m Message) Text() string {
	first, n, size := -1, 0, 0
	for i, p := range m.Content {
		if p.Type != PartText {
			continue
		}
		if first < 0 {
			first = i
		}
		n++
		size += len(p.Text)
	}
	switch n {
	case 0:
		return ""
	case 1:
		return m.Content[first].Text
	}
	var b strings.Builder
	b.Grow(size)
	for _, p := range m.Content {
		if p.Type == PartText {
			b.WriteString(p.Text)
		}
	}
	return b.String()
}

// TextPart is a message body of plain text.
func TextPart(s string) []Part { return []Part{{Type: PartText, Text: s}} }

// SplitDataURI reads a data URI into its media type and its base64 payload. A
// URI that is not base64, or that has no media type, is not one.
func SplitDataURI(raw string) (media, data string, ok bool) {
	rest, found := strings.CutPrefix(raw, "data:")
	if !found {
		return "", "", false
	}
	meta, payload, found := strings.Cut(rest, ",")
	if !found || !strings.HasSuffix(meta, ";base64") || meta == ";base64" {
		return "", "", false
	}
	return strings.TrimSuffix(meta, ";base64"), payload, true
}
