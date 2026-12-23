package upstream

import (
	"net/http"
	"reflect"
	"strings"
	"testing"
	"testing/fstest"

	"github.com/dimaskiddo/rllmx/internal/platform/network"
)

func mapFile(body string) *fstest.MapFile { return &fstest.MapFile{Data: []byte(body)} }

func entry(id, extra string) string {
	return `{"id":"` + id + `","category":"apikey","transport":{"baseUrl":"https://x.example/v1"},"models":[]` + extra + `}`
}

func TestTheEmbeddedDataLoads(t *testing.T) {
	reg, err := Default()
	if err != nil {
		t.Fatal(err)
	}
	for _, id := range []string{"anthropic", "openai", "codex", "claude", "gemini", "deepseek", "openrouter", "github", "grok-cli"} {
		if _, ok := reg.ByID(id); !ok {
			t.Errorf("seed provider %q is missing", id)
		}
	}
	if len(reg.All()) < 9 {
		t.Fatalf("%d providers", len(reg.All()))
	}
}

func TestAliasesResolveToTheCanonicalID(t *testing.T) {
	reg, err := Default()
	if err != nil {
		t.Fatal(err)
	}
	for token, want := range map[string]string{
		"cc": "claude", "cx": "codex", "gh": "github", "ds": "deepseek", "gcli": "grok-cli", "gb": "grok-cli", "grok-build": "grok-cli",
		"claude": "claude", "el": "elevenlabs", "xmtp": "xiaomi-tokenplan",
		"ocg": "opencode-go", "opencode-go": "opencode-go", "aai": "assemblyai", "bfl": "black-forest-labs",
		"fal": "fal-ai", "hf": "huggingface", "nb": "nanobanana", "uc": "uc-web", "veo-free": "veoaifree-web",
		"stability": "stability-ai", "pa": "perplexity-agent", "cg": "chatgpt-web", "drex": "nace",
	} {
		if got, ok := reg.Resolve(token); !ok || got != want {
			t.Errorf("Resolve(%q) = %q %v, want %q", token, got, ok, want)
		}
	}
	if _, ok := reg.Resolve("nothing-like-this"); ok {
		t.Fatal("an unknown name resolved")
	}
}

// A provider's badge token is the one it routes by, so a rename must leave the
// old spelling resolvable: stored aliases and combos use it.
func TestAnAliasChangeKeepsTheOldTokenResolvable(t *testing.T) {
	reg, err := Default()
	if err != nil {
		t.Fatal(err)
	}
	for token, want := range map[string]string{
		"deepseek-web": "deepseek-web", "ds-web": "deepseek-web",
		"tokenrouter": "tokenrouter", "tr": "tokenrouter",
		"brave": "brave-search", "brave-search": "brave-search",
		"uc": "uc-web", "uc-web": "uc-web",
		"veo-free": "veoaifree-web", "veoaifree-web": "veoaifree-web",
	} {
		if got, ok := reg.Resolve(token); !ok || got != want {
			t.Errorf("Resolve(%q) = %q %v, want %q", token, got, ok, want)
		}
	}
}

func TestReservedCoversIDsAliasesAndLocalNames(t *testing.T) {
	reg, _ := Default()
	for _, name := range []string{"openai", "cx", "polly", "xiaomi-tokenplan"} {
		if !reg.Reserved(name) {
			t.Errorf("%q is not reserved", name)
		}
	}
	if reg.Reserved("my-own-node") {
		t.Fatal("a free name is reserved")
	}
}

func TestModelsAreACopy(t *testing.T) {
	reg, _ := Default()
	list := reg.Models("openai")
	if len(list) == 0 {
		t.Fatalf("models %d", len(list))
	}
	list[0].ID = "changed"
	if reg.Models("openai")[0].ID == "changed" {
		t.Fatal("the caller can edit the registry")
	}
	if reg.Models("unknown") != nil {
		t.Fatal("an unknown provider has models")
	}
}

func TestTheLoaderRefusesBrokenData(t *testing.T) {
	cases := map[string]struct {
		files map[string]string
		want  string
	}{
		"duplicate alias": {map[string]string{
			"data/a.json": entry("a", `,"alias":"same"`),
			"data/b.json": entry("b", `,"alias":"same"`),
		}, "already used"},
		"alias is another id": {map[string]string{
			"data/a.json": entry("a", ""),
			"data/b.json": entry("b", `,"alias":"a"`),
		}, "already used"},
		"local name taken": {map[string]string{
			"data/a.json": entry("a", `,"alias":"polly"`),
		}, "reserved"},
		"file name differs from id":       {map[string]string{"data/x.json": entry("y", "")}, "file name"},
		"unknown field":                   {map[string]string{"data/a.json": entry("a", `,"colour":"red"`)}, "unknown field"},
		"unknown category":                {map[string]string{"data/a.json": strings.Replace(entry("a", ""), "apikey", "magic", 1)}, "category"},
		"unknown format":                  {map[string]string{"data/a.json": strings.Replace(entry("a", ""), `"baseUrl"`, `"format":"smoke","baseUrl"`, 1)}, "format"},
		"unknown executor":                {map[string]string{"data/a.json": entry("a", `,"executor":"mystery"`)}, "executor"},
		"no-auth with a credential block": {map[string]string{"data/a.json": `{"id":"a","category":"free","noAuth":true,"transport":{"baseUrl":"https://x.example/v1"},"auth":{"scheme":"bearer","header":"Authorization"},"models":[]}`}, "no-auth"},
		"duplicate model":                 {map[string]string{"data/a.json": strings.Replace(entry("a", ""), `"models":[]`, `"models":[{"id":"m"},{"id":"m"}]`, 1)}, "duplicate model"},
		"bad id":                          {map[string]string{"data/A_B.json": entry("A_B", "")}, "id must be"},
		"two values":                      {map[string]string{"data/a.json": entry("a", "") + entry("a", "")}, "more than one"},
		"missing base url":                {map[string]string{"data/a.json": `{"id":"a","category":"apikey","transport":{},"models":[]}`}, "baseUrl"},
		"base urls repeat a host":         {map[string]string{"data/a.json": `{"id":"a","category":"apikey","executor":"kiro","transport":{"baseUrls":["https://q.a.example/x","https://q.a.example/y"]},"models":[]}`}, "repeats a host"},
		"a base urls entry is plain http": {map[string]string{"data/a.json": `{"id":"a","category":"apikey","executor":"kiro","transport":{"baseUrls":["http://q.a.example/x"]},"models":[]}`}, "plain https"},
		"a base urls entry holds a query": {map[string]string{"data/a.json": `{"id":"a","category":"apikey","executor":"kiro","transport":{"baseUrls":["https://q.a.example/x?b=1"]},"models":[]}`}, "plain https"},
		"too many base urls":              {map[string]string{"data/a.json": `{"id":"a","category":"apikey","executor":"kiro","transport":{"baseUrls":["https://a.example","https://b.example","https://c.example","https://d.example","https://e.example"]},"models":[]}`}, "too many"},
		"a region that is not one":        {map[string]string{"data/a.json": `{"id":"a","category":"apikey","executor":"bedrock","transport":{"region":"evil.com/x"},"models":[]}`}, "AWS region"},
		"a user agent with a newline":     {map[string]string{"data/a.json": entry("a", `,"userAgent":"node\nX-Evil: 1"`)}, "userAgent"},
		"an oversized user agent":         {map[string]string{"data/a.json": entry("a", `,"userAgent":"`+strings.Repeat("a", 8193)+`"`)}, "userAgent"},
	}
	for name, c := range cases {
		t.Run(name, func(t *testing.T) {
			fsys := fstest.MapFS{}
			for path, body := range c.files {
				fsys[path] = mapFile(body)
			}
			_, err := Load(fsys, "data")
			if err == nil || !strings.Contains(err.Error(), c.want) {
				t.Fatalf("err %v, want %q", err, c.want)
			}
		})
	}
}

func TestTheLoaderErrorNamesNoFileContent(t *testing.T) {
	secret := "sk-very-secret-value"
	_, err := Load(fstest.MapFS{"data/a.json": mapFile(`{"id":"a","category":"apikey","` + secret + `":1}`)}, "data")
	if err == nil {
		t.Fatal("expected an error")
	}
	if strings.Contains(err.Error(), secret) {
		t.Fatalf("the error repeats file content: %v", err)
	}
}

// The free lane is served without a credential, so the shipped table has to say
// so; a provider that needs a login does not.
func TestOnlyTheFreeLaneNeedsNoCredential(t *testing.T) {
	reg, err := Default()
	if err != nil {
		t.Fatal(err)
	}
	free, ok := reg.ByID("opencode")
	if !ok || !free.NoAuth {
		t.Fatal("opencode is not marked as needing no credential")
	}
	for _, id := range []string{"gemini-cli", "kiro", "freebuff"} {
		e, ok := reg.ByID(id)
		if !ok {
			t.Fatalf("%s is missing", id)
		}
		if e.NoAuth {
			t.Errorf("%s needs a login but is marked no-auth", id)
		}
	}
}

func TestTheLoaderNeedsAtLeastOneFile(t *testing.T) {
	if _, err := Load(fstest.MapFS{}, "data"); err != ErrNoProviders {
		t.Fatalf("err %v", err)
	}
}

func TestAnOversizedFileIsRefused(t *testing.T) {
	big := entry("a", "") + strings.Repeat(" ", maxFileBytes)
	if _, err := Load(fstest.MapFS{"data/a.json": mapFile(big)}, "data"); err == nil || !strings.Contains(err.Error(), "over") {
		t.Fatalf("err %v", err)
	}
}

func TestDefaultsAreFilledIn(t *testing.T) {
	reg, err := Load(fstest.MapFS{"data/a.json": mapFile(entry("a", ""))}, "data")
	if err != nil {
		t.Fatal(err)
	}
	e, _ := reg.ByID("a")
	if e.Executor != ExecutorDefault || e.Transport.Format != FormatOpenAI || e.Display.Name != "a" {
		t.Fatalf("%+v", e)
	}
}

func withAuth(auth string) map[string]string {
	return map[string]string{"data/a.json": `{"id":"a","category":"apikey","transport":{"baseUrl":"https://x.example/v1/chat/completions"},"models":[],"auth":` + auth + `}`}
}

func TestTheLoaderRefusesABadAuthBlock(t *testing.T) {
	cases := map[string]struct{ auth, want string }{
		"unknown scheme":          {`{"scheme":"magic","header":"X-Key"}`, "scheme"},
		"no header":               {`{"scheme":"bearer"}`, "header"},
		"bad header name":         {`{"scheme":"raw","header":"X Key"}`, "header"},
		"reserved header":         {`{"scheme":"raw","header":"Cookie"}`, "reserved"},
		"credential in headers":   {`{"scheme":"raw","header":"X-Key","headers":{"Authorization":"x"}}`, "credential or framing"},
		"cookie in headers":       {`{"scheme":"raw","header":"X-Key","headers":{"cookie":"x"}}`, "credential or framing"},
		"key header repeated":     {`{"scheme":"raw","header":"X-Key","headers":{"x-key":"x"}}`, "credential or framing"},
		"control in value":        {`{"scheme":"raw","header":"X-Key","headers":{"X-A":"a\u0085b"}}`, "value"},
		"bad static name":         {`{"scheme":"raw","header":"X-Key","headers":{"X_A":"a"}}`, "name"},
		"bad status":              {`{"scheme":"raw","header":"X-Key","badKey":[200]}`, "400-599"},
		"url on another host":     {`{"scheme":"bearer","header":"Authorization","validateUrl":"https://evil.example/models"}`, "another host"},
		"url with credentials":    {`{"scheme":"bearer","header":"Authorization","validateUrl":"https://u:p@x.example/models"}`, "plain http"},
		"url with a query":        {`{"scheme":"bearer","header":"Authorization","validateUrl":"https://x.example/models?key=1"}`, "plain http"},
		"url with another scheme": {`{"scheme":"bearer","header":"Authorization","validateUrl":"ftp://x.example/models"}`, "plain http"},
		"unknown field":           {`{"scheme":"bearer","header":"Authorization","secret":"x"}`, "unknown field"},
	}
	for name, c := range cases {
		t.Run(name, func(t *testing.T) {
			fsys := fstest.MapFS{}
			for p, body := range withAuth(c.auth) {
				fsys[p] = mapFile(body)
			}
			_, err := Load(fsys, "data")
			if err == nil || !strings.Contains(err.Error(), c.want) {
				t.Fatalf("err %v, want %q", err, c.want)
			}
		})
	}
}

func TestAnAuthorizationBearerHeaderIsAllowed(t *testing.T) {
	fsys := fstest.MapFS{}
	for p, body := range withAuth(`{"scheme":"bearer","header":"Authorization"}`) {
		fsys[p] = mapFile(body)
	}
	if _, err := Load(fsys, "data"); err != nil {
		t.Fatal(err)
	}
}

func TestProbeURLAndBadKeyStatuses(t *testing.T) {
	for base, want := range map[string]string{
		"https://x.example/v1/chat/completions": "https://x.example/v1/models",
		"https://x.example/v1/messages":         "https://x.example/v1/models",
		"https://x.example/v1/responses":        "https://x.example/v1/models",
		"https://x.example/v1":                  "https://x.example/v1/models",
		"https://x.example/v1/":                 "https://x.example/v1/models",
		"https://x.example":                     "https://x.example/models",
	} {
		if got := (Entry{Transport: Transport{BaseURL: base}}).ProbeURL(); got != want {
			t.Errorf("%s: %q, want %q", base, got, want)
		}
	}
	custom := Entry{Transport: Transport{BaseURL: "https://x.example/v1"}, Auth: &Auth{ValidateURL: "https://x.example/ping"}}
	if custom.ProbeURL() != "https://x.example/ping" {
		t.Fatal(custom.ProbeURL())
	}
	def := &Auth{}
	if !def.BadKeyStatus(401) || !def.BadKeyStatus(403) || def.BadKeyStatus(400) || def.BadKeyStatus(500) {
		t.Fatal("the default bad-key set is 401 and 403")
	}
	xai := &Auth{BadKey: []int{400}}
	if !xai.BadKeyStatus(400) || xai.BadKeyStatus(401) {
		t.Fatal("a listed set replaces the default")
	}
}

func TestTheSeedProvidersHaveTheAuthTheirKindNeeds(t *testing.T) {
	reg, _ := Default()
	for _, id := range []string{"anthropic", "openai", "deepseek", "openrouter", "gemini"} {
		e, _ := reg.ByID(id)
		if e.Auth == nil || e.ProbeURL() == "" {
			t.Errorf("%s cannot be checked", id)
		}
	}
	for _, id := range []string{"claude", "codex", "github", "grok-cli"} {
		if e, _ := reg.ByID(id); e.Auth != nil {
			t.Errorf("%s is an OAuth provider and must not carry a key check", id)
		}
	}
}

// The declared user agent is what a call to the provider carries: a value, no
// header at all, or nothing declared so the fallback stands. A call that already
// names a user agent, in any case, or a client keeps what it has.
func TestApplyUserAgentWritesTheDeclaredValueTheOmissionOrTheFallback(t *testing.T) {
	const edge = "Edge/1"
	for _, tc := range []struct {
		name     string
		declared string
		fallback string
		in       map[string]string
		want     map[string]string
	}{
		{"declared", "Bun/1.4.4", edge, nil, map[string]string{"User-Agent": "Bun/1.4.4"}},
		{"none is an empty value, so the request leaves it out", UserAgentNone, edge, nil, map[string]string{"User-Agent": ""}},
		{"undeclared takes the fallback", "", edge, nil, map[string]string{"User-Agent": edge}},
		{"undeclared with no fallback writes nothing", "", "", nil, map[string]string{}},
		{"a name in another case is kept", "Bun/1.4.4", edge, map[string]string{"user-agent": "mine"}, map[string]string{"user-agent": "mine"}},
		{"a client identity is kept without a user agent", "Bun/1.4.4", edge, map[string]string{"Originator": "x"}, map[string]string{"Originator": "x"}},
	} {
		h := map[string]string{}
		for k, v := range tc.in {
			h[k] = v
		}
		ApplyUserAgent(h, tc.declared, tc.fallback)
		if !reflect.DeepEqual(h, tc.want) {
			t.Errorf("%s: %v, want %v", tc.name, h, tc.want)
		}
	}

	// The same rule on a header set.
	hh := http.Header{}
	ApplyUserAgentHeader(hh, UserAgentNone, "Edge/1")
	if v, ok := hh["User-Agent"]; !ok || len(v) != 1 || v[0] != "" {
		t.Fatalf("none was not written as an empty value: %v", hh)
	}
	hh = http.Header{"User-Agent": {"mine"}}
	ApplyUserAgentHeader(hh, "Bun/1.4.4", "Edge/1")
	if hh.Get("User-Agent") != "mine" {
		t.Fatalf("a named user agent was replaced: %v", hh)
	}
}

// The clients that name themselves do it with their own product, never with
// this router's name.
func TestNoProviderNamesThisRouterOnTheWire(t *testing.T) {
	reg, err := Default()
	if err != nil {
		t.Fatal(err)
	}
	for _, e := range reg.All() {
		sets := []map[string]string{e.Transport.Headers}
		if e.Auth != nil {
			sets = append(sets, e.Auth.Headers)
		}
		if e.OAuth != nil {
			sets = append(sets, e.OAuth.Headers, e.OAuth.Identity, e.OAuth.CallHeaders)
		}
		for _, set := range sets {
			for name, value := range set {
				if strings.EqualFold(name, "User-Agent") && strings.Contains(strings.ToLower(value), "rllmx") {
					t.Errorf("%s sends %q", e.ID, value)
				}
			}
		}
	}
}

func TestTheCatalogRowsOfTheSyncAreInPlace(t *testing.T) {
	reg, err := Default()
	if err != nil {
		t.Fatal(err)
	}
	has := func(id, model string) bool {
		e, ok := reg.ByID(id)
		if !ok {
			return false
		}
		for _, m := range e.Models {
			if m.ID == model {
				return true
			}
		}
		return false
	}
	for _, tc := range []struct{ provider, model string }{
		{"glm", "glm-5.4"}, {"glm-cn", "glm-5.4"}, {"commandcode", "zai-org/GLM-5.4"},
		{"nvidia", "minimaxai/minimax-m3.1-flash"}, {"opencode-go", "jev-1.14"},
	} {
		if !has(tc.provider, tc.model) {
			t.Errorf("%s does not list %s", tc.provider, tc.model)
		}
	}
	ocg, _ := reg.ByID("opencode-go")
	if ocg.SystemOne == nil || ocg.SystemOne.BaseURL != "https://opencode.ai/inference/go/systemone/v1/systemone" {
		t.Errorf("opencode-go systemone: %+v", ocg.SystemOne)
	}
}

func TestTheLoaderReadsOnlyTheClosedSetOfTLSProfiles(t *testing.T) {
	file := func(profile string) fstest.MapFS {
		return fstest.MapFS{"data/a.json": mapFile(`{"id":"a","category":"apikey","tlsProfile":"` + profile + `","transport":{"baseUrl":"https://x.example/v1/chat/completions"},"models":[]}`)}
	}
	for _, ok := range []string{"chrome_auto", "edge_auto", "claude_code", "none"} {
		reg, err := Load(file(ok), "data")
		if err != nil {
			t.Errorf("%s: %v", ok, err)
			continue
		}
		if e, _ := reg.ByID("a"); e.TLSProfile != ok {
			t.Errorf("%s: read back as %q", ok, e.TLSProfile)
		}
	}
	for _, bad := range []string{"ja3:771,4865-4866,0-23,29,0", "t13d1516h2_8daaf6152771_02713d6af862", "firefox_auto", "Chrome_Auto", "chrome_133"} {
		if _, err := Load(file(bad), "data"); err == nil || !strings.Contains(err.Error(), "tlsProfile") {
			t.Errorf("%q: the loader took a profile outside the set: %v", bad, err)
		}
	}
}

func TestTheBuiltInWebLanesDeclareABrowserProfile(t *testing.T) {
	reg, err := Load(embedded, "data")
	if err != nil {
		t.Fatal(err)
	}
	for _, id := range []string{"chatgpt-web", "deepseek-web", "gemini-web", "grok-web"} {
		if e, ok := reg.ByID(id); !ok || e.TLSProfile != "chrome_auto" {
			t.Errorf("%s: profile %q, want chrome_auto", id, e.TLSProfile)
		}
	}
	for _, e := range reg.All() {
		if _, ok := network.ParseProfile(e.TLSProfile); !ok {
			t.Errorf("%s declares %q", e.ID, e.TLSProfile)
		}
		// The Claude Code profile is the one that is not a browser's: it is the
		// handshake of Anthropic's own client, declared by Claude's own login.
		if e.TLSProfile != "" && e.TLSProfile != "claude_code" && e.Category != "webCookie" {
			t.Errorf("%s is not a web-session provider and declares a browser profile", e.ID)
		}
	}
}

func TestTheProvidersThatStreamTheReasoningAliasLiftIt(t *testing.T) {
	reg, err := Default()
	if err != nil {
		t.Fatal(err)
	}
	for _, id := range []string{"opencode", "opendesign-go", "sensenova", "sensenova-intl"} {
		if e, ok := reg.ByID(id); !ok || !e.Transport.Quirks.ReasoningAliasFields {
			t.Errorf("%s does not lift delta.reasoning", id)
		}
	}
}

func TestOnlyClaudesOwnLoginDeclaresTheClaudeCodeProfile(t *testing.T) {
	reg, err := Default()
	if err != nil {
		t.Fatal(err)
	}
	if e, ok := reg.ByID("claude"); !ok || e.TLSProfile != "claude_code" {
		t.Errorf("claude declares %q, want claude_code", e.TLSProfile)
	}
	for _, e := range reg.All() {
		if e.ID != "claude" && e.TLSProfile == "claude_code" {
			t.Errorf("%s declares the Claude Code profile", e.ID)
		}
	}
}

func TestAKeyOnlyMediaServiceMustUseAnAPIKey(t *testing.T) {
	file := func(auth string) fstest.MapFS {
		return fstest.MapFS{"data/a.json": mapFile(`{"id":"a","category":"apikey","transport":{"baseUrl":"https://x.example/v1"},"models":[],` +
			`"media":{"serviceKinds":["tts"],"ttsConfig":{"baseUrl":"https://x.example/tts","authType":"` + auth + `","keyOnly":true}}}`)}
	}
	if _, err := Load(file("apikey"), "data"); err != nil {
		t.Fatalf("an api key service was refused: %v", err)
	}
	for _, auth := range []string{"oauth", "cookie", "none", ""} {
		if _, err := Load(file(auth), "data"); err == nil || !strings.Contains(err.Error(), "api key") {
			t.Errorf("%q: a key-only service on another credential was accepted: %v", auth, err)
		}
	}
}

func TestARequestStatusMustBeAnErrorStatus(t *testing.T) {
	file := func(statuses string) fstest.MapFS {
		return fstest.MapFS{"data/a.json": mapFile(`{"id":"a","category":"apikey","transport":{"baseUrl":"https://x.example/v1"},"models":[],` +
			`"media":{"serviceKinds":["stt"],"sttConfig":{"baseUrl":"https://x.example/s","authType":"apikey","requestStatuses":` + statuses + `}}}`)}
	}
	if _, err := Load(file(`[400,413,504]`), "data"); err != nil {
		t.Fatalf("error statuses were refused: %v", err)
	}
	for _, bad := range []string{`[200]`, `[399]`, `[600]`, `[0]`, `[-1]`} {
		if _, err := Load(file(bad), "data"); err == nil || !strings.Contains(err.Error(), "request status") {
			t.Errorf("%s: %v", bad, err)
		}
	}
}

// A decision model speaks only the choice endpoint. A chat row beside it would
// win the lookup and put the model in the chat list.
func TestADecisionModelHasNoChatRow(t *testing.T) {
	reg, err := Default()
	if err != nil {
		t.Fatal(err)
	}
	for _, e := range reg.All() {
		for _, m := range e.Models {
			if first, _ := reg.Model(e.ID, m.ID); m.Kind == KindSystem && first.Kind != KindSystem {
				t.Errorf("%s/%s resolves as a chat model", e.ID, m.ID)
			}
		}
	}
	for _, id := range []string{"opencode", "opencode-zen", "opencode-go", "ollama"} {
		if e, _ := reg.ByID(id); e.SystemOne == nil {
			t.Errorf("%s has no choice endpoint", id)
		}
	}
}

func TestAPlatformKeyIsCheckedOnThePlatformHost(t *testing.T) {
	e := Entry{
		Transport: Transport{BaseURL: "https://cli.example/coding/v1/messages", PlatformKeyPrefix: "sk-cli-"},
		Auth:      &Auth{ValidateURL: "https://platform.example/v1/models"},
	}
	if got := e.ProbeURLFor("sk-cli-abc"); got != "https://cli.example/coding/v1/models" {
		t.Errorf("a prefixed key: %q", got)
	}
	if got := e.ProbeURLFor("plain-key"); got != "https://platform.example/v1/models" {
		t.Errorf("a platform key: %q", got)
	}
	if !e.PlatformKey("plain-key") || e.PlatformKey("sk-cli-abc") || e.PlatformKey("") {
		t.Error("PlatformKey misreads the prefix")
	}
	if (Entry{}).PlatformKey("x") {
		t.Error("a provider with no prefix has no platform keys")
	}
}

func TestAPlatformAddressMustBePlainWithAKeyPrefix(t *testing.T) {
	ok := Transport{PlatformChatURL: "https://p.example/v1/chat/completions", PlatformKeyPrefix: "sk-x-"}
	if err := ok.validatePlatform(); err != nil {
		t.Fatal(err)
	}
	for name, tr := range map[string]Transport{
		"no prefix":   {PlatformChatURL: "https://p.example/v1"},
		"ftp":         {PlatformChatURL: "ftp://p.example/v1", PlatformKeyPrefix: "k"},
		"credentials": {PlatformAnthropicURL: "https://u:p@p.example/v1", PlatformKeyPrefix: "k"},
		"query":       {PlatformResponsesURL: "https://p.example/v1?x=1", PlatformKeyPrefix: "k"},
	} {
		if err := tr.validatePlatform(); err == nil {
			t.Errorf("%s was accepted", name)
		}
	}
	if err := (&Transport{}).validatePlatform(); err != nil {
		t.Errorf("no platform address: %v", err)
	}
}
