package pipeline

import (
	"context"
	"fmt"
	"net/http"
	"slices"
	"strings"
	"sync"
	"time"

	"github.com/dimaskiddo/rllmx/internal/gateway/combo"
	"github.com/dimaskiddo/rllmx/internal/llm/routing"
	"github.com/dimaskiddo/rllmx/internal/llm/translate"

	"github.com/dimaskiddo/rllmx/internal/store/analytics"
)

// panelResult is one panel member's outcome.
type panelResult struct {
	// idx is the member's place in the declared panel, so the judge reads the
	// answers in that order however they arrived.
	idx    int
	member routing.Member
	out    Output
	fail   *accountFail
	text   string
	// spent is what the member used, its failed attempts included.
	spent attemptSpend
}

// fusion runs every member in parallel, takes the first quorum of answers, then
// asks a judge to combine them. One answer re-runs that member with the
// client's own request, so tools and streaming come back intact.
func (c *call) fusion(ctx context.Context, p combo.Policy, order []routing.Member) (Output, *accountFail) {
	if len(order) == 0 {
		return c.fail(http.StatusBadRequest, "invalid_request", "The combo names no model"),
			&accountFail{status: http.StatusBadRequest, class: "invalid_request", text: "The combo names no model"}
	}
	if len(order) == 1 {
		return c.fusionAnswer(ctx, order[0], nil, attemptSpend{})
	}
	// The client's one row carries the whole spend: every panel member's, the
	// ones that failed or were cancelled included, then the one answer the
	// client gets.
	served, spent := c.runPanel(ctx, p, order, panelQuorum(p, len(order)))

	switch len(served) {
	case 0:
		return c.fail(http.StatusServiceUnavailable, "no_account", "All fusion panel models failed"),
			&accountFail{status: http.StatusServiceUnavailable, class: "no_account", text: "All fusion panel models failed"}
	case 1:
		// One answer: re-run that member with the client's own request, so the
		// tools and the stream setting come back.
		return c.fusionAnswer(ctx, served[0].member, nil, spent)
	}

	answers := make([]string, len(served))
	for i, r := range served {
		answers[i] = r.text
	}
	judge := c.judgeMember(ctx, p, order[0])
	return c.fusionAnswer(ctx, judge, appendAnswers(answers), spent)
}

// panelQuorum is how many answers end the wait: the policy's, at least two and
// never more than the panel has.
func panelQuorum(p combo.Policy, members int) int {
	return min(max(p.MinPanel, 2), members)
}

// runPanel asks every member at once and returns the answers that carried text,
// once the quorum is in and the stragglers' grace has passed, or the panel's
// hard limit, with what every member reported. Every member still running is
// cancelled and waited for first, so nothing writes after it returns.
func (c *call) runPanel(ctx context.Context, p combo.Policy, order []routing.Member, quorum int) ([]panelResult, attemptSpend) {
	pctx, cancel := context.WithTimeout(ctx, time.Duration(p.PanelMS)*time.Millisecond)
	defer cancel()
	ch := make(chan panelResult, len(order))
	var wg sync.WaitGroup
	for i, m := range order {
		wg.Add(1)
		go func(idx int, m routing.Member) {
			defer wg.Done()
			sub := c.memberCopy()
			out, fail := sub.member(pctx, m, stripTools)
			text := ""
			if fail == nil {
				text = sub.answerText(out)
			}
			sub.spent.add(sub.row.PromptTokens, sub.row.CompletionTokens, sub.row.Cost)
			ch <- panelResult{idx: idx, member: m, out: out, fail: fail, text: text, spent: sub.spent}
		}(i, m)
	}

	var served []panelResult
	var spent attemptSpend
	var graceTimer *time.Timer
	var grace <-chan time.Time
	defer func() {
		if graceTimer != nil {
			graceTimer.Stop()
		}
	}()
	collected := 0
collect:
	for collected < len(order) {
		select {
		case r := <-ch:
			collected++
			spent.add(r.spent.prompt, r.spent.completion, r.spent.cost)
			if r.fail == nil && r.text != "" {
				served = append(served, r)
				if len(served) >= quorum && grace == nil {
					graceTimer = time.NewTimer(time.Duration(p.StragglerMS) * time.Millisecond)
					grace = graceTimer.C
				}
			}
		case <-grace:
			break collect
		case <-pctx.Done():
			break collect
		}
	}
	cancel() // stragglers stop; every goroutine has its own buffered channel slot
	wg.Wait()
	// Members cancelled at the end have answered into the buffer by now.
	for len(ch) > 0 {
		r := <-ch
		spent.add(r.spent.prompt, r.spent.completion, r.spent.cost)
	}
	return panelInOrder(served), spent
}

// panelInOrder is the panel's answers in declared order, however they arrived.
func panelInOrder(served []panelResult) []panelResult {
	slices.SortStableFunc(served, func(a, b panelResult) int { return a.idx - b.idx })
	return served
}

// fusionAnswer runs the member that answers the client and adds the panel's
// spend to its row, after the member's own counts replaced what the row held.
func (c *call) fusionAnswer(ctx context.Context, m routing.Member, shape func(*translate.Request), spent attemptSpend) (Output, *accountFail) {
	out, fail := c.member(ctx, m, shape)
	// The row names the member that answered, or the one whose failure it is.
	c.row.Provider, c.row.Model = m.Provider, m.Model
	c.row.PromptTokens += spent.prompt
	c.row.CompletionTokens += spent.completion
	c.row.Cost += spent.cost
	if fail != nil {
		return c.upstreamFail(fail), fail
	}
	return out, nil
}

// stripTools asks a panel member for prose only, and never streams to the
// client: the judge, not the panel, answers the client. Tool turns become prose,
// so a panel model keeps the context but cannot call a tool.
func stripTools(req *translate.Request) {
	req.Tools = nil
	req.ToolChoice = nil
	req.Stream = false
	req.Messages = flattenTools(req.Messages)
}

// flattenTools replaces tool calls and results with the words that describe
// them, the way the reference does, because the request no longer carries a
// tool definition.
func flattenTools(in []translate.Message) []translate.Message {
	out := make([]translate.Message, 0, len(in))
	for _, m := range in {
		switch {
		case m.Role == translate.RoleTool:
			out = append(out, translate.Message{
				Role:    translate.RoleAssistant,
				Content: translate.TextPart("[Tool result: " + m.Text() + "]"),
			})
		case m.Role == translate.RoleAssistant && len(m.ToolCalls) > 0:
			names := make([]string, 0, len(m.ToolCalls))
			for _, c := range m.ToolCalls {
				names = append(names, c.Name)
			}
			m.ToolCalls, m.ToolCallID = nil, ""
			m.Content = append(slices.Clone(m.Content), translate.TextPart("[Called tools: "+strings.Join(names, ", ")+"]")...)
			out = append(out, m)
		default:
			out = append(out, m)
		}
	}
	return out
}

// appendAnswers adds the panel's answers as one user turn for the judge, with no
// model attribution: the judge sees the text, not who said it.
func appendAnswers(answers []string) func(*translate.Request) {
	var panel strings.Builder
	for i, a := range answers {
		if i > 0 {
			panel.WriteString("\n\n")
		}
		fmt.Fprintf(&panel, "[Source %d]\n%s", i+1, a)
	}
	question := fmt.Sprintf("You are the JUDGE in a model-fusion panel. %d expert models independently answered the user's most recent request. Their responses are below, anonymized by source.\n\n", len(answers)) +
		"Do NOT mention that multiple models were used, and do NOT refer to the sources. Produce ONE authoritative final answer addressed directly to the user.\n\n" +
		"First, internally analyze the panel along these dimensions: consensus (points most sources agree on — treat as higher-confidence), contradictions (where they disagree — resolve with your own judgment), partial coverage, unique insights only one source surfaced, and blind spots every source missed. Then write the best possible final answer grounded in that analysis — more complete and correct than any single response, with no filler.\n\n" +
		"=== PANEL RESPONSES ===\n" + panel.String() + "\n=== END PANEL RESPONSES ===\n\n" +
		"Now write the final answer to the user's original request."
	return func(req *translate.Request) {
		req.Messages = append(req.Messages, translate.Message{
			Role: translate.RoleUser, Content: translate.TextPart(question),
		})
	}
}

// judgeMember is the model that combines the panel: the policy's judge, else the
// first panel member.
func (c *call) judgeMember(ctx context.Context, p combo.Policy, first routing.Member) routing.Member {
	if p.JudgeModel == "" {
		return first
	}
	if t, err := c.p.d.Resolver.Resolve(ctx, p.JudgeModel); err == nil && t.Combo == "" && t.Provider != "" {
		return routing.Member{Provider: t.Provider, Model: t.Model}
	}
	// The judge does not resolve: the first panel member answers.
	return first
}

// answerText reads a served member's answer back into plain text; a body that
// will not read is not an answer.
func (c *call) answerText(out Output) string {
	if len(out.Body) == 0 {
		return ""
	}
	codec, ok := translate.Lookup(c.format)
	if !ok || c.tctx == nil {
		return ""
	}
	ans, err := codec.ReadResponse(out.Body, c.tctx)
	if err != nil || ans == nil {
		return ""
	}
	return ans.Message.Text()
}

// memberCopy is this request with fresh per-member state and no client stream,
// so panel members run beside each other without sharing mutable state.
func (c *call) memberCopy() *call {
	sub := *c
	sub.row = analytics.Record{
		Time: c.start, RequestID: c.in.RequestID, APIKeyID: c.in.Caller.ID, APIKeyName: c.in.Caller.Name,
		Endpoint: c.in.Path, SourceFormat: c.format,
	}
	// A leaf member reads the request again for itself; a combo named as a
	// member reads the parent's, which nothing in the panel writes.
	sub.body, sub.dest = nil, destination{}
	sub.spent = attemptSpend{}
	sub.comboPath = slices.Clone(c.comboPath)
	sub.cacheKey, sub.errClass, sub.rowStatus = "", "", 0
	sub.attempt = 0
	// A panel member is the same request again: it must not plan a second time.
	sub.in.Internal = true
	sub.open = nil
	sub.clientStream = false
	sub.upStream = false
	sub.cloakedNames = nil
	sub.guard.keep = true
	return &sub
}
