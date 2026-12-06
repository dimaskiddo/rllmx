package switcher

import (
	"strconv"
	"strings"
	"testing"

	"github.com/dimaskiddo/rllmx/internal/llm/translate"
	"github.com/dimaskiddo/rllmx/internal/store/document"
)

func TestReadKeepsOnlyRulesWithinTheirBounds(t *testing.T) {
	long := strings.Repeat("a", MaxNameLen+1)
	row := `{"autoSwitchEnabled":true,"autoSwitchRules":[` +
		`{"model":"opus","target":"sonnet","limit":100},` +
		`{"model":"opus","target":"opus","limit":100},` +
		`{"model":"","target":"sonnet","limit":100},` +
		`{"model":"a","target":"` + long + `","limit":100},` +
		`{"model":"a","target":"b","limit":0},` +
		`{"model":"a","target":"b","limit":100001},` +
		`{"model":" a","target":"b","limit":1},` +
		`{"model":"c","target":"d","limit":100000}]}`
	got := Read(document.From(row))
	if !got.Enabled || len(got.Rules) != 2 || got.Rules[0].Limit != 100 || got.Rules[1].Limit != 100000 {
		t.Fatalf("%+v", got)
	}
}

func TestAnOlderRowWithAWindowStillReadsAsATaskRule(t *testing.T) {
	row := `{"autoSwitchEnabled":true,"autoSwitchRules":[{"model":"a","target":"b","limit":5,"windowSeconds":60,"mode":"window"}]}`
	if got := Read(document.From(row)); len(got.Rules) != 1 || got.Rules[0].Limit != 5 {
		t.Fatalf("%+v", got)
	}
}

func TestReadIsOffAndEmptyUntilSwitchedOn(t *testing.T) {
	for name, row := range map[string]string{
		"nothing":      `{}`,
		"off":          `{"autoSwitchEnabled":false,"autoSwitchRules":[{"model":"a","target":"b","limit":1}]}`,
		"not an array": `{"autoSwitchEnabled":true,"autoSwitchRules":"x"}`,
		"unparsable":   `{"autoSwitchEnabled":true,"autoSwitchRules":[1,2]}`,
	} {
		if got := Read(document.From(row)); len(got.Rules) != 0 {
			t.Errorf("%s: %+v", name, got)
		}
	}
}

func TestReadStopsAtTheRuleCap(t *testing.T) {
	var b strings.Builder
	b.WriteString(`{"autoSwitchEnabled":true,"autoSwitchRules":[`)
	for i := 0; i < MaxRules+5; i++ {
		if i > 0 {
			b.WriteString(",")
		}
		b.WriteString(`{"model":"m` + strconv.Itoa(i) + `","target":"t","limit":1}`)
	}
	b.WriteString(`]}`)
	if got := Read(document.From(b.String())); len(got.Rules) != MaxRules {
		t.Errorf("%d rules", len(got.Rules))
	}
}

func user(text string) translate.Message {
	return translate.Message{Role: translate.RoleUser, Content: translate.TextPart(text)}
}

func assistant() translate.Message {
	return translate.Message{Role: translate.RoleAssistant, ToolCalls: []translate.ToolCall{{Name: "Read"}}}
}

func toolResult() translate.Message {
	return translate.Message{Role: translate.RoleTool, Content: translate.TextPart("out")}
}

func TestTaskStepsCountTheAssistantTurnsSinceTheLastPrompt(t *testing.T) {
	step := []translate.Message{assistant(), toolResult()}
	cat := func(parts ...[]translate.Message) []translate.Message {
		var out []translate.Message
		for _, p := range parts {
			out = append(out, p...)
		}
		return out
	}
	one := []translate.Message{user("fix the bug")}
	for name, tc := range map[string]struct {
		msgs []translate.Message
		want int
	}{
		"the prompt alone":         {one, 0},
		"three steps in":           {cat(one, step, step, step), 3},
		"a new prompt starts over": {cat(one, step, step, step, []translate.Message{user("now the tests")}), 0},
		"steps after the new one":  {cat(one, step, step, []translate.Message{user("now the tests")}, step), 1},
		"a reminder is no prompt":  {cat(one, step, []translate.Message{user("<system-reminder>\nuse the tool\n</system-reminder>")}, step), 2},
		"a returned image is not":  {cat(one, step, []translate.Message{user("[Image from tool result toolu_1]")}, step), 2},
		"an empty user turn":       {cat(one, step, []translate.Message{{Role: translate.RoleUser}}, step), 2},
		"a padded prompt":          {cat(one, step, []translate.Message{user("  \n next \n")}, step), 1},
		"no prompt at all":         {cat(step, step), 2},
		"nothing":                  {nil, 0},
	} {
		if got := TaskSteps(&translate.Request{Messages: tc.msgs}); got != tc.want {
			t.Errorf("%s: %d, want %d", name, got, tc.want)
		}
	}
	if TaskSteps(nil) != 0 {
		t.Error("a nil request had steps")
	}
}
