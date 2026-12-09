package translate

import "github.com/dimaskiddo/rllmx/internal/llm/upstream"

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
	// Calls restores signatures a client dropped. May be nil.
	Calls signatureStore
	// BudgetOf maps a thinking level to its token budget. May be nil.
	BudgetOf func(level string) int
	// ToolName gives a tool name the upstream returned back to the client. It is
	// Set only while the attempt was disguised (see Cloak) and nil otherwise, so
	// a name is never changed on an attempt that renamed nothing.
	ToolName func(name string) string
	// Placeholders are the stand-in thought signatures the router and the vendors'
	// clients put on a call that has none. A client signature that is one of them
	// proves nothing, so a signature remembered from the real answer wins over it.
	Placeholders []string
	// Signature is the placeholder thought signature a Gemini-family writer puts
	// on the first function call that has none. Empty means none is added.
	Signature string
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
	return &Ctx{ClientFormat: client, TargetFormat: target, CustomTools: map[string]bool{}}
}
