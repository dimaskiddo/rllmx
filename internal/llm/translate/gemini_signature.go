package translate

import "slices"

// SkipSignature is what Gemini takes for a call whose signature is gone. It is
// written on the way out only, never read as the signature a call came with.
const SkipSignature = "skip_thought_signature_validator"

// SignatureFor picks the thought signature a call goes out with: the one the
// client returned, else one remembered from the answer that created it. A
// stand-in is never sent on, because no model can verify it.
func (c *Ctx) SignatureFor(tc ToolCall) string {
	if tc.Signature != "" && !c.isPlaceholder(tc.Signature) {
		return tc.Signature
	}
	if c.Calls != nil {
		if s, ok := c.Calls.Get(tc.ID); ok {
			return s
		}
	}
	return ""
}

func (c *Ctx) isPlaceholder(sig string) bool {
	return sig == SkipSignature || slices.Contains(c.Placeholders, sig)
}
