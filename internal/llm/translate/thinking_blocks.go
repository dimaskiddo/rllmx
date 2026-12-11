package translate

// ThinkingBlock is one signed thinking block as the upstream wrote it: replayed
// byte for byte, because the signature covers the text and the block's type.
type ThinkingBlock struct {
	// Type is "thinking" or "redacted_thinking".
	Type string
	// Text is the thinking text; empty for a redacted block and for the newest
	// models, which sign a block that holds none.
	Text string
	// Signature seals a "thinking" block.
	Signature string
	// Data is the opaque payload of a "redacted_thinking" block.
	Data string
}

// ThinkingSegment is the signed blocks that preceded one tool call in a turn.
type ThinkingSegment struct {
	ToolUseID string
	Blocks    []ThinkingBlock
}

// ThinkingStore remembers signed thinking for a client that cannot replay it
// (an OpenAI, Responses or Gemini client receives the reasoning text only), and
// every signature the upstream issued, so a format the router does not know yet
// is never dropped. Implementations scope entries per API key.
type ThinkingStore interface {
	// Restore returns copies of the segments stored for the first known tool call
	// id, when the turn was issued for this provider, model and connection.
	Restore(toolUseIDs []string, connection string) ([]ThinkingSegment, bool)
	// Known reports a signature the upstream issued for this provider and model.
	Known(signature string) bool
}
