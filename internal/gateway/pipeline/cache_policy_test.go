package pipeline

import (
	"context"
	"errors"
	"strings"
	"sync"
	"testing"

	"github.com/tidwall/gjson"

	"github.com/dimaskiddo/rllmx/internal/llm/routing"
	"github.com/dimaskiddo/rllmx/internal/llm/translate"
	"github.com/dimaskiddo/rllmx/internal/store/repository"
	"github.com/dimaskiddo/rllmx/tests"
)

type meter struct {
	mu      sync.Mutex
	lookups map[string]int
	scores  []float64
}

func (m *meter) Lookup(layer, result string) {
	m.mu.Lock()
	defer m.mu.Unlock()
	if m.lookups == nil {
		m.lookups = map[string]int{}
	}
	m.lookups[layer+"/"+result]++
}
func (m *meter) Similarity(s float64) { m.mu.Lock(); m.scores = append(m.scores, s); m.mu.Unlock() }
func (m *meter) n(k string) int       { m.mu.Lock(); defer m.mu.Unlock(); return m.lookups[k] }

// policyRig is the semantic rig with a policy list in the setting and a meter.
func policyRig(t *testing.T, policies string, steps ...tests.Reply) (*cacheRig, *meter) {
	t.Helper()
	r := semanticRig(t, steps...)
	r.p.d.Settings = tests.Settings{JSON: `{"responseCache":{"enabled":true,"ttlSeconds":600,"maxEntryKb":512,` +
		`"semantic":{"enabled":true,"embeddingModel":"openai/embed","threshold":0.90},"policies":` + policies + `}}`}
	m := &meter{}
	r.p.d.CacheMeter = m
	return r, m
}

func okReplies(n int) []tests.Reply {
	out := make([]tests.Reply, n)
	for i := range out {
		out[i] = tests.Reply{ContentType: "application/json", Body: okJSON}
	}
	return out
}

func TestTheFirstMatchingRuleWinsAndAnEmptyFieldMatchesAll(t *testing.T) {
	list := []CachePolicy{
		{Route: "messages", Mode: modeOff},
		{Route: "chat", Model: "gpt-*", Mode: modeExact},
		{Mode: modeSemantic},
	}
	for _, tc := range []struct {
		route  string
		models []string
		want   int
	}{
		{"messages", []string{"anything"}, 0},
		{"chat", []string{"gpt-5"}, 1},
		{"chat", []string{"claude-x", "openai/gpt-5"}, 2},
		{"gemini", []string{"gemini-2"}, 2},
	} {
		if _, got := firstPolicy(list, tc.route, tc.models...); got != tc.want {
			t.Errorf("%s %v: rule %d, want %d", tc.route, tc.models, got, tc.want)
		}
	}
	if _, got := firstPolicy(list[:2], "gemini", "gemini-2"); got != -1 {
		t.Errorf("no rule covers it, got %d", got)
	}
	if _, got := firstPolicy([]CachePolicy{{Model: "[", Mode: modeOff}}, "chat", "x"); got != -1 {
		t.Errorf("a glob that does not parse matched: %d", got)
	}
}

func TestEveryRuleFieldIsCheckedAtTheWriteAndTheRead(t *testing.T) {
	good := CachePolicy{Route: "chat", Model: "gpt-*", Mode: modeSemantic, Threshold: 0.95, TTLSeconds: 60, Exclude: []string{"tools"}}
	if !ValidCachePolicy(good) {
		t.Fatal("a good rule was refused")
	}
	for name, bad := range map[string]CachePolicy{
		"unknown route":    {Route: "soap", Mode: modeOff},
		"unknown mode":     {Mode: "all"},
		"no mode":          {Route: "chat"},
		"low threshold":    {Mode: modeSemantic, Threshold: 0.5},
		"high threshold":   {Mode: modeSemantic, Threshold: 1},
		"negative ttl":     {Mode: modeExact, TTLSeconds: -1},
		"huge ttl":         {Mode: modeExact, TTLSeconds: 99999999},
		"unknown exclude":  {Mode: modeExact, Exclude: []string{"everything"}},
		"too many exclude": {Mode: modeExact, Exclude: []string{"tools", "tools", "tools", "tools", "tools", "tools"}},
		"a bad glob":       {Mode: modeOff, Model: "["},
		"a long model":     {Mode: modeOff, Model: strings.Repeat("a", 129)},
		"a control char":   {Mode: modeOff, Model: "a\nb"},
	} {
		if ValidCachePolicy(bad) {
			t.Errorf("%s was accepted", name)
		}
	}
	for name, raw := range map[string]string{
		"an unknown field":     `{"enabled":true,"policies":[{"mode":"off","scope":"all"}]}`,
		"a non-object entry":   `{"enabled":true,"policies":["off"]}`,
		"a non-string mode":    `{"enabled":true,"policies":[{"mode":1}]}`,
		"a non-array list":     `{"enabled":true,"policies":{"mode":"off"}}`,
		"a non-number ttl":     `{"enabled":true,"policies":[{"mode":"exact","ttlSeconds":"60"}]}`,
		"a non-string exclude": `{"enabled":true,"policies":[{"mode":"exact","exclude":[1]}]}`,
	} {
		s := projectSettings(raw, true)
		if !s.PoliciesBad || len(s.Policies) != 0 {
			t.Errorf("%s was read: %+v", name, s)
		}
	}
}

func TestAnUnreadablePolicyListServesNothingFromTheCache(t *testing.T) {
	r, m := policyRig(t, `"nonsense"`, okReplies(2)...)
	for i := 0; i < 2; i++ {
		out, _ := r.send(r.use(chatBody))
		if out.Header.Get(CacheHeader) != "" {
			t.Fatalf("a cache the rules could not narrow answered: %v", out.Header)
		}
	}
	if got := len(r.up.Calls()); got != 2 {
		t.Fatalf("%d upstream calls, want 2", got)
	}
	if m.n("exact/bypass") != 2 {
		t.Fatalf("%v", m.lookups)
	}
}

func TestAnOffRuleBypassesTheCacheForItsRouteOnly(t *testing.T) {
	r, m := policyRig(t, `[{"route":"messages","mode":"off"}]`, okReplies(4)...)
	chat := chatBody
	r.send(r.use(chat))
	if out, _ := r.send(r.use(chat)); out.Header.Get(CacheHeader) != "hit" {
		t.Fatalf("a route no rule covers lost its cache: %v", out.Header)
	}
	claude := `{"model":"m","max_tokens":9,"messages":[{"role":"user","content":"hi"}]}`
	for i := 0; i < 2; i++ {
		out, _ := r.send(Input{Path: "/v1/messages", Body: []byte(claude), Cache: "use"})
		if out.Header.Get(CacheHeader) != "" {
			t.Fatalf("a route switched off was cached: %v", out.Header)
		}
	}
	if m.n("exact/bypass") != 2 || m.n("exact/hit") != 1 {
		t.Fatalf("%v", m.lookups)
	}
}

func TestAModelRuleCoversTheModelTheClientAskedFor(t *testing.T) {
	r, _ := policyRig(t, `[{"model":"m","mode":"off"}]`, okReplies(2)...)
	for i := 0; i < 2; i++ {
		if out, _ := r.send(r.use(chatBody)); out.Header.Get(CacheHeader) != "" {
			t.Fatalf("a model whose rule says off was cached: %v", out.Header)
		}
	}
	r2, _ := policyRig(t, `[{"model":"another-*","mode":"off"}]`, okReplies(2)...)
	r2.send(r2.use(chatBody))
	if out, _ := r2.send(r2.use(chatBody)); out.Header.Get(CacheHeader) != "hit" {
		t.Fatalf("a rule for another model switched this one off: %v", out.Header)
	}
}

func TestExactModeTurnsTheSimilarityLayerOffForItsRequests(t *testing.T) {
	r, m := policyRig(t, `[{"mode":"exact"}]`, okReplies(2)...)
	r.send(r.use(`{"model":"m","messages":[{"role":"user","content":"hi"}]}`))
	out, _ := r.send(r.use(`{"model":"m","messages":[{"role":"user","content":"hello"}]}`))
	if out.Header.Get(CacheHeader) != "miss" || out.Header.Get(CacheSimilarity) != "" {
		t.Fatalf("a similar request was answered under an exact rule: %v", out.Header)
	}
	if got := len(r.up.Calls()); got != 2 {
		t.Fatalf("%d upstream calls", got)
	}
	if m.n("semantic/hit") != 0 {
		t.Fatalf("%v", m.lookups)
	}
}

func TestARuleThresholdReplacesTheGlobalOne(t *testing.T) {
	// hi and hello score about 0.99: a threshold of 0.99 refuses it, 0.80 takes it.
	// The rule's ceiling is 0.99, and the pair scores 0.9901, so the two settings
	// that differ are the global 0.90 (takes it) and a rule that needs more than
	// the pair has. A rule between them proves the rule's value is the one used.
	strict, _ := policyRig(t, `[{"mode":"semantic","threshold":0.99}]`, okReplies(2)...)
	strict.p.d.Embed = func(_ context.Context, _, text string) ([]float32, error) {
		if strings.TrimSpace(text) == "hi" {
			return []float32{1, 0}, nil
		}
		return []float32{0.97, 0.24}, nil
	}
	strict.send(strict.use(`{"model":"m","messages":[{"role":"user","content":"hi"}]}`))
	if out, _ := strict.send(strict.use(`{"model":"m","messages":[{"role":"user","content":"hello"}]}`)); out.Header.Get(CacheHeader) != "miss" {
		t.Fatalf("a rule threshold of 0.99 let a 0.99 near-match through: %v", out.Header)
	}
	loose, m := policyRig(t, `[{"mode":"semantic","threshold":0.80}]`, okReplies(1)...)
	loose.send(loose.use(`{"model":"m","messages":[{"role":"user","content":"hi"}]}`))
	out, _ := loose.send(loose.use(`{"model":"m","messages":[{"role":"user","content":"hello"}]}`))
	if out.Header.Get(CacheHeader) != "hit" || out.Header.Get(CacheSimilarity) == "" {
		t.Fatalf("%v", out.Header)
	}
	if len(m.scores) != 1 || m.scores[0] < 0.9 || m.n("semantic/hit") != 1 {
		t.Fatalf("%v %v", m.scores, m.lookups)
	}
}

func TestARuleLifetimeReplacesTheGlobalOne(t *testing.T) {
	r, _ := policyRig(t, `[{"mode":"exact","ttlSeconds":45}]`, okReplies(1)...)
	r.send(r.use(chatBody))
	found := false
	for _, k := range r.store.StoreNamed("memory").Keys("") {
		if strings.HasPrefix(k, "response:") {
			found = true
			if ttl := r.store.StoreNamed("memory").TTL(k).Seconds(); ttl != 45 {
				t.Fatalf("the entry lives %vs, the rule says 45", ttl)
			}
		}
	}
	if !found {
		t.Fatalf("nothing was stored: %v", r.store.StoreNamed("memory").Keys(""))
	}
}

func TestEachExclusionKeepsItsRequestKindOutOfTheCache(t *testing.T) {
	for _, tc := range []struct {
		exclude string
		body    string
	}{
		{"nonzero-temperature", `{"model":"m","temperature":0.7,"messages":[{"role":"user","content":"hi"}]}`},
		{"tools", `{"model":"m","messages":[{"role":"user","content":"hi"}],"tools":[{"type":"function","function":{"name":"f","parameters":{"type":"object"}}}]}`},
		{"attachments", `{"model":"m","messages":[{"role":"user","content":[{"type":"text","text":"hi"},{"type":"image_url","image_url":{"url":"data:image/png;base64,QUJD"}}]}]}`},
		{"tool-results", `{"model":"m","messages":[{"role":"user","content":"hi"},{"role":"assistant","content":null,"tool_calls":[{"id":"c1","type":"function","function":{"name":"f","arguments":"{}"}}]},{"role":"tool","tool_call_id":"c1","content":"ok"}]}`},
		{"thinking", `{"model":"m","reasoning_effort":"high","messages":[{"role":"user","content":"hi"}]}`},
	} {
		r, m := policyRig(t, `[{"mode":"exact","exclude":["`+tc.exclude+`"]}]`, okReplies(2)...)
		for i := 0; i < 2; i++ {
			if out, _ := r.send(r.use(tc.body)); out.Header.Get(CacheHeader) != "" {
				t.Errorf("%s: an excluded request was cached: %v", tc.exclude, out.Header)
			}
		}
		if m.n("exact/bypass") != 2 {
			t.Errorf("%s: %v", tc.exclude, m.lookups)
		}
	}
	// The same bodies are cached when the rule excludes something else.
	r, _ := policyRig(t, `[{"mode":"exact","exclude":["tools"]}]`, okReplies(1)...)
	r.send(r.use(chatBody))
	if out, _ := r.send(r.use(chatBody)); out.Header.Get(CacheHeader) != "hit" {
		t.Fatalf("a request with none of the excluded kinds was not cached: %v", out.Header)
	}
}

func TestTheRequestKindsAreReadFromTheHubRequest(t *testing.T) {
	zero, one := 0.0, 0.7
	for name, tc := range map[string]struct {
		kind string
		req  *translate.Request
		want bool
	}{
		"temperature zero":    {"nonzero-temperature", &translate.Request{Params: translate.Params{Temperature: &zero}}, false},
		"temperature unset":   {"nonzero-temperature", &translate.Request{}, false},
		"temperature set":     {"nonzero-temperature", &translate.Request{Params: translate.Params{Temperature: &one}}, true},
		"a tool":              {"tools", &translate.Request{Tools: []translate.Tool{{Name: "f"}}}, true},
		"no tool":             {"tools", &translate.Request{}, false},
		"thinking off":        {"thinking", &translate.Request{Thinking: translate.Thinking{Mode: "none"}}, false},
		"thinking on":         {"thinking", &translate.Request{Thinking: translate.Thinking{Mode: "level", Level: "high"}}, true},
		"a text-only message": {"attachments", &translate.Request{Messages: []translate.Message{{Content: translate.TextPart("x")}}}, false},
	} {
		if got := requestIs(tc.kind, tc.req); got != tc.want {
			t.Errorf("%s: %v, want %v", name, got, tc.want)
		}
	}
}

// The similarity layer matches the last user text, so a conversation whose
// meaning sits elsewhere must never be answered by another's.
func TestTwoRequestsWithTheSameSentenceAndDifferentContextDoNotShareAnAnswer(t *testing.T) {
	r, m := policyRig(t, `[]`, okReplies(4)...)
	withResult := func(result string) string {
		return `{"model":"m","messages":[{"role":"user","content":"hi"},` +
			`{"role":"assistant","content":null,"tool_calls":[{"id":"c1","type":"function","function":{"name":"f","arguments":"{}"}}]},` +
			`{"role":"tool","tool_call_id":"c1","content":"` + result + `"},{"role":"user","content":"hello"}]}`
	}
	r.send(r.use(withResult("file A holds the secret")))
	out, _ := r.send(r.use(withResult("file B holds nothing")))
	if out.Header.Get(CacheHeader) == "hit" {
		t.Fatalf("a different tool result was answered from the cache: %v", out.Header)
	}
	for _, sys := range []string{"be brief", "be verbose"} {
		r.send(r.use(`{"model":"m","messages":[{"role":"system","content":"` + sys + `"},{"role":"user","content":"hi"}]}`))
	}
	if m.n("semantic/hit") != 0 {
		t.Fatalf("%v", m.lookups)
	}
}

// A short conversation (three messages, under the size gate) can still hold a
// tool result or an attachment, and the sentence it ends on is the only thing
// the similarity layer compares.
func TestASimilarSentenceBehindADifferentAttachmentOrResultIsAMiss(t *testing.T) {
	image := func(data string) string {
		return `{"model":"m","messages":[{"role":"user","content":[{"type":"text","text":"%s"},{"type":"image_url","image_url":{"url":"data:image/png;base64,` + data + `"}}]}]}`
	}
	r, m := policyRig(t, `[]`, okReplies(3)...)
	r.send(r.use(strings.Replace(image("QUJD"), "%s", "hi", 1)))
	out, _ := r.send(r.use(strings.Replace(image("WFla"), "%s", "hello", 1)))
	if out.Header.Get(CacheHeader) == "hit" || out.Header.Get(CacheSimilarity) != "" {
		t.Fatalf("a different picture was answered from a similar sentence: %v", out.Header)
	}
	result := func(res, ask string) string {
		return `{"model":"m","messages":[{"role":"assistant","content":null,"tool_calls":[{"id":"c1","type":"function","function":{"name":"f","arguments":"{}"}}]},` +
			`{"role":"tool","tool_call_id":"c1","content":"` + res + `"},{"role":"user","content":"` + ask + `"}]}`
	}
	r2, m2 := policyRig(t, `[]`, okReplies(3)...)
	r2.send(r2.use(result("file A", "hi")))
	if out, _ := r2.send(r2.use(result("file B", "hello"))); out.Header.Get(CacheHeader) == "hit" {
		t.Fatalf("a different tool result was answered from a similar sentence: %v", out.Header)
	}
	if m.n("semantic/hit") != 0 || m2.n("semantic/hit") != 0 {
		t.Fatalf("%v %v", m.lookups, m2.lookups)
	}
}

func TestADifferentThinkingLevelNeverSharesAnEntry(t *testing.T) {
	r, _ := policyRig(t, `[]`, okReplies(3)...)
	body := func(level string) string {
		return `{"model":"m","reasoning_effort":"` + level + `","messages":[{"role":"user","content":"hi"}]}`
	}
	r.send(r.use(body("low")))
	if out, _ := r.send(r.use(body("high"))); out.Header.Get(CacheHeader) == "hit" {
		t.Fatalf("a different reasoning level hit: %v", out.Header)
	}
	similar := func(level string) string {
		return `{"model":"m","reasoning_effort":"` + level + `","messages":[{"role":"user","content":"hello"}]}`
	}
	if out, _ := r.send(r.use(similar("medium"))); out.Header.Get(CacheSimilarity) != "" {
		t.Fatalf("a similar request at another level hit semantically: %v", out.Header)
	}
}

func TestTwoKeysNeverShareAnEntryAndAnAnonymousCallerNeverReachesTheCache(t *testing.T) {
	r, m := policyRig(t, `[]`, okReplies(3)...)
	r.flags.on["key-2"] = true
	first, _ := r.send(Input{Body: []byte(chatBody), Cache: "use"})
	if first.Header.Get(CacheHeader) != "miss" {
		t.Fatalf("%v", first.Header)
	}
	other := Input{Body: []byte(chatBody), Cache: "use"}
	other.Caller.ID = "key-2"
	other.Caller.Name = "other"
	if out, _ := r.send(other); out.Header.Get(CacheHeader) == "hit" {
		t.Fatalf("a second key read the first key's answer: %v", out.Header)
	}
	// A key that has stored nothing of its own, asking something close to what
	// another key stored, gets no answer from the other key's entry.
	r.flags.on["key-3"] = true
	similar := Input{Body: []byte(`{"model":"m","messages":[{"role":"user","content":"hello"}]}`), Cache: "use"}
	similar.Caller.ID = "key-3"
	similar.Caller.Name = "third"
	if out, _ := r.send(similar); out.Header.Get(CacheSimilarity) != "" || out.Header.Get(CacheHeader) == "hit" {
		t.Fatalf("a similar request crossed keys: %v", out.Header)
	}
	anon := Input{Body: []byte(chatBody), Cache: "use"}
	anon.Caller.Anonymous = true
	if out, _ := r.send(anon); out.Header.Get(CacheHeader) != "" {
		t.Fatalf("an anonymous caller reached the cache: %v", out.Header)
	}
	if m.n("exact/hit") != 0 {
		t.Fatalf("%v", m.lookups)
	}
}

func TestTheBypassHeaderStillWinsOverEveryRule(t *testing.T) {
	r, m := policyRig(t, `[{"mode":"semantic"}]`, okReplies(2)...)
	r.send(r.use(chatBody))
	in := r.use(chatBody)
	in.Cache = "bypass"
	if out, _ := r.send(in); out.Header.Get(CacheHeader) != "" {
		t.Fatalf("a bypassed request touched the cache: %v", out.Header)
	}
	if m.n("exact/hit") != 0 {
		t.Fatalf("%v", m.lookups)
	}
}

func TestThePolicyHeaderNamesTheRulePositionAndNothingElse(t *testing.T) {
	r, _ := policyRig(t, `[{"route":"gemini","mode":"off"},{"model":"m","mode":"exact"}]`, okReplies(1)...)
	first, _ := r.send(r.use(chatBody))
	second, _ := r.send(r.use(chatBody))
	for _, out := range []Output{first, second} {
		if got := out.Header.Get(CachePolicyHeader); got != "1" {
			t.Fatalf("policy header %q, want 1: %v", got, out.Header)
		}
	}
	none, _ := policyRig(t, `[]`, okReplies(1)...)
	out, _ := none.send(none.use(chatBody))
	if out.Header.Get(CachePolicyHeader) != "" {
		t.Fatalf("a request no rule covered named one: %v", out.Header)
	}
}

func TestTheMeterCountsExactAndSemanticOutcomesAndNeverAnUncachedRequest(t *testing.T) {
	r, m := policyRig(t, `[]`, okReplies(1)...)
	r.send(r.use(`{"model":"m","messages":[{"role":"user","content":"hi"}]}`))
	r.send(r.use(`{"model":"m","messages":[{"role":"user","content":"hi"}]}`))
	r.send(r.use(`{"model":"m","messages":[{"role":"user","content":"hello"}]}`))
	if m.n("semantic/miss") != 1 || m.n("exact/hit") != 1 || m.n("semantic/hit") != 1 {
		t.Fatalf("%v", m.lookups)
	}
	plain, pm := policyRig(t, `[]`, okReplies(1)...)
	plain.send(Input{Body: []byte(chatBody)})
	if len(pm.lookups) != 0 {
		t.Fatalf("a request that never asked for the cache was counted: %v", pm.lookups)
	}
}

func TestThePolicyCodePathNeverReadsTheRequestText(t *testing.T) {
	const marker = "POLICYPROBETEXT"
	r, _ := policyRig(t, `[{"mode":"exact","exclude":["tools"]}]`, okReplies(1)...)
	r.send(r.use(`{"model":"m","messages":[{"role":"user","content":"` + marker + `"}]}`))
	for _, k := range r.store.StoreNamed("memory").Keys("") {
		if strings.Contains(k, marker) {
			t.Fatalf("a cache key holds the request text: %s", k)
		}
	}
	var _ = gjson.Result{}
	var _ = errors.New
	var _ = context.Background
}

// A combo member that misses leaves its key behind; the next member, whose rule
// says off, must not store its answer under that key.
func TestAnOffRuleOnALaterComboMemberStoresNothingUnderTheEarlierMembersKey(t *testing.T) {
	r, _ := policyRig(t, `[{"model":"forced/fm","mode":"off"}]`,
		tests.Reply{Status: 500, Body: `{"error":{"message":"bad"}}`},
		tests.Reply{ContentType: "application/json", Body: okJSON},
		tests.Reply{ContentType: "application/json", Body: okJSON})
	r.p.d.Resolver = &routing.Resolver{Registry: r.p.d.Registry, Snapshot: routing.NewSnapshot(source{
		combos:       []string{"chain"},
		comboMembers: []repository.Combo{{Name: "chain", Models: []string{"wire/short", "forced/fm"}}},
	}, nil)}
	r.conn("wire", "k3")
	r.conn("forced", "k1")

	if out, _ := r.send(r.use(comboAsk)); out.Status != 200 {
		t.Fatalf("%d %s", out.Status, out.Body)
	}
	if out, _ := r.send(r.use(comboAsk)); out.Header.Get(CacheHeader) == "hit" {
		t.Fatalf("an answer from a member whose rule says off was served from the cache: %v", out.Header)
	}
}
