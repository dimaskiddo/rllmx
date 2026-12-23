package translate

// TrimHistory drops the middle of a conversation that does not fit a model's
// window: every system message and the current turn stay, and the older turns
// closest to the current one stay while they fit. A request that already fits
// is left as it came.
func TrimHistory(r *Request, budgetTokens int) {
	if budgetTokens <= 0 || fits(r, r.Messages, budgetTokens) {
		return
	}
	start := trailingStart(r.Messages)
	// An upstream refuses a tool result without its call, so a current turn that
	// opens with results keeps the turn that made them.
	for start > 0 && start < len(r.Messages) && r.Messages[start].Role == RoleTool {
		start--
	}
	system := make([]Message, 0, start)
	older := make([]Message, 0, start)
	for _, m := range r.Messages[:start] {
		if m.Role == RoleSystem {
			system = append(system, m)
			continue
		}
		older = append(older, m)
	}
	if len(older) == 0 {
		return
	}
	tail := r.Messages[start:]
	// What fits is monotonic in the number of older turns dropped, so the least
	// that has to go is found without counting every prefix.
	kept := func(drop int) []Message {
		// Results whose call was dropped go with it.
		for drop < len(older) && older[drop].Role == RoleTool {
			drop++
		}
		out := make([]Message, 0, len(system)+len(older)-drop+len(tail))
		out = append(out, system...)
		out = append(out, older[drop:]...)
		out = append(out, tail...)
		return out
	}
	lo, hi := 0, len(older)
	for lo < hi {
		mid := (lo + hi) / 2
		if fits(r, kept(mid), budgetTokens) {
			hi = mid
		} else {
			lo = mid + 1
		}
	}
	r.Messages = kept(lo)
}

// fits reports whether a message list is inside the budget, with the request's
// tools counted.
func fits(r *Request, messages []Message, budgetTokens int) bool {
	c := *r
	c.Messages = messages
	return CountTokens(&c) <= int64(budgetTokens)
}
