package pipeline

import (
	"context"

	"github.com/tidwall/gjson"

	"rllmx/app/llm/routing"
	"rllmx/app/llm/translate"
	"rllmx/app/llm/upstream"
	"rllmx/app/store/document"
)

// overrideLevels are the only modes the provider page writes. A stored value
// outside them, an imported "thinking" or "on" for one, is no override.
var overrideLevels = map[string]bool{"none": true, "minimal": true, "low": true, "medium": true, "high": true, "xhigh": true, "max": true}

// providerThinking reads the level the operator fixed for one provider. The
// object is walked rather than indexed so a provider id needs no escaping.
func providerThinking(doc document.Doc, provider string) translate.Thinking {
	raw, ok := doc.GetRaw("providerThinking")
	if !ok {
		return translate.Thinking{}
	}
	var level string
	gjson.Parse(raw).ForEach(func(k, v gjson.Result) bool {
		if k.String() != provider {
			return true
		}
		level = v.Get("mode").String()
		return false
	})
	if !overrideLevels[level] {
		return translate.Thinking{}
	}
	if level == "none" {
		return translate.Thinking{Mode: "none"}
	}
	return translate.Thinking{Mode: "level", Level: level}
}

// thinkingOverride is the provider's fixed level moved into what the
// destination model serves. A settings read that fails is no override: the
// request keeps the thinking it asked for.
func (c *call) thinkingOverride(ctx context.Context, dest destination, levels []string) translate.Thinking {
	if c.p == nil || c.p.d.Settings == nil {
		return translate.Thinking{}
	}
	doc, err := c.p.d.Settings.Effective(ctx)
	if err != nil {
		return translate.Thinking{}
	}
	th := providerThinking(doc, dest.provider)
	if th.Mode == "level" {
		th.Level = translate.ClampLevel(th.Level, levels)
	}
	return th
}

// resolveThinking is the one place a destination's thinking is decided, so a
// single request and a combo member cannot drift apart.
func (c *call) resolveThinking(ctx context.Context, dest destination, t routing.Thinking, caps upstream.Capability, levels []string) translate.Thinking {
	return translate.ResolveThinking(t, c.thinkingOverride(ctx, dest, levels), c.req.Thinking, translate.ModelThinking{}, caps)
}
