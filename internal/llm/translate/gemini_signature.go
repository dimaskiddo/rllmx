package translate

// SignatureFor picks the thought signature a call goes out with: the one the
// client returned, else one remembered from the answer that created it.
func (c *Ctx) SignatureFor(tc ToolCall) string {
	if tc.Signature != "" && !c.isPlaceholder(tc.Signature) {
		return tc.Signature
	}
	if c.Calls != nil {
		if s, ok := c.Calls.Get(tc.ID); ok {
			return s
		}
	}
	// A placeholder the client sent is still better than none: the writer would
	// put one there anyway.
	return tc.Signature
}

func (c *Ctx) isPlaceholder(sig string) bool {
	for _, p := range c.Placeholders {
		if p != "" && p == sig {
			return true
		}
	}
	return false
}
