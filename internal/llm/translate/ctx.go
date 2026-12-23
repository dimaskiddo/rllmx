package translate

import (
	"strings"

	"github.com/dimaskiddo/rllmx/internal/llm/upstream"
)

// ReplayStore keeps the opening user turn of a conversation, so a later turn
// can send it back exactly as the first one did. Implementations scope entries
// per API key and account.
type ReplayStore interface {
	Frozen(session string) (turn string, ok bool)
	Freeze(session, turn string)
}

// signatureStore keeps provider signatures a client may drop between turns
// (Gemini thought signatures). Implementations scope entries per API key.
type signatureStore interface {
	Get(callID string) (signature string, ok bool)
	Put(callID, signature string)
}

// NamespacedTool is a tool as a Responses client declared it in a namespace.
type NamespacedTool struct {
	Namespace string
	Name      string
	Custom    bool
}

// Ctx is the per-request state the codecs share. A codec may write only the
// fields its doc names.
type Ctx struct {
	ClientFormat string
	TargetFormat string
	Provider     string
	// Model is the upstream model id the body will carry.
	Model string
	// Caps is the capability row for Provider and Model.
	Caps upstream.Capability
	// Levels is the thinking levels the model serves, lowest first. A writer
	// clamps a level it was asked for into this set; nil means unknown and the
	// level goes out as it came.
	Levels []string
	// Entry is the registry entry of the provider; may be zero for a node.
	Entry upstream.Entry
	// Official reports that the destination is the provider's own API, which
	// verifies a thinking signature; a gateway that only speaks its wire does not.
	Official bool
	// ThinkingOff is set by a writer that sent the request with thinking off
	// because a tool turn of the history lost its thinking block.
	ThinkingOff bool
	// Thinking is the request's thinking decision after the name suffix, the
	// client's own fields and the model's defaults were weighed.
	Thinking Thinking
	// CustomTools names the Responses custom tools of the request. The Responses
	// request reader is the only writer.
	CustomTools map[string]bool
	// Namespaces maps the flat name of a namespaced Responses tool, and the other
	// spellings a model may answer with, to what was declared. The Responses
	// codec is the only writer.
	Namespaces map[string]NamespacedTool
	// Calls restores signatures a client dropped. May be nil.
	Calls signatureStore
	// Signed restores signed thinking blocks a client could not replay and
	// vouches for signatures the upstream issued. May be nil.
	Signed ThinkingStore
	// Connection is the account the request is written for. Anthropic binds a
	// signed block to the account that was issued it, so a restored block is
	// offered only back to that one. Empty before an account is chosen.
	Connection string
	// Restored is set by a writer that put stored thinking blocks back, so the
	// pipeline can take them out again if the upstream refuses them.
	Restored []string
	// OnThinking, when set, receives each signed thinking block of an answer as
	// it closes. A Claude-wire reader is the only caller.
	OnThinking func(ThinkingBlock)
	// OnToolUse receives the id of each tool call of an answer, in order and after
	// the thinking blocks that preceded it. A Claude-wire reader is the only
	// caller.
	OnToolUse func(id string)
	// Warn is told the first four characters of a signature that was dropped
	// because neither the router nor the upstream vouches for it, so a new
	// signature format is noticed. The pipeline keeps it once per prefix.
	Warn func(prefix string)
	// BudgetOf maps a thinking level to its token budget. May be nil.
	BudgetOf func(level string) int
	// ToolName gives a tool name the upstream returned back to the client. It is
	// Set only while the attempt was disguised (see Cloak) and nil otherwise, so
	// a name is never changed on an attempt that renamed nothing.
	ToolName func(name string) string
	// Placeholders are the stand-in thought signatures the router and the vendors'
	// clients put on a call that has none. A client signature that is one of them
	// proves nothing, so it is never sent on.
	Placeholders []string
	// Safety asks the Gemini writer for the settings that switch every harm
	// filter off, as Gemini CLI sends them.
	Safety bool
	// Session is the conversation id an upstream's body carries. The pipeline
	// sets it, so a codec never invents one.
	Session string
	// Replay keeps a conversation's opening turn, for an upstream that caches a
	// prompt from it. May be nil.
	Replay ReplayStore
}

// Vouches reports a signature the upstream issued, which the router keeps
// whatever its format.
func (c *Ctx) Vouches(signature string) bool {
	return c != nil && c.Signed != nil && c.Signed.Known(signature)
}

// NoteDropped tells the warning hook the first four characters of a signature
// that was dropped. It never passes more, and a signature shorter than that only
// as it is.
func (c *Ctx) NoteDropped(signature string) {
	if c == nil || c.Warn == nil {
		return
	}
	sig := SignatureBody(signature)
	c.Warn(sig[:min(4, len(sig))])
}

// SignatureBody is a signature without the cache prefix a client may put before a
// '#', and without the space around it.
func SignatureBody(signature string) string {
	sig := strings.TrimSpace(signature)
	if i := strings.IndexByte(sig, '#'); i >= 0 {
		sig = strings.TrimSpace(sig[i+1:])
	}
	return sig
}

// TapThinking hands a block to the tap, when one is set. A block with nothing to
// replay is never handed over.
func (c *Ctx) TapThinking(b ThinkingBlock) {
	if c == nil || c.OnThinking == nil || !b.Carries() {
		return
	}
	c.OnThinking(b)
}

// ToolUse tells the tap the id of a tool call the answer made, when one is set.
func (c *Ctx) ToolUse(id string) {
	if c == nil || c.OnToolUse == nil {
		return
	}
	c.OnToolUse(id)
}

// RestoreTool gives an upstream tool name back to the client.
func (c *Ctx) RestoreTool(name string) string {
	if c == nil || c.ToolName == nil {
		return name
	}
	return c.ToolName(name)
}

// Budget is the token budget of a thinking level for this request's model.
func (c *Ctx) Budget(level string) int {
	if c.BudgetOf == nil {
		return 0
	}
	return c.BudgetOf(level)
}

// NewCtx returns a Ctx for a client format and a target format.
func NewCtx(client, target string) *Ctx {
	return &Ctx{ClientFormat: client, TargetFormat: target, CustomTools: map[string]bool{}, Namespaces: map[string]NamespacedTool{}}
}
