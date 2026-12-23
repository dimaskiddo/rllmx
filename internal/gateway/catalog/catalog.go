package catalog

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"slices"
	"strings"
	"time"

	"github.com/tidwall/gjson"
	"golang.org/x/sync/errgroup"

	"github.com/dimaskiddo/rllmx/internal/access/identity"
	"github.com/dimaskiddo/rllmx/internal/gateway/account"
	"github.com/dimaskiddo/rllmx/internal/llm/routing"
	"github.com/dimaskiddo/rllmx/internal/llm/upstream"
	"github.com/dimaskiddo/rllmx/internal/platform/cache"
	"github.com/dimaskiddo/rllmx/internal/platform/codec"
	"github.com/dimaskiddo/rllmx/internal/platform/redactor"
	"github.com/dimaskiddo/rllmx/internal/store/repository"
)

const (
	nodeFetchTimeout = 5 * time.Second
	nodeCacheTTL     = 30 * time.Second
	nodeFetchLimit   = 4
)

// Connections lists provider accounts.
type Connections interface {
	List(ctx context.Context, f repository.ConnFilter) ([]repository.Connection, error)
}

// Nodes lists user-defined provider nodes.
type Nodes interface {
	List(ctx context.Context, typ string) ([]repository.Node, error)
}

// Resolver turns a model string into a provider and model.
type Resolver interface {
	Resolve(ctx context.Context, input string) (routing.Target, error)
}

// Loader is the cache's read-through load.
type Loader interface {
	Load(ctx context.Context, g cache.Group, key string, ttl time.Duration, load func(context.Context) ([]byte, error)) ([]byte, error)
}

// NodeFetch asks a node for its own model list. A node type, an address and the
// saved key are all it gets.
type NodeFetch func(ctx context.Context, nodeType, baseURL, key string) ([]Model, error)

// LiveLister reads the models a provider describes with a live list, for the
// providers that have one.
type LiveLister interface {
	HasList(provider string) bool
	Live(ctx context.Context, provider string, conn repository.Connection) ([]string, bool)
}

// maxLiveAsks bounds how many accounts of one provider a listing may ask before
// it settles for the static list.
const maxLiveAsks = 3

// Catalog assembles the lists. It is safe for concurrent use.
type Catalog struct {
	Registry *upstream.Registry
	Caps     *upstream.Capabilities
	Resolver Resolver
	// Combos lists the named routes beside the models; nil lists none.
	Combos Combos
	Conns  Connections
	Nodes  Nodes
	KV     KV
	// Fetch and Cache are optional: without Fetch a node shows only the models
	// it was given; without Cache every request fetches.
	Fetch NodeFetch
	Cache Loader
	// Live adds the ids a provider's own list names beside its built-in ones; nil
	// lists the built-in ones alone.
	Live LiveLister
	Log  redactor.Log
	// Created is the time every entry reports.
	Created int64
}

// hasNoAuth reports whether any provider serves without a credential, so a
// store with no connection still has something to list.
func (c *Catalog) hasNoAuth() bool {
	for _, e := range c.Registry.All() {
		if e.NoAuth {
			return true
		}
	}
	return false
}

// List returns the models the caller can call, in provider order.
func (c *Catalog) List(ctx context.Context, caller identity.Caller) ([]Entry, error) {
	active := true
	conns, err := c.Conns.List(ctx, repository.ConnFilter{IsActive: &active})
	if err != nil {
		return nil, err
	}
	byProvider := map[string][]repository.Connection{}
	for _, cn := range conns {
		if cn.Corrupt || account.Expired(cn) {
			continue
		}
		byProvider[cn.Provider] = append(byProvider[cn.Provider], cn)
	}
	combos, err := c.comboEntries(ctx)
	if err != nil {
		return nil, err
	}
	if len(byProvider) == 0 && len(combos) == 0 && !c.hasNoAuth() {
		return []Entry{}, nil
	}
	custom, err := c.KV.List(ctx, repository.ScopeCustomModels)
	if err != nil {
		return nil, err
	}
	aliases, err := c.KV.List(ctx, repository.ScopeModelAliases)
	if err != nil {
		return nil, err
	}
	synced, err := c.KV.List(ctx, repository.ScopeProviderModels)
	if err != nil {
		return nil, err
	}

	// A combo comes first: a client reads the list in order, and a name it can
	// call should be ahead of the models that name routes through.
	out := combos
	out, err = c.providerEntries(ctx, out, byProvider, custom, aliases, synced)
	if err != nil {
		return nil, err
	}
	out, err = c.nodeEntries(ctx, out, byProvider, custom, aliases)
	if err != nil {
		return nil, err
	}
	return c.visible(ctx, caller, dedupe(out))
}

// providerEntries adds the built-in providers' models to out. synced is the last
// list each provider's scheduled sync saved, keyed by provider id.
func (c *Catalog) providerEntries(ctx context.Context, out []Entry, byProvider map[string][]repository.Connection, custom, aliases, synced map[string]string) ([]Entry, error) {
	for _, e := range c.Registry.All() {
		cs := byProvider[e.ID]
		if len(cs) == 0 {
			if !e.NoAuth {
				continue
			}
			// A provider that needs no credential is served by a virtual account,
			// so its models are offered with nothing connected.
			cs = []repository.Connection{{ID: "noauth", Provider: e.ID, Name: "Public", IsActive: true}}
		}
		names := entryOwners(e)
		off, err := disabledSet(ctx, c.KV, names)
		if err != nil {
			return nil, err
		}
		owner := e.Alias
		if owner == "" {
			owner = e.ID
		}
		if off["*"] {
			continue
		}
		models := AddLive(baseModels(e), syncedModels(synced, e.ID))
		models = c.withLive(ctx, e, models, cs)
		if e.ID == azureProvider {
			models = append(models, pooledDeployments(cs)...)
		}
		out = append(out, c.entries(e.ID, owner, merge(models, names, custom, aliases, off), cs)...)
	}
	return out, nil
}

// syncedModels are the ids the scheduled sync last saved for a provider.
func syncedModels(synced map[string]string, provider string) []string {
	raw, ok := synced[provider]
	if !ok {
		return nil
	}
	return syncedIDs(raw, provider)
}

// withLive adds the ids the provider's live list names that the built-in rows
// lack. The first account that answers decides, since accounts of one provider
// see one list; a provider whose accounts all fail keeps its static rows.
func (c *Catalog) withLive(ctx context.Context, e upstream.Entry, models []Model, conns []repository.Connection) []Model {
	if c.Live == nil || !c.Live.HasList(e.ID) {
		return models
	}
	for i, cn := range conns {
		if i == maxLiveAsks {
			break
		}
		ids, ok := c.Live.Live(ctx, e.ID, cn)
		if !ok {
			continue
		}
		models = AddLive(models, ids)
		break
	}
	return models
}

// azureProvider is the one provider whose connections may each name their own
// deployments, published beside the static list.
const azureProvider = "azure"

// pooledDeployments lists the deployment names a pool connection publishes, so a
// request can name any of them.
func pooledDeployments(conns []repository.Connection) []Model {
	return enabledFrom(conns, "connection", func(psd string) bool {
		return gjson.Get(psd, "deploymentMode").String() == "pool"
	})
}

// enabledFrom is the union, in first-seen order, of the models the connections
// enable, taking a connection only when keep accepts its provider data.
func enabledFrom(conns []repository.Connection, source string, keep func(psd string) bool) []Model {
	var out []Model
	seen := map[string]bool{}
	for _, cn := range conns {
		raw, ok := cn.Doc().GetRaw("providerSpecificData")
		if !ok || (keep != nil && !keep(raw)) {
			continue
		}
		for _, v := range gjson.Get(raw, "enabledModels").Array() {
			if id := v.String(); v.Type == gjson.String && !seen[id] {
				seen[id] = true
				out = append(out, Model{ID: id, Source: source})
			}
		}
	}
	return out
}

// nodeEntries adds the models of the operator's provider nodes to out.
func (c *Catalog) nodeEntries(ctx context.Context, out []Entry, byProvider map[string][]repository.Connection, custom, aliases map[string]string) ([]Entry, error) {
	nodes, err := c.Nodes.List(ctx, "")
	if err != nil {
		return nil, err
	}
	lists, err := c.nodeLists(ctx, nodes, byProvider)
	if err != nil {
		return nil, err
	}
	for i, n := range nodes {
		cs := byProvider[n.ID]
		if len(cs) == 0 || n.Type == upstream.NodeTypeEmbedding {
			continue
		}
		prefix, _ := n.Doc().GetString("prefix")
		names := owners(n.ID, prefix)
		off, err := disabledSet(ctx, c.KV, names)
		if err != nil {
			return nil, err
		}
		owner := prefix
		if owner == "" {
			owner = n.ID
		}
		out = append(out, c.entries(n.ID, owner, merge(lists[i], names, custom, aliases, off), cs)...)
	}
	return out, nil
}

// Get finds one callable model by the id List reports.
func (c *Catalog) Get(ctx context.Context, caller identity.Caller, id string) (Entry, bool, error) {
	list, err := c.List(ctx, caller)
	if err != nil {
		return Entry{}, false, err
	}
	for _, e := range list {
		if e.ID == id {
			return e, true, nil
		}
	}
	return Entry{}, false, nil
}

// entries turns a merged list into entries: chat models only, and only those at
// least one of the provider's connections accepts.
func (c *Catalog) entries(provider, owner string, models []Model, conns []repository.Connection) []Entry {
	out := make([]Entry, 0, len(models))
	for _, m := range models {
		if m.Kind != "" && m.Kind != kindLLM {
			continue
		}
		if !slices.ContainsFunc(conns, func(cn repository.Connection) bool { return account.ModelEnabled(cn, m.ID) }) {
			continue
		}
		// A node has no registry row, so its levels come from the rules.
		spec, _ := c.Registry.Model(provider, m.ID)
		out = append(out, Entry{
			ID: owner + "/" + m.ID, Provider: provider, Model: m.ID, Name: m.Name, OwnedBy: owner, Caps: c.Caps.For(provider, m.ID),
			Levels: c.Caps.Levels(provider, m.ID, spec.Levels),
		})
	}
	return out
}

func dedupe(list []Entry) []Entry {
	seen := make(map[string]bool, len(list))
	out := list[:0]
	for _, e := range list {
		if !seen[e.ID] {
			seen[e.ID] = true
			out = append(out, e)
		}
	}
	return out
}

// nodeLists gives, for each node, the models it was given or reports. Nodes
// with an enabled list use it; the others are asked, a few at a time.
func (c *Catalog) nodeLists(ctx context.Context, nodes []repository.Node, byProvider map[string][]repository.Connection) ([][]Model, error) {
	out := make([][]Model, len(nodes))
	var g errgroup.Group
	g.SetLimit(nodeFetchLimit)
	for i, n := range nodes {
		cs := byProvider[n.ID]
		if len(cs) == 0 || n.Type == upstream.NodeTypeEmbedding {
			continue
		}
		if enabled := enabledModels(cs); len(enabled) > 0 {
			out[i] = enabled
			continue
		}
		if c.Fetch == nil {
			continue
		}
		g.Go(func() error {
			list, err := c.fetch(ctx, n, cs)
			out[i] = list
			return err
		})
	}
	if err := g.Wait(); err != nil {
		return nil, err
	}
	return out, nil
}

// enabledModels is the union of the models the node's connections enable.
func enabledModels(conns []repository.Connection) []Model {
	return enabledFrom(conns, "node", nil)
}

// fetch asks one node, through the cache. A node that fails or answers nothing
// usable contributes an empty list for the same window, so a down node costs
// one wait per window and never fails the list. Only a leaving caller does.
func (c *Catalog) fetch(ctx context.Context, n repository.Node, conns []repository.Connection) ([]Model, error) {
	base, _ := n.Doc().GetString("baseUrl")
	if strings.TrimSpace(base) == "" {
		return nil, nil
	}
	key := ""
	for _, cn := range conns {
		if k, ok := cn.Doc().GetString("apiKey"); ok && k != "" {
			key = k
			break
		}
	}
	load := func(lctx context.Context) ([]byte, error) {
		lctx, cancel := context.WithTimeout(lctx, nodeFetchTimeout)
		defer cancel()
		list, err := c.Fetch(lctx, n.Type, base, key)
		if err != nil {
			if c.Log != nil {
				c.Log.Debugf("catalog: node %s did not list its models", n.ID)
			}
			list = nil
		}
		for i := range list {
			list[i].Source = "node"
		}
		return codec.Marshal(list)
	}
	var raw []byte
	var err error
	if c.Cache == nil {
		raw, err = load(ctx)
	} else {
		sum := sha256.Sum256([]byte(n.ID + "\x00" + base))
		raw, err = c.Cache.Load(ctx, cache.Models, "node:"+hex.EncodeToString(sum[:]), nodeCacheTTL, load)
	}
	if err != nil {
		return nil, err
	}
	var list []Model
	if codec.Unmarshal(raw, &list) != nil {
		return nil, nil
	}
	return list, nil
}

// visible keeps what the caller may call. A key that is not restricted sees
// everything; a restricted one sees the models its list names. The matcher is
// the one a request is checked with, so the list and the routing cannot
// disagree.
func (c *Catalog) visible(ctx context.Context, caller identity.Caller, list []Entry) ([]Entry, error) {
	if !caller.Restricted {
		return list, nil
	}
	allow, err := routing.NewAllow(ctx, c.Resolver, caller.Allow)
	if err != nil {
		return nil, err
	}
	out := make([]Entry, 0, len(list))
	for _, e := range list {
		t := routing.Target{Provider: e.Provider, Model: e.Model}
		if e.Combo != "" {
			t = routing.Target{Combo: e.Combo}
		}
		if allow.Target(t) {
			out = append(out, e)
		}
	}
	return out, nil
}
