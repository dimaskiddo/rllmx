package opencode

import (
	"testing"

	"github.com/dimaskiddo/rllmx/internal/llm/upstream"
)

// The lane a model is sent on is decided in Go; the data names the wire format
// of the same model. Each shipped OpenCode free row must agree with the lane.
func TestTheFreeLaneAgreesWithTheShippedModelFormats(t *testing.T) {
	reg, err := upstream.Default()
	if err != nil {
		t.Fatal(err)
	}
	entry, ok := reg.ByID("opencode")
	if !ok {
		t.Fatal("no opencode provider")
	}
	for _, m := range entry.Models {
		if m.Kind != "" && m.Kind != upstream.KindLLM {
			continue
		}
		t.Run(m.ID, func(t *testing.T) {
			responses, messages := openCodeIsResponses(m.ID), openCodeIsMessages(m.ID)
			switch m.TargetFormat {
			case upstream.FormatResponses:
				if !responses || messages {
					t.Errorf("responses row sent to responses=%v messages=%v", responses, messages)
				}
			case upstream.FormatClaude:
				if !messages || responses {
					t.Errorf("claude row sent to responses=%v messages=%v", responses, messages)
				}
			default:
				if responses || messages {
					t.Errorf("chat row sent to responses=%v messages=%v", responses, messages)
				}
			}
		})
	}
}
