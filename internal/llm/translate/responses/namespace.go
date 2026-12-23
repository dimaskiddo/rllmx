package responses

import (
	"crypto/sha256"
	"encoding/hex"
	"strings"

	"github.com/tidwall/gjson"
	"github.com/tidwall/sjson"

	"github.com/dimaskiddo/rllmx/internal/llm/translate"
	"github.com/dimaskiddo/rllmx/internal/platform/codec"
	"github.com/dimaskiddo/rllmx/internal/platform/text"
)

const (
	// defaultNamespace is the one whose tools a model may name bare.
	defaultNamespace = "functions"
	// maxFlatLabel keeps a flat name within the 64 characters a strict wire takes.
	maxFlatLabel = 28
)

// flatName is the one name a namespaced tool has on a wire with no namespaces.
// It depends on the pair alone, so a later turn that no longer declares the tool
// names it the same.
func flatName(ns, name string) string {
	sum := sha256.Sum256([]byte(translate.MustJSON([]string{ns, name})))
	return "ns_" + text.CutBytes(translate.CleanName(name), maxFlatLabel) + "_" + hex.EncodeToString(sum[:12])
}

// readTools puts the declarations on the request. A namespaced tool takes its
// flat name, remembered on c so that the answer gets the namespace back.
func readTools(req *translate.Request, decls []gjson.Result, c *translate.Ctx) error {
	plain := map[string]bool{}
	// echo maps a spelling a model may answer with to a flat name, or to "" when
	// two tools answer to it.
	echo := map[string]string{}
	remember := func(spelling, flat string) {
		if _, dup := echo[spelling]; dup {
			flat = ""
		}
		echo[spelling] = flat
	}
	for _, d := range decls {
		if d.Get("type").String() != "namespace" {
			if tool, ok := readResponsesTool(d); ok {
				if tool.Custom {
					c.CustomTools[tool.Name] = true
				}
				plain[tool.Name] = true
				req.Tools = append(req.Tools, tool)
			}
			continue
		}
		ns := strings.TrimSpace(d.Get("name").String())
		if ns == "" {
			continue
		}
		group, _ := sjson.Delete(d.Raw, "tools")
		for _, member := range d.Get("tools").Array() {
			kind := member.Get("type").String()
			tool, ok := readResponsesTool(member)
			if !ok || kind != "function" && kind != "custom" {
				continue
			}
			name, flat := tool.Name, flatName(ns, tool.Name)
			if seen, dup := c.Namespaces[flat]; dup {
				if seen.Custom != tool.Custom {
					return translate.ErrBadBody
				}
				continue
			}
			c.Namespaces[flat] = translate.NamespacedTool{Namespace: ns, Name: name, Custom: tool.Custom}
			if tool.Custom {
				c.CustomTools[flat] = true
			}
			about := []string{"Namespace: " + ns + "."}
			for _, s := range []string{d.Get("description").String(), tool.Description} {
				if s != "" {
					about = append(about, s)
				}
			}
			tool.Name, tool.Description = flat, strings.Join(about, "\n\n")
			tool.Source, tool.Group = codec.RawMessage(member.Raw), codec.RawMessage(group)
			req.Tools = append(req.Tools, tool)

			remember(ns+"."+name, flat)
			if ns != defaultNamespace {
				flat = ""
			}
			remember(name, flat)
		}
	}
	for spelling, flat := range echo {
		if flat != "" && !plain[spelling] {
			c.Namespaces[spelling] = c.Namespaces[flat]
		}
	}
	return nil
}

// toolAlias is the name a call goes by inside the router. A namespaced call
// takes its flat name; declared is then the name its tool was given.
func toolAlias(c *translate.Ctx, ns, name string, custom bool) (alias, declared string) {
	if ns == "" {
		t, ok := c.Namespaces[name]
		if !ok {
			return name, ""
		}
		ns, name = t.Namespace, t.Name
	}
	alias = flatName(ns, name)
	if _, ok := c.Namespaces[alias]; !ok {
		c.Namespaces[alias] = translate.NamespacedTool{Namespace: ns, Name: name, Custom: custom}
	}
	return alias, name
}

// readToolChoice reads a choice, which names a namespaced tool by its pair.
func readToolChoice(v gjson.Result, c *translate.Ctx) (*translate.ToolChoice, error) {
	if !v.IsObject() || !v.Get("name").Exists() {
		return translate.ReadOpenAIToolChoice(v), nil
	}
	name, ns := v.Get("name").String(), v.Get("namespace").String()
	if ns != "" {
		name = flatName(ns, name)
	}
	t, namespaced := c.Namespaces[name]
	switch {
	case namespaced:
		kind := v.Get("type").String()
		if (kind == "function" || kind == "custom") && (kind == "custom") != t.Custom {
			return nil, translate.ErrBadBody
		}
		name = flatName(t.Namespace, t.Name)
	case ns != "":
		return nil, translate.ErrBadBody
	}
	return &translate.ToolChoice{Mode: "tool", Name: name}, nil
}

// callItem writes one tool call under the name and namespace the client declared.
func callItem(tc translate.ToolCall, id string, c *translate.Ctx) (item translate.Obj, custom bool) {
	name := tc.Name
	custom = tc.Custom || c.CustomTools[name]
	t, namespaced := c.Namespaces[name]
	if namespaced {
		name, custom = t.Name, custom || t.Custom
	}
	item = translate.Obj{"call_id": id, "name": name}
	if custom {
		item["type"], item["input"] = "custom_tool_call", customInput(tc.Arguments)
	} else {
		item["type"], item["arguments"] = "function_call", tc.Arguments
	}
	if namespaced {
		item["namespace"] = t.Namespace
	}
	return item, custom
}

func responsesTools(tools []translate.Tool) []any {
	out := make([]any, 0, len(tools))
	at := map[string]int{}
	members := map[int][]codec.RawMessage{}
	for _, t := range tools {
		switch {
		case len(t.Raw) > 0:
			out = append(out, t.Raw)
		case len(t.Group) > 0:
			i, ok := at[string(t.Group)]
			if !ok {
				i = len(out)
				at[string(t.Group)] = i
				out = append(out, t.Group)
			}
			members[i] = append(members[i], t.Source)
		case len(t.Source) > 0:
			out = append(out, t.Source)
		default:
			params := t.Parameters
			if len(params) == 0 {
				params = codec.RawMessage(`{"type":"object","properties":{}}`)
			}
			out = append(out, translate.Obj{"type": "function", "name": t.Name, "description": t.Description, "parameters": params})
		}
	}
	for i, list := range members {
		group, _ := sjson.SetRawBytes([]byte(out[i].(codec.RawMessage)), "tools", []byte(translate.MustJSON(list)))
		out[i] = codec.RawMessage(group)
	}
	return out
}
