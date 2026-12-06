package switcher

import (
	"strings"

	"github.com/dimaskiddo/rllmx/internal/llm/translate"
)

// Text a client adds around a turn that is not something the user typed: a
// reminder block, and the label this router puts before an image a tool returned.
const (
	reminderOpen = "<system-reminder>"
	toolImageTag = "[Image from tool result"
)

// TaskSteps is how many requests the current task has already made: the
// assistant turns after the user's last prompt. The request carries the whole
// task, so the count needs no state, survives a restart, and starts again at zero
// with the next prompt. A tool result, a reminder or a returned image is not a
// prompt.
func TaskSteps(r *translate.Request) int {
	if r == nil {
		return 0
	}
	steps := 0
	for i := len(r.Messages) - 1; i >= 0; i-- {
		m := r.Messages[i]
		switch {
		case m.Role == translate.RoleAssistant:
			steps++
		case isPrompt(m):
			return steps
		}
	}
	return steps
}

func isPrompt(m translate.Message) bool {
	if m.Role != translate.RoleUser {
		return false
	}
	for _, p := range m.Content {
		if p.Type != translate.PartText {
			continue
		}
		t := strings.TrimSpace(p.Text)
		if t != "" && !strings.HasPrefix(t, reminderOpen) && !strings.HasPrefix(t, toolImageTag) {
			return true
		}
	}
	return false
}
