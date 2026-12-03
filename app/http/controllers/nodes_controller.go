package controllers

import (
	"encoding/json"
	"errors"
	nethttp "net/http"
	"net/url"
	"regexp"
	"strconv"
	"strings"

	"github.com/google/uuid"
	contractshttp "github.com/goravel/framework/contracts/http"

	apphttp "rllmx/app/http"
	"rllmx/app/llm/upstream"
	"rllmx/app/platform/text"
	"rllmx/app/store/document"
	"rllmx/app/store/repository"
)

const maxBaseURL = 2048

var prefixPattern = regexp.MustCompile(`^[a-z0-9][a-z0-9-]{0,31}$`)

// Default base URLs a node takes when the client sends none.
var nodeDefaults = map[string]string{
	upstream.NodeTypeOpenAI:    "https://api.openai.com/v1",
	upstream.NodeTypeAnthropic: "https://api.anthropic.com/v1",
	upstream.NodeTypeEmbedding: "https://api.openai.com/v1",
}

// NodesController answers the provider-node routes.
type NodesController struct {
	Registry *upstream.Registry
	DB       func() *repository.Store
	Checker  *Checker
	// Changed drops the routing view, so a new prefix routes at once. Nil is a
	// no-op, as it is in a test that does not read routes.
	Changed func()
}

func (c *NodesController) store() *repository.Store { return storeOf(c.DB) }

type nodeBody struct {
	Name    string `json:"name"`
	Prefix  string `json:"prefix"`
	APIType string `json:"apiType"`
	BaseURL string `json:"baseUrl"`
	Type    string `json:"type"`
}

var (
	nodeAttrs = map[string]string{"baseUrl": "base URL", "apiType": "API type"}
	nodeRules = map[string]any{
		"name":    "bail|required|string|max_bytes:" + strconv.Itoa(maxNameBytes) + "|printable",
		"prefix":  "bail|required|string|regex:" + prefixPattern.String(),
		"apiType": "bail|sometimes|string|max_bytes:16|printable",
		"type":    "bail|sometimes|string|max_bytes:32|printable",
	}
	nodeCreateRules = withRule(nodeRules, "baseUrl", "bail|sometimes|string|max_bytes:"+strconv.Itoa(maxBaseURL)+"|printable")
	nodeUpdateRules = withRule(nodeRules, "baseUrl", "bail|required|string|max_bytes:"+strconv.Itoa(maxBaseURL)+"|printable")
)

// withRule returns m with one rule added, leaving the shared map alone.
func withRule(m map[string]any, field, rule string) map[string]any {
	out := make(map[string]any, len(m)+1)
	for k, v := range m {
		out[k] = v
	}
	out[field] = rule
	return out
}

// nodeView is a node as the dashboard reads it: the data fields at the top.
func nodeView(n repository.Node) map[string]any {
	d := n.Doc()
	out := map[string]any{"id": n.ID, "type": n.Type, "name": n.Name, "createdAt": n.CreatedAt, "updatedAt": n.UpdatedAt}
	for _, k := range []string{"prefix", "apiType", "baseUrl"} {
		if v, ok := d.GetString(k); ok {
			out[k] = v
		}
	}
	return out
}

// List answers GET /api/provider-nodes.
func (c *NodesController) List(ctx contractshttp.Context) contractshttp.Response {
	st := c.store()
	if st == nil {
		return storageDown(ctx)
	}
	nodes, err := st.Nodes().List(ctx.Request().Origin().Context(), "")
	if err != nil {
		return storageDown(ctx)
	}
	out := make([]map[string]any, 0, len(nodes))
	for _, n := range nodes {
		out = append(out, nodeView(n))
	}
	return ctx.Response().Json(nethttp.StatusOK, contractshttp.Json{"nodes": out})
}

// Create answers POST /api/provider-nodes.
func (c *NodesController) Create(ctx contractshttp.Context) contractshttp.Response {
	st := c.store()
	if st == nil {
		return storageDown(ctx)
	}
	var b nodeBody
	if err := bindJSON(ctx, &b); err != nil {
		return flat(ctx, nethttp.StatusBadRequest, "Invalid request body")
	}
	if !apphttp.Check(ctx, &b, nodeCreateRules, nodeAttrs) {
		return nil
	}
	typ := b.Type
	if typ == "" {
		typ = upstream.NodeTypeOpenAI
	}
	var idPrefix string
	switch typ {
	case upstream.NodeTypeOpenAI:
		if b.APIType != "chat" && b.APIType != "responses" {
			return flat(ctx, nethttp.StatusBadRequest, "Invalid OpenAI compatible API type")
		}
		idPrefix = upstream.NodeOpenAIPrefix + b.APIType + "-"
	case upstream.NodeTypeAnthropic:
		idPrefix = upstream.NodeAnthropicPrefix
	case upstream.NodeTypeEmbedding:
		idPrefix = upstream.NodeEmbeddingPrefix
	default:
		return flat(ctx, nethttp.StatusBadRequest, "Invalid provider node type")
	}
	name, prefix, base, msg := c.validate(typ, b, true)
	if msg != "" {
		return flat(ctx, nethttp.StatusBadRequest, msg)
	}

	data := map[string]any{"prefix": prefix, "baseUrl": base}
	if typ == upstream.NodeTypeOpenAI {
		data["apiType"] = b.APIType
	}
	raw, _ := json.Marshal(data)
	node, err := st.Nodes().CreateUnique(ctx.Request().Origin().Context(),
		repository.Node{ID: idPrefix + uuid.NewString(), Type: typ, Name: name, Data: string(raw)}, prefix)
	if err != nil {
		if errors.Is(err, repository.ErrPrefixTaken) {
			return flat(ctx, nethttp.StatusConflict, "Prefix is already used by another node")
		}
		return flat(ctx, nethttp.StatusInternalServerError, "Failed to create provider node")
	}
	c.changed()
	return ctx.Response().Json(nethttp.StatusCreated, contractshttp.Json{"node": nodeView(node)})
}

// Update answers PUT /api/provider-nodes/{id}. The node and the values its
// connections copy from it change in one transaction.
func (c *NodesController) Update(ctx contractshttp.Context) contractshttp.Response {
	st := c.store()
	if st == nil {
		return storageDown(ctx)
	}
	id := ctx.Request().Route("id")
	rc := ctx.Request().Origin().Context()
	node, ok, err := st.Nodes().Get(rc, id)
	if err != nil {
		return storageDown(ctx)
	}
	if !ok {
		return flat(ctx, nethttp.StatusNotFound, "Provider node not found")
	}
	var b nodeBody
	if err := bindJSON(ctx, &b); err != nil {
		return flat(ctx, nethttp.StatusBadRequest, "Invalid request body")
	}
	if !apphttp.Check(ctx, &b, nodeUpdateRules, nodeAttrs) {
		return nil
	}
	if node.Type == upstream.NodeTypeOpenAI && b.APIType != "chat" && b.APIType != "responses" {
		return flat(ctx, nethttp.StatusBadRequest, "Invalid OpenAI compatible API type")
	}
	name, prefix, base, msg := c.validate(node.Type, b, false)
	if msg != "" {
		return flat(ctx, nethttp.StatusBadRequest, msg)
	}

	q := func(s string) string { return document.Encode(s) }
	patch := map[string]string{"name": q(name), "prefix": q(prefix), "baseUrl": q(base)}
	copied := map[string]string{"prefix": q(prefix), "baseUrl": q(base), "nodeName": q(name)}
	if node.Type == upstream.NodeTypeOpenAI {
		patch["apiType"] = q(b.APIType)
		copied["apiType"] = q(b.APIType)
	}
	updated, err := st.Nodes().UpdateCascade(rc, id, patch, copied, prefix)
	if err != nil {
		switch {
		case errors.Is(err, repository.ErrPrefixTaken):
			return flat(ctx, nethttp.StatusConflict, "Prefix is already used by another node")
		case errors.Is(err, repository.ErrNotFound):
			return flat(ctx, nethttp.StatusNotFound, "Provider node not found")
		}
		return flat(ctx, nethttp.StatusInternalServerError, "Failed to update provider node")
	}
	c.changed()
	return ctx.Response().Json(nethttp.StatusOK, contractshttp.Json{"node": nodeView(updated)})
}

// changed drops the routing view after a write, so the next request reads the
// node as stored.
func (c *NodesController) changed() {
	if c.Changed != nil {
		c.Changed()
	}
}

// Delete answers DELETE /api/provider-nodes/{id}: the node, its connections and
// its custom models go together.
func (c *NodesController) Delete(ctx contractshttp.Context) contractshttp.Response {
	st := c.store()
	if st == nil {
		return storageDown(ctx)
	}
	_, err := st.Nodes().DeleteCascade(ctx.Request().Origin().Context(), ctx.Request().Route("id"))
	if err != nil {
		if errors.Is(err, repository.ErrNotFound) {
			return flat(ctx, nethttp.StatusNotFound, "Provider node not found")
		}
		return flat(ctx, nethttp.StatusInternalServerError, "Failed to delete provider node")
	}
	c.changed()
	return ctx.Response().Json(nethttp.StatusOK, contractshttp.Json{"success": true})
}

// validate returns the clean name, prefix and base URL of a node body the rules
// already accepted. What the rules cannot express stays here: a prefix a
// built-in provider owns, and the address's structure.
func (c *NodesController) validate(typ string, b nodeBody, creating bool) (name, prefix, base, msg string) {
	name = strings.TrimSpace(b.Name)
	prefix = strings.TrimSpace(b.Prefix)
	if c.Registry.Reserved(prefix) {
		return "", "", "", "Prefix is reserved for a built-in provider"
	}
	raw := strings.TrimSpace(b.BaseURL)
	if raw == "" && creating {
		raw = nodeDefaults[typ]
	}
	base, msg = cleanBaseURL(typ, raw)
	return name, prefix, base, msg
}

// cleanBaseURL accepts an http or https address with a host and nothing that
// could carry a credential or redirect, and drops the endpoint suffix a user
// pasted so it is not appended twice.
func cleanBaseURL(typ, raw string) (string, string) {
	if len(raw) > maxBaseURL || text.HasControl(raw) {
		return "", "Invalid base URL"
	}
	u, err := url.Parse(raw)
	if err != nil || u.Host == "" || u.Hostname() == "" {
		return "", "Invalid base URL"
	}
	if u.Scheme != "http" && u.Scheme != "https" {
		return "", "Base URL must be http or https"
	}
	if u.User != nil || u.RawQuery != "" || u.ForceQuery || u.Fragment != "" {
		return "", "Base URL cannot hold credentials, a query or a fragment"
	}
	out := strings.TrimRight(u.String(), "/")
	switch typ {
	case upstream.NodeTypeAnthropic:
		out = strings.TrimSuffix(out, "/messages")
	case upstream.NodeTypeEmbedding:
		out = strings.TrimSuffix(out, "/embeddings")
	}
	return out, ""
}
