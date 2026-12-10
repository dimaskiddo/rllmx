// Package toolloop finds an agent stuck repeating itself: the same tool call
// again and again, or two calls trading places. It reads only a hash of each
// call, so what it keeps and compares is never an argument or an output.
package toolloop

import (
	"crypto/sha256"

	"github.com/dimaskiddo/rllmx/internal/llm/translate"
)

const (
	// Repeat is how many turns in a row with the same calls make a loop.
	Repeat = 3
	// Window is how many of the latest messages are looked at. A loop is
	// recent by definition, and the bound keeps a long session cheap.
	Window = 20
)

// Kinds a Finding names.
const (
	KindRepeat = "repeat"
	KindCycle  = "cycle"
)

// Note is the sentence a nudge adds to the system prompt. It is fixed, so the
// same loop always reads the same and nothing of the conversation is echoed.
const Note = "You have repeated the same tool call several times without progress. " +
	"Stop repeating it: try a different approach, use a different tool or different arguments, or ask the user for help."

// Finding names the loop and how many turns made it.
type Finding struct {
	Kind  string
	Count int
}

// Signer turns one tool call into a stable hash of its name, its canonical
// arguments and whether its result was an error. ok is false when the
// arguments cannot be read; such a call is never part of a loop.
type Signer func(name, arguments string, failed bool) (sum [32]byte, ok bool)

// Detect looks at the latest messages for a loop. A turn is one assistant
// message with its tool calls, so several calls in one turn count once. A
// message that is not part of a tool exchange ends the run: the conversation
// moved on.
func Detect(msgs []translate.Message, sign Signer) (Finding, bool) {
	if sign == nil {
		return Finding{}, false
	}
	if len(msgs) > Window {
		msgs = msgs[len(msgs)-Window:]
	}
	var turns [][32]byte
	for i := 0; i < len(msgs); i++ {
		m := msgs[i]
		switch {
		case m.Role == translate.RoleAssistant && len(m.ToolCalls) > 0:
			sum, ok := turnSum(m.ToolCalls, results(msgs[i+1:], m.ToolCalls), sign)
			if !ok {
				turns = turns[:0]
				continue
			}
			turns = append(turns, sum)
		case m.Role == translate.RoleTool:
		case m.Role == translate.RoleSystem:
		default:
			// Text from the user or the model: a new thread of work.
			turns = turns[:0]
		}
	}
	return find(turns)
}

// find reads the run of turn signatures: the same turn Repeat times in a row,
// or two different turns alternating twice. A repeat is the clearer sign, so it
// wins.
func find(turns [][32]byte) (Finding, bool) {
	n := len(turns)
	if n >= Repeat {
		count := 1
		for i := n - 2; i >= 0 && turns[i] == turns[n-1]; i-- {
			count++
		}
		if count >= Repeat {
			return Finding{Kind: KindRepeat, Count: count}, true
		}
	}
	if n >= 4 && turns[n-1] == turns[n-3] && turns[n-2] == turns[n-4] && turns[n-1] != turns[n-2] {
		count := 4
		for i := n - 5; i >= 0 && turns[i] == turns[i+2]; i-- {
			count++
		}
		return Finding{Kind: KindCycle, Count: count}, true
	}
	return Finding{}, false
}

// results returns, for each call, whether its result was an error. Results
// follow the assistant message in order; one is matched to its call by id when
// both have one, else by position. A call with no result counts as not failed.
func results(after []translate.Message, calls []translate.ToolCall) []bool {
	failed := make([]bool, len(calls))
	next := 0
	for _, m := range after {
		if m.Role != translate.RoleTool {
			break
		}
		at := -1
		if m.ToolCallID != "" {
			for j, c := range calls {
				if c.ID == m.ToolCallID {
					at = j
					break
				}
			}
		}
		if at < 0 && next < len(calls) {
			at = next
		}
		if at >= 0 && at < len(failed) {
			failed[at] = failed[at] || m.Error
		}
		next++
	}
	return failed
}

// turnSum combines a turn's call signatures in order.
func turnSum(calls []translate.ToolCall, failed []bool, sign Signer) ([32]byte, bool) {
	if len(calls) == 1 {
		return sign(calls[0].Name, calls[0].Arguments, failed[0])
	}
	acc := make([]byte, 0, sha256.Size*len(calls))
	for i, c := range calls {
		sum, ok := sign(c.Name, c.Arguments, failed[i])
		if !ok {
			return [32]byte{}, false
		}
		acc = append(acc, sum[:]...)
	}
	return sha256.Sum256(acc), true
}
