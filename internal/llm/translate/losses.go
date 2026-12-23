package translate

import (
	"slices"
	"strings"

	"github.com/dimaskiddo/rllmx/internal/llm/upstream"
)

// Loss names one kind of content a destination cannot carry. The names are
// what a client is told, so they describe the content and never repeat it.
type Loss string

// The kinds of loss a request can have. The first group changes what the model
// is asked and answers, so strict mode refuses it; the second is a sampling hint
// or a history detail, reported and never refused.
const (
	LossImage          Loss = "images"
	LossAudio          Loss = "audio"
	LossFile           Loss = "documents"
	LossVideo          Loss = "video"
	LossHostedTool     Loss = "hosted tools"
	LossResponseFormat Loss = "response_format"
	LossStop           Loss = "stop sequences"

	LossReasoning Loss = "earlier reasoning"
	LossTopK      Loss = "top_k"
	LossSeed      Loss = "seed"
	LossPenalty   Loss = "frequency or presence penalty"
)

// Required reports whether strict mode refuses a request that loses this kind.
func (l Loss) Required() bool {
	switch l {
	case LossReasoning, LossTopK, LossSeed, LossPenalty:
		return false
	}
	return true
}

// writerDrops is what each writer leaves out of a body even when the model
// behind it could use it. It was measured by writing one request that carries
// every kind to every writer, and a test repeats that measurement, so the table
// cannot drift from the code. A kind a model cannot read is a separate question
// the capability row answers, below.
//
// Claude's reasoning entry is the unsigned case: the writer re-emits a signed
// thinking block and repairClaudeHistory drops only one without a signature.
//
// An image is absent from this table: a writer that cannot place one either
// refuses it (Cursor, ErrImages) or keeps its address as text (Kiro, Ollama),
// and the capability row says whether the model reads it.
var writerDrops = map[string][]Loss{
	FormatOpenAI:      {LossTopK},
	FormatClaude:      {LossAudio, LossReasoning, LossSeed, LossPenalty},
	FormatResponses:   {LossAudio, LossTopK, LossSeed, LossPenalty, LossStop},
	FormatGemini:      {LossHostedTool},
	FormatCloudCode:   {LossHostedTool},
	FormatVertex:      {LossHostedTool},
	FormatOllama:      {LossAudio, LossFile, LossHostedTool},
	FormatKiro:        {LossAudio, LossFile, LossHostedTool, LossReasoning, LossResponseFormat, LossTopK, LossSeed, LossPenalty, LossStop},
	FormatCommandCode: {LossAudio, LossFile, LossHostedTool, LossResponseFormat, LossTopK, LossSeed, LossPenalty, LossStop},
	FormatCursor:      {LossAudio, LossFile, LossHostedTool, LossResponseFormat, LossTopK, LossSeed, LossPenalty, LossStop},
}

// WriterDrops lists what the writer of a format leaves out, for a test and for
// the document that describes it.
func WriterDrops(format string) []Loss { return slices.Clone(writerDrops[format]) }

// Losses lists what a body in the destination format cannot carry from this
// request. It reads the request as the client sent it, before Prepare replaces
// unreadable media with a line of text, because afterwards the loss is no longer
// visible. The list is in name order and holds each kind once.
//
// Only content the client actually sent counts: an unset parameter is not lost.
// A hosted tool is a declaration for the wire it came from, so it is lost on any
// other format.
func Losses(r *Request, client, dest string, c upstream.Capability) []Loss {
	var have []Loss
	add := func(l Loss) {
		if !slices.Contains(have, l) {
			have = append(have, l)
		}
	}
	for _, m := range r.Messages {
		if m.Reasoning != "" && reasoningLost(m, client, dest) {
			add(LossReasoning)
		}
		for _, p := range m.Content {
			switch p.Type {
			case PartImage:
				if !c.ReadsImages() || dest == FormatCursor {
					add(LossImage)
				}
			case PartAudio:
				add(LossAudio)
			case PartFile:
				if isVideo(p.MediaType) {
					add(LossVideo)
				} else {
					add(LossFile)
				}
			}
		}
	}
	for _, t := range r.Tools {
		if len(t.Raw) > 0 {
			add(LossHostedTool)
		}
	}
	p := r.Params
	if len(p.ResponseFormat) > 0 && string(p.ResponseFormat) != "null" {
		add(LossResponseFormat)
	}
	if p.TopK != nil {
		add(LossTopK)
	}
	if p.Seed != nil {
		add(LossSeed)
	}
	if p.FrequencyPenalty != nil || p.PresencePenalty != nil {
		add(LossPenalty)
	}
	if len(p.Stop) > 0 {
		add(LossStop)
	}

	var out []Loss
	for _, l := range have {
		if lost(l, client, dest, c) {
			out = append(out, l)
		}
	}
	slices.SortStableFunc(out, func(a, b Loss) int { return strings.Compare(string(a), string(b)) })
	return out
}

// reasoningLost decides one message's thinking text against one destination.
// Claude re-emits a signed thinking block unchanged and drops only an unsigned
// one; no other client's signature is an Anthropic one.
func reasoningLost(m Message, client, dest string) bool {
	if !slices.Contains(writerDrops[dest], LossReasoning) {
		return false
	}
	if dest == FormatClaude {
		return client != FormatClaude || m.ReasoningSignature == "" && len(m.Thinking) == 0
	}
	return true
}

// lost decides one kind against one destination.
func lost(l Loss, client, dest string, c upstream.Capability) bool {
	switch l {
	case LossImage:
		return true
	case LossAudio:
		return !c.AudioInput || slices.Contains(writerDrops[dest], l)
	case LossFile:
		return !c.PDF || slices.Contains(writerDrops[dest], l)
	case LossVideo:
		return !c.VideoInput || slices.Contains(writerDrops[dest], LossFile)
	case LossHostedTool:
		return !SameToolWire(client, dest) || slices.Contains(writerDrops[dest], l)
	}
	return slices.Contains(writerDrops[dest], l)
}

// Refusable is the part of a loss list strict mode refuses.
func Refusable(losses []Loss) []Loss {
	var out []Loss
	for _, l := range losses {
		if l.Required() {
			out = append(out, l)
		}
	}
	return out
}

// isVideo reports a media type the documents code treats as video.
func isVideo(media string) bool {
	switch media {
	case "video/mp4", "video/webm", "video/quicktime", "video/mpeg":
		return true
	}
	return false
}
