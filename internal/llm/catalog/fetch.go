package catalog

import (
	"context"
	"net/http"
	"net/url"
	"strings"

	"github.com/dimaskiddo/rllmx/internal/llm/executor/cursor"
	"github.com/dimaskiddo/rllmx/internal/llm/upstream"
	"github.com/dimaskiddo/rllmx/internal/store/repository"
)

// Fetchers builds the per-provider list readers from the registry and the one
// HTTP client every outbound call shares. A provider the map omits is always
// undetermined: its list is not read here. A fetcher that names a client
// identity sends that client's user agent with it.
func Fetchers(reg *upstream.Registry, client *http.Client, agents *upstream.Agents) map[string]Fetcher {
	out := map[string]Fetcher{}
	if reg == nil || client == nil {
		return out
	}
	if e, ok := reg.ByID("kiro"); ok {
		out["kiro"] = kiroFetcher(e, client)
	}
	if e, ok := reg.ByID("kiro-social"); ok {
		out["kiro-social"] = kiroFetcher(e, client)
	}
	if e, ok := reg.ByID("codex"); ok {
		out["codex"] = codexFetcher(e, client, agents)
	}
	if e, ok := reg.ByID("cursor"); ok {
		out["cursor"] = cursorFetcher(e, client)
	}
	if e, ok := reg.ByID("kimchi"); ok {
		out["kimchi"] = kimchiFetcher(e, client)
	}
	return out
}

// kiroFetcher reads CodeWhisperer's own list. The address and the identity are
// the ones a request uses, so the account is asked the way it is charged.
func kiroFetcher(e upstream.Entry, client *http.Client) Fetcher {
	return func(ctx context.Context, conn repository.Connection) ([]string, error) {
		token := credential(conn)
		if token == "" {
			return nil, ErrNoCatalog
		}
		profile := accountValue(conn, "profileArn")
		method := accountValue(conn, "authMethod")
		seed := upstream.KiroSeed{
			ClientID: accountValue(conn, "clientId"), RefreshToken: accountValue(conn, "refreshToken"),
			ProfileARN: profile, AccessToken: token,
		}
		// An API key is bound to its account and carries no profile, so a
		// profile in the query makes the service answer "Invalid profileArn".
		if method == "api_key" {
			seed.APIKey, seed.AccessToken, profile = token, "", ""
		}
		endpoint := joinURL(e.Transport.BaseURL, "/ListAvailableModels?origin=AI_EDITOR")
		if profile != "" {
			endpoint += "&profileArn=" + url.QueryEscape(profile)
		}
		extra := upstream.KiroIdentity(seed, upstream.KiroRuntime)
		extra["x-amzn-kiro-agent-mode"] = "vibe"
		switch method {
		case "api_key":
			extra["TokenType"] = "API_KEY"
		case "external_idp":
			extra["TokenType"] = "EXTERNAL_IDP"
		}
		raw, err := readGet(ctx, client, endpoint, token, extra)
		if err != nil {
			return nil, err
		}
		if ids := idsOf(raw); len(ids) > 0 {
			return ids, nil
		}
		return stringsOf(raw), nil
	}
}

// codexFetcher reads the Codex backend's model list.
func codexFetcher(e upstream.Entry, client *http.Client, agents *upstream.Agents) Fetcher {
	return func(ctx context.Context, conn repository.Connection) ([]string, error) {
		token := credential(conn)
		if token == "" {
			return nil, ErrNoCatalog
		}
		url := joinURL(e.Transport.BaseURL, "/models")
		// The originator names the client, so the request carries that client's
		// user agent at the live version rather than another one beside it.
		raw, err := readGet(ctx, client, url, token, map[string]string{
			"originator": "codex_cli_rs", "User-Agent": "codex_cli_rs/" + agents.Version("codex"),
		})
		if err != nil {
			return nil, err
		}
		return idsOf(raw), nil
	}
}

// cursorFetcher asks the agent service which models the account may use. The
// answer is the same one the executor already reads to resolve its alias.
func cursorFetcher(e upstream.Entry, client *http.Client) Fetcher {
	return func(ctx context.Context, conn repository.Connection) ([]string, error) {
		token := credential(conn)
		if token == "" {
			return nil, ErrNoCatalog
		}
		ids, ok := cursor.UsableModels(ctx, client, e, token, accountValue(conn, "machineId"))
		if !ok {
			return nil, ErrNoCatalog
		}
		return ids, nil
	}
}

// kimchiFetcher reads the gateway's model metadata, whose ids are the list.
func kimchiFetcher(e upstream.Entry, client *http.Client) Fetcher {
	return func(ctx context.Context, conn repository.Connection) ([]string, error) {
		token := credential(conn)
		if token == "" {
			return nil, ErrNoCatalog
		}
		url := joinURL(corpus(e), "/v1/models/metadata?include_in_cli=true")
		raw, err := readGet(ctx, client, url, token, map[string]string{"User-Agent": "kimchi/0.1.50"})
		if err != nil {
			return nil, err
		}
		return idsOf(raw), nil
	}
}

// corpus is the provider's origin, from its address.
func corpus(e upstream.Entry) string {
	u := e.Transport.BaseURL
	if i := strings.Index(u, "://"); i >= 0 {
		u = u[i+3:]
	}
	if j := strings.IndexByte(u, '/'); j >= 0 {
		u = u[:j]
	}
	return "https://" + u
}
