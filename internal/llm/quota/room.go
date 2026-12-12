package quota

import (
	"strings"
	"unicode"
)

// Room says a usage reading shows room again for model, so a lock that a limit
// left is stale. An empty model is the account as a whole. Claude's windows are
// named and some belong to one model family; every other provider is judged on
// all its windows.
func Room(provider string, r Reading, model string) bool {
	if provider == "claude" {
		return claudeRoom(r, model)
	}
	return windowsRoom(r)
}

// windowsRoom reports a reading in which every bounded window still has room. A
// window at or over its total, a message, or no bounded window at all is not
// that: a reading that measures nothing says nothing about the lock.
func windowsRoom(r Reading) bool {
	if r.Message != "" {
		return false
	}
	measured := false
	for _, q := range r.Quotas {
		if q.Unlimited || q.Total <= 0 {
			continue
		}
		measured = true
		if q.Used >= q.Total {
			return false
		}
	}
	return measured
}

// claudeRoom reports room in the windows that cover the model: the session and
// the week always, and a weekly window of one model family only when the model
// belongs to it. Without a model every family window counts. A reading from the
// legacy lane, with another plan name or a message, says nothing about the login.
func claudeRoom(r Reading, model string) bool {
	if r.Message != "" || r.Plan != "Claude Code" {
		return false
	}
	measured := false
	model = squash(model)
	for label, q := range r.Quotas {
		name := strings.ToLower(strings.TrimSpace(label))
		if q.Total <= 0 && q.RemainingPercentage <= 0 && q.Used <= 0 {
			continue
		}
		switch family, scoped := strings.CutPrefix(name, "weekly "); {
		case name == "session (5h)" || name == "weekly (7d)":
		case scoped && strings.HasSuffix(family, " (7d)"):
			if model != "" && !strings.Contains(model, squash(strings.TrimSuffix(family, " (7d)"))) {
				continue
			}
		default:
			continue
		}
		measured = true
		if windowSpent(q) {
			return false
		}
	}
	return measured
}

// squash keeps the letters and digits of s in lower case, so a window named
// "claude opus 4.5" matches the model id "claude-opus-4-5".
func squash(s string) string {
	var b strings.Builder
	b.Grow(len(s))
	for _, r := range strings.ToLower(s) {
		if unicode.IsLetter(r) || unicode.IsDigit(r) {
			b.WriteRune(r)
		}
	}
	return b.String()
}

// windowSpent reports a window with nothing left. Claude reports a percentage of 100,
// so a missing total falls back to the remaining share.
func windowSpent(q Quota) bool {
	if q.Total > 0 {
		return q.Used >= q.Total
	}
	return q.RemainingPercentage <= 0
}
