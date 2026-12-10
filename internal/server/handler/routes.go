package handler

import (
	"context"
	"net/http"

	"github.com/gin-gonic/gin"

	"github.com/dimaskiddo/rllmx/internal/server"
)

// Base is what the two base routes report. Connections is read per request,
// because the store opens in a runner and routes are declared before any runner
// starts; nil means the count is unknown and no setup is needed.
type Base struct {
	Version     string
	Commit      string
	Connections func(ctx context.Context) (int64, error)
	// Auth is the dashboard login handler; nil leaves the auth routes out.
	Auth *Auth
	// OIDC is the single sign-on handler; nil leaves its routes out.
	OIDC *OIDC
	// SAML is the other single sign-on handler; nil leaves its routes out.
	SAML *SAML
	// Providers and Nodes are the provider management handlers; nil leaves their routes out.
	Providers *Providers
	Nodes     *Nodes
	// Chat is the client chat handler; nil leaves its route out.
	Chat *Chat
	// Models is the model catalog handler; nil leaves its routes out.
	Models *Models
	// Media serves the non-chat endpoints; nil leaves their routes out.
	Media *Media
	// ClientUsage answers a client tool's "how much have I used" from the key's
	// own budget; nil leaves its routes out.
	ClientUsage *ClientUsage
	// OAuth is the account login handler; nil leaves its routes out.
	OAuth *OAuth
	// Pages serves the callback page and the static files; nil leaves them out.
	Pages *Pages
	// Keys is the client-key management handler; nil leaves its routes out.
	Keys *Keys
	// Users manages the dashboard's standard users; nil leaves its routes out.
	Users *Users
	// Health carries the health feed; nil leaves the liveness route alone.
	Health *Health
	// Combos suggests and accepts a combo; nil leaves those routes out.
	Combos *Combos
	// Settings reads and writes the dashboard's settings; nil leaves those
	// routes out.
	Settings *Settings
	// Pricing reads and writes the rate overrides; nil leaves those routes out.
	Pricing *Pricing
	// Logs serves the Console Log ring; nil leaves its routes out.
	Logs *Logs
	// Usage serves the usage pages and their feed; nil leaves those routes out.
	Usage *Usage
	// Headroom serves the sidecar's dashboard routes; nil leaves them out.
	Headroom *Headroom
	// Skills serves the installed skills and the catalog sync; nil leaves them
	// out.
	Skills *Skills
	// About answers the update check the About page asks for; nil leaves its
	// route out.
	About *About
	// Metrics serves the OpenMetrics scrape; nil leaves its route out.
	Metrics *Metrics
	// Guardrails serves the guardrail page's detector list and dry run; nil
	// leaves its routes out.
	Guardrails *Guardrails
}

// Register declares the route tables. Every route goes through guard.Handle, which
// records its class; a route added on router directly is not in the guard's
// table, and the server refuses to start with one.
func Register(router *gin.Engine, guard *server.Guard, base Base) {
	webBase(router, guard, base)
	webAccess(router, guard, base)
	webProviders(router, guard, base)
	webClient(router, guard, base)
	webDashboard(router, guard, base)
	webLogin(router, guard, base)
	router.NoRoute(guard.Fallback(router.Routes))
}

// webBase declares the routes every build has: health, version and setup.
func webBase(router *gin.Engine, guard *server.Guard, base Base) {
	health := NewHealth()
	if base.Health != nil {
		health = base.Health
	}
	health.Version, health.Commit = base.Version, base.Commit
	guard.Handle(router, server.ClassPublic, http.MethodGet, "/health", health.Root)
	guard.Handle(router, server.ClassPublic, http.MethodGet, "/api/health", health.Index)
	guard.Handle(router, server.ClassProtected, http.MethodGet, "/api/health/latency-stream", health.LatencyStream)
	guard.Handle(router, server.ClassProtected, http.MethodGet, "/api/health/breakers", health.Breakers)
	guard.Handle(router, server.ClassAlwaysProtected, http.MethodPost, "/api/health/breakers/reset", health.ResetBreaker)

	version := NewVersion(base.Version, base.Commit)
	guard.Handle(router, server.ClassPublic, http.MethodGet, "/api/version", version.Index)

	setup := NewInit(base.Connections)
	guard.Handle(router, server.ClassPublic, http.MethodGet, "/api/init", setup.Index)

	// The scrape carries its own credential, so the session guard stays out of
	// its way; the handler refuses an unset one.
	if m := base.Metrics; m != nil {
		guard.Handle(router, server.ClassPublic, http.MethodGet, "/metrics", m.Index)
	}
}

// webAccess declares the sign-in routes and the routes that manage keys.
func webAccess(router *gin.Engine, guard *server.Guard, base Base) {
	if a := base.Auth; a != nil {
		guard.Handle(router, server.ClassPublic, http.MethodPost, "/api/auth/login", a.Login)
		guard.Handle(router, server.ClassPublic, http.MethodPost, "/api/auth/logout", a.Logout)
		guard.Handle(router, server.ClassPublic, http.MethodGet, "/api/auth/status", a.Status)
		guard.Handle(router, server.ClassPublic, http.MethodGet, "/api/settings/require-login", a.RequireLogin)
		guard.Handle(router, server.ClassAlwaysProtected, http.MethodPost, "/api/auth/change-password", a.ChangePassword)
	}

	if o := base.OIDC; o != nil {
		guard.Handle(router, server.ClassPublic, http.MethodGet, "/api/auth/oidc/start", o.Start)
		guard.Handle(router, server.ClassPublic, http.MethodGet, "/api/auth/oidc/callback", o.Callback)
	}

	if m := base.SAML; m != nil {
		guard.Handle(router, server.ClassPublic, http.MethodGet, "/api/auth/saml/start", m.Start)
		guard.Handle(router, server.ClassPublic, http.MethodPost, "/api/auth/saml/acs", m.ACS)
		guard.Handle(router, server.ClassPublic, http.MethodGet, "/api/auth/saml/metadata", m.Metadata)
	}

	// A key is a secret, so its routes need a dashboard session even when
	// requireLogin is off: the class the account logins use.
	if k := base.Keys; k != nil {
		guard.Handle(router, server.ClassAlwaysProtected, http.MethodGet, "/api/keys", k.List)
		guard.Handle(router, server.ClassAlwaysProtected, http.MethodPost, "/api/keys", k.Create)
		guard.Handle(router, server.ClassAlwaysProtected, http.MethodGet, "/api/keys/{id}", k.Show)
		guard.Handle(router, server.ClassAlwaysProtected, http.MethodPost, "/api/keys/{id}/reveal", k.Reveal)
		guard.Handle(router, server.ClassAlwaysProtected, http.MethodPut, "/api/keys/{id}", k.Update)
		guard.Handle(router, server.ClassAlwaysProtected, http.MethodDelete, "/api/keys/{id}", k.Delete)
	}
	if u := base.Users; u != nil {
		guard.Handle(router, server.ClassAlwaysProtected, http.MethodGet, "/api/users", u.List)
		guard.Handle(router, server.ClassAlwaysProtected, http.MethodPost, "/api/users", u.Create)
		guard.Handle(router, server.ClassAlwaysProtected, http.MethodPut, "/api/users/{id}", u.Update)
		guard.Handle(router, server.ClassAlwaysProtected, http.MethodPost, "/api/users/{id}/sso-sync", u.SyncSSO)
		guard.Handle(router, server.ClassAlwaysProtected, http.MethodDelete, "/api/users/{id}", u.Delete)
	}
}

// webProviders declares the provider and node management routes.
func webProviders(router *gin.Engine, guard *server.Guard, base Base) {
	if p := base.Providers; p != nil {
		guard.Handle(router, server.ClassProtected, http.MethodGet, "/api/providers", p.List)
		guard.Handle(router, server.ClassProtected, http.MethodPost, "/api/providers", p.Create)
		guard.Handle(router, server.ClassProtected, http.MethodPost, "/api/providers/validate", p.Validate)
		guard.Handle(router, server.ClassProtected, http.MethodPost, "/api/providers/test-batch", p.TestBatch)
		guard.Handle(router, server.ClassProtected, http.MethodPost, "/api/providers/bulk", p.BulkCreate)
		guard.Handle(router, server.ClassProtected, http.MethodGet, "/api/providers/client", p.Client)
		guard.Handle(router, server.ClassProtected, http.MethodGet, "/api/providers/catalog", p.Catalog)
		guard.Handle(router, server.ClassProtected, http.MethodGet, "/api/providers/suggested-models", p.SuggestedModels)
		guard.Handle(router, server.ClassProtected, http.MethodGet, "/api/providers/kilo/free-models", p.KiloFreeModels)
		guard.Handle(router, server.ClassProtected, http.MethodGet, "/api/providers/{id}", p.Show)
		guard.Handle(router, server.ClassProtected, http.MethodPut, "/api/providers/{id}", p.Update)
		guard.Handle(router, server.ClassProtected, http.MethodDelete, "/api/providers/{id}", p.Delete)
		guard.Handle(router, server.ClassProtected, http.MethodPost, "/api/providers/{id}/test", p.Test)
		guard.Handle(router, server.ClassProtected, http.MethodGet, "/api/providers/{id}/models", p.ModelsList)
		guard.Handle(router, server.ClassProtected, http.MethodPost, "/api/providers/{id}/test-models", p.TestModels)
		guard.Handle(router, server.ClassProtected, http.MethodGet, "/api/providers/{id}/overrides", p.Overrides)
		guard.Handle(router, server.ClassProtected, http.MethodPut, "/api/providers/{id}/overrides", p.SetOverrides)
		guard.Handle(router, server.ClassProtected, http.MethodPut, "/api/providers/{id}/thinking", p.SetThinking)
	}

	if n := base.Nodes; n != nil {
		guard.Handle(router, server.ClassProtected, http.MethodGet, "/api/provider-nodes", n.List)
		guard.Handle(router, server.ClassProtected, http.MethodPost, "/api/provider-nodes", n.Create)
		guard.Handle(router, server.ClassProtected, http.MethodPost, "/api/provider-nodes/validate", n.Validate)
		guard.Handle(router, server.ClassProtected, http.MethodPut, "/api/provider-nodes/{id}", n.Update)
		guard.Handle(router, server.ClassProtected, http.MethodDelete, "/api/provider-nodes/{id}", n.Delete)
	}
}

// webClient declares the routes an API client calls: chat, media and the model lists.
func webClient(router *gin.Engine, guard *server.Guard, base Base) {
	if c := base.Chat; c != nil {
		for _, path := range []string{
			"/v1/chat/completions", "/v1/messages", "/v1/responses", "/v1/responses/compact",
			"/v1beta/models/*path", "/v1/api/chat",
		} {
			guard.Handle(router, server.ClassLLM, http.MethodPost, path, c.Serve)
		}
		guard.Handle(router, server.ClassLLM, http.MethodPost, "/v1/messages/count_tokens", c.CountTokens)
	}

	if u := base.ClientUsage; u != nil {
		guard.Handle(router, server.ClassLLM, http.MethodGet, "/api/oauth/usage", u.Claude)
		guard.Handle(router, server.ClassLLM, http.MethodGet, "/v1/organizations/{org}/usage", u.Claude)
		guard.Handle(router, server.ClassLLM, http.MethodGet, "/v1/usage", u.OpenCode)
	}

	if m := base.Media; m != nil {
		guard.Handle(router, server.ClassLLM, http.MethodPost, "/v1/embeddings", m.Embeddings)
		guard.Handle(router, server.ClassLLM, http.MethodPost, "/v1/images/generations", m.Images)
		guard.Handle(router, server.ClassLLM, http.MethodPost, "/v1/audio/speech", m.Speech)
		guard.Handle(router, server.ClassLLM, http.MethodPost, "/v1/audio/transcriptions", m.Transcriptions)
		guard.Handle(router, server.ClassLLM, http.MethodGet, "/v1/audio/voices", m.Voices)
		guard.Handle(router, server.ClassLLM, http.MethodPost, "/v1/videos/generations", m.VideoGenerations)
		guard.Handle(router, server.ClassLLM, http.MethodPost, "/v1/videos/edits", m.VideoEdits)
		guard.Handle(router, server.ClassLLM, http.MethodPost, "/v1/videos/extensions", m.VideoExtensions)
		guard.Handle(router, server.ClassLLM, http.MethodGet, "/v1/videos/{id}", m.VideoJob)
		guard.Handle(router, server.ClassLLM, http.MethodPost, "/v1/search", m.Search)
		guard.Handle(router, server.ClassLLM, http.MethodPost, "/v1/web/fetch", m.WebFetch)
		guard.Handle(router, server.ClassProtected, http.MethodGet, "/api/media-providers/tts/voices", m.TTSVoices)
		guard.Handle(router, server.ClassProtected, http.MethodGet, "/api/media-providers/tts/{provider}/voices", m.ProviderVoices)
	}

	if m := base.Models; m != nil {
		guard.Handle(router, server.ClassLLM, http.MethodGet, "/v1/models", m.List)
		guard.Handle(router, server.ClassLLM, http.MethodGet, "/v1/models/*path", m.Show)
		guard.Handle(router, server.ClassLLM, http.MethodGet, "/v1beta/models", m.Gemini)
		guard.Handle(router, server.ClassProtected, http.MethodPost, "/api/models/test", m.Test)
		guard.Handle(router, server.ClassLLM, http.MethodGet, "/api/tags", m.Tags)
		guard.Handle(router, server.ClassProtected, http.MethodGet, "/api/models", m.AdminList)
		guard.Handle(router, server.ClassProtected, http.MethodGet, "/api/models/alias", m.Aliases)
		guard.Handle(router, server.ClassProtected, http.MethodPut, "/api/models/alias", m.SetAlias)
		guard.Handle(router, server.ClassProtected, http.MethodDelete, "/api/models/alias", m.DeleteAlias)
		guard.Handle(router, server.ClassProtected, http.MethodGet, "/api/models/custom", m.CustomModels)
		guard.Handle(router, server.ClassProtected, http.MethodPost, "/api/models/custom", m.AddCustomModel)
		guard.Handle(router, server.ClassProtected, http.MethodDelete, "/api/models/custom", m.DeleteCustomModel)
		guard.Handle(router, server.ClassProtected, http.MethodGet, "/api/models/disabled", m.DisabledModels)
		guard.Handle(router, server.ClassProtected, http.MethodPost, "/api/models/disabled", m.DisableModels)
		guard.Handle(router, server.ClassProtected, http.MethodDelete, "/api/models/disabled", m.EnableModels)
		guard.Handle(router, server.ClassProtected, http.MethodGet, "/api/models/availability", m.Availability)
		guard.Handle(router, server.ClassProtected, http.MethodPost, "/api/models/availability", m.ClearCooldown)
		guard.Handle(router, server.ClassProtected, http.MethodGet, "/api/models/catalog-sync", m.CatalogStatus)
		guard.Handle(router, server.ClassProtected, http.MethodPost, "/api/models/catalog-sync", m.CatalogRun)
	}
}

// webDashboard declares the dashboard's own reads and settings.
func webDashboard(router *gin.Engine, guard *server.Guard, base Base) {
	if a := base.About; a != nil {
		guard.Handle(router, server.ClassProtected, http.MethodGet, "/api/about/update", a.Update)
		guard.Handle(router, server.ClassAlwaysProtected, http.MethodPost, "/api/about/upgrade", a.RunUpgrade)
	}

	if cb := base.Combos; cb != nil {
		guard.Handle(router, server.ClassProtected, http.MethodGet, "/api/combos", cb.List)
		guard.Handle(router, server.ClassProtected, http.MethodPost, "/api/combos", cb.Create)
		guard.Handle(router, server.ClassProtected, http.MethodGet, "/api/combos/suggest", cb.Suggest)
		guard.Handle(router, server.ClassProtected, http.MethodPost, "/api/combos/suggest/accept", cb.Accept)
		guard.Handle(router, server.ClassProtected, http.MethodGet, "/api/combos/presets", cb.Presets)
		guard.Handle(router, server.ClassProtected, http.MethodPost, "/api/combos/presets", cb.ApplyPresets)
		guard.Handle(router, server.ClassProtected, http.MethodGet, "/api/combos/{id}", cb.Show)
		guard.Handle(router, server.ClassProtected, http.MethodPut, "/api/combos/{id}", cb.Update)
		guard.Handle(router, server.ClassProtected, http.MethodDelete, "/api/combos/{id}", cb.Delete)
	}

	if p := base.Pricing; p != nil {
		guard.Handle(router, server.ClassProtected, http.MethodGet, "/api/pricing", p.Show)
		guard.Handle(router, server.ClassProtected, http.MethodPatch, "/api/pricing", p.Update)
		guard.Handle(router, server.ClassProtected, http.MethodDelete, "/api/pricing", p.Reset)
	}

	if u := base.Usage; u != nil {
		guard.Handle(router, server.ClassProtected, http.MethodGet, "/api/usage/stats", u.Stats)
		guard.Handle(router, server.ClassProtected, http.MethodGet, "/api/usage/chart", u.Chart)
		guard.Handle(router, server.ClassProtected, http.MethodGet, "/api/usage/history", u.History)
		guard.Handle(router, server.ClassProtected, http.MethodGet, "/api/usage/logs", u.Logs)
		guard.Handle(router, server.ClassProtected, http.MethodGet, "/api/usage/request-logs", u.Logs)
		guard.Handle(router, server.ClassProtected, http.MethodGet, "/api/usage/providers", u.Providers)
		guard.Handle(router, server.ClassProtected, http.MethodGet, "/api/usage/active-providers", u.ActiveProviders)
		guard.Handle(router, server.ClassProtected, http.MethodGet, "/api/usage/stream", u.Stream)
		guard.Handle(router, server.ClassProtected, http.MethodGet, "/api/usage/{id}", u.Connection)
		guard.Handle(router, server.ClassProtected, http.MethodPost, "/api/usage/{id}/claude-reset", u.ClaudeReset)
		guard.Handle(router, server.ClassProtected, http.MethodGet, "/api/usage/{id}/codex-reset-credits", u.CodexCredits)
		guard.Handle(router, server.ClassProtected, http.MethodPost, "/api/usage/{id}/codex-reset-credits", u.CodexResetCredits)
	}

	if s := base.Settings; s != nil {
		guard.Handle(router, server.ClassAlwaysProtected, http.MethodGet, "/api/settings", s.Show)
		guard.Handle(router, server.ClassAlwaysProtected, http.MethodPatch, "/api/settings", s.Update)
		guard.Handle(router, server.ClassPublic, http.MethodPost, "/api/locale", s.Locale)
	}

	if g := base.Guardrails; g != nil {
		guard.Handle(router, server.ClassAlwaysProtected, http.MethodGet, "/api/guardrails", g.Detectors)
		guard.Handle(router, server.ClassAlwaysProtected, http.MethodPost, "/api/guardrails/test", g.Test)
	}

	if l := base.Logs; l != nil {
		guard.Handle(router, server.ClassAlwaysProtected, http.MethodGet, "/api/translator/console-logs", l.List)
		guard.Handle(router, server.ClassAlwaysProtected, http.MethodDelete, "/api/translator/console-logs", l.Clear)
		guard.Handle(router, server.ClassAlwaysProtected, http.MethodGet, "/api/translator/console-logs/stream", l.Stream)
	}

	if h := base.Headroom; h != nil {
		guard.Handle(router, server.ClassAlwaysProtected, http.MethodGet, "/api/headroom/status", h.Status)
		for _, m := range []string{http.MethodGet, http.MethodPost, http.MethodPut, http.MethodPatch, http.MethodDelete} {
			guard.Handle(router, server.ClassAlwaysProtected, m, "/api/headroom/proxy/*path", h.Proxy)
		}
	}

	if s := base.Skills; s != nil {
		guard.Handle(router, server.ClassAlwaysProtected, http.MethodGet, "/api/skills", s.List)
		guard.Handle(router, server.ClassAlwaysProtected, http.MethodPost, "/api/skills", s.Create)
		guard.Handle(router, server.ClassAlwaysProtected, http.MethodGet, "/api/skills/{id}", s.Get)
		guard.Handle(router, server.ClassAlwaysProtected, http.MethodPut, "/api/skills/{id}", s.Update)
		guard.Handle(router, server.ClassAlwaysProtected, http.MethodDelete, "/api/skills/{id}", s.Delete)
		guard.Handle(router, server.ClassAlwaysProtected, http.MethodPost, "/api/skills/sync", s.Sync)
	}
}

// webLogin declares the account login routes and the page a provider redirects to.
func webLogin(router *gin.Engine, guard *server.Guard, base Base) {
	if o := base.OAuth; o != nil {
		guard.Handle(router, server.ClassAlwaysProtected, http.MethodGet, "/api/oauth/{provider}/authorize", o.Authorize)
		guard.Handle(router, server.ClassAlwaysProtected, http.MethodPost, "/api/oauth/{provider}/authorize", o.AuthorizeApp)
		guard.Handle(router, server.ClassAlwaysProtected, http.MethodPost, "/api/oauth/{provider}/pat", o.ConnectToken)
		guard.Handle(router, server.ClassAlwaysProtected, http.MethodPost, "/api/oauth/{provider}/import", o.Import)
		guard.Handle(router, server.ClassAlwaysProtected, http.MethodPost, "/api/oauth/{provider}/bulk-import", o.BulkImport)
		guard.Handle(router, server.ClassAlwaysProtected, http.MethodGet, "/api/oauth/{provider}/device-code", o.DeviceCode)
		guard.Handle(router, server.ClassAlwaysProtected, http.MethodPost, "/api/oauth/poll", o.Poll)
		guard.Handle(router, server.ClassAlwaysProtected, http.MethodPost, "/api/oauth/exchange", o.Exchange)
		guard.Handle(router, server.ClassAlwaysProtected, http.MethodPost, "/api/oauth/callback", o.Callback)
		guard.Handle(router, server.ClassAlwaysProtected, http.MethodGet, "/api/oauth/status", o.Status)
	}

	if p := base.Pages; p != nil {
		guard.Handle(router, server.ClassPublic, http.MethodGet, "/", p.Root)
		guard.Handle(router, server.ClassPublic, http.MethodGet, "/login", p.Login)
		guard.Handle(router, server.ClassPublic, http.MethodGet, "/callback", p.Callback)
		guard.Handle(router, server.ClassPublic, http.MethodGet, "/static/*file", p.Asset)
		guard.Handle(router, server.ClassPage, http.MethodGet, "/dashboard", p.Dashboard)
		guard.Handle(router, server.ClassPage, http.MethodGet, "/dashboard/*path", p.Dashboard)
	}
}
