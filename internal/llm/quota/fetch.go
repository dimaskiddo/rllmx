package quota

import (
	"bytes"
	"context"
	"net/http"
	"strings"
	"time"

	"github.com/tidwall/gjson"

	"github.com/dimaskiddo/rllmx/internal/llm/upstream"
	"github.com/dimaskiddo/rllmx/internal/platform/file"
	"github.com/dimaskiddo/rllmx/internal/store/document"
)

// Endpoints and the identity Antigravity's IDE sends on the quota calls.
type Endpoints struct {
	// Models is fetchAvailableModels; Summary is retrieveUserQuotaSummary; Load is
	// loadCodeAssist, which names the project and the tier.
	Models, Summary, Load string
	// UserAgent and Version are the client's own, from the provider's data.
	UserAgent, Version string
}

const (
	fetchTimeout = 10 * time.Second
	// MaxAnswer bounds one provider answer.
	MaxAnswer = 1 << 20
	// freeTier is the tier whose only meaningful limit is the weekly one.
	freeTier = "free-tier"
)

// HTTP makes the calls. It is the guarded client the rest of the program uses.
type HTTP interface {
	Do(*http.Request) (*http.Response, error)
}

// CodeAssistProject reads the project a loadCodeAssist answer names, which the
// service writes either as a bare id or as an object that carries one. An
// object with no id names no project; its JSON text is never one.
func CodeAssistProject(raw []byte) string {
	v := gjson.GetBytes(raw, "cloudaicompanionProject")
	if v.Type == gjson.String {
		return v.String()
	}
	return gjson.GetBytes(raw, "cloudaicompanionProject.id").String()
}

// ProjectBody is the JSON body a quota call carries for a project: empty when
// the account names none.
func ProjectBody(project string) []byte {
	if project == "" {
		return []byte(`{}`)
	}
	return []byte(`{"project":` + document.Encode(project) + `}`)
}

// FetcherFor builds the Antigravity quota fetcher from the provider's own data:
// the calls it makes and the client it says it is. It reports false for a
// registry entry that has no OAuth block. The selector's gate and the dashboard's
// reader both build theirs here, so one account is never read two ways.
func FetcherFor(e upstream.Entry, client HTTP) (*Fetcher, bool) {
	if e.OAuth == nil {
		return nil, false
	}
	agent := e.Transport.Headers["User-Agent"]
	return &Fetcher{Client: client, URL: Endpoints{
		Models:    e.OAuth.Endpoints[upstream.EndpointQuotaModels],
		Summary:   e.OAuth.Endpoints[upstream.EndpointQuotaSummary],
		Load:      e.OAuth.Endpoints[upstream.EndpointLoadCodeAssist],
		UserAgent: agent,
		Version:   versionOf(agent),
	}}, true
}

// versionOf reads the client version out of a user agent such as
// "antigravity/hub/2.33.0 darwin/arm64".
func versionOf(agent string) string {
	head, _, _ := strings.Cut(agent, " ")
	if i := strings.LastIndexByte(head, '/'); i >= 0 {
		return head[i+1:]
	}
	return ""
}

// Fetcher reads an account's quota from Google. A call that fails leaves that
// part of the reading out, and a reading with nothing in it is nil, so the gate
// keeps what it already knew. Read is the one entry that also says the token was
// refused, for a caller that can renew it.
type Fetcher struct {
	Client HTTP
	URL    Endpoints
}

// Fetch implements Fetch for the gate. It never returns an error.
func (f *Fetcher) Fetch(ctx context.Context, _ string, access string) Snapshot {
	snap, _ := f.fetch(ctx, access)
	return snap
}

// Read is Fetch for a caller that renews a refused token: a reading with
// nothing in it that follows a 401 or 403 is ErrAuth, not an empty answer.
func (f *Fetcher) Read(ctx context.Context, access string) (Snapshot, error) {
	snap, refused := f.fetch(ctx, access)
	if snap == nil && refused {
		return nil, ErrAuth
	}
	return snap, nil
}

// fetch makes the calls and says whether any of them was refused.
func (f *Fetcher) fetch(ctx context.Context, access string) (Snapshot, bool) {
	project, paid, refused := f.plan(ctx, access)
	snap := Snapshot{}
	var models Snapshot
	if paid {
		raw, ok, no := f.post(ctx, f.URL.Models, access, project)
		refused = refused || no
		if ok {
			models = ParseModels(raw)
			for k, v := range models {
				snap[k] = v
			}
		}
	}
	if raw, ok, no := f.post(ctx, f.URL.Summary, access, project); ok {
		summary := ParseSummary(raw)
		for k, v := range Reconcile(models, summary) {
			snap[k] = v
		}
	} else if no {
		refused = true
	}
	if len(snap) == 0 {
		return nil, refused
	}
	return snap, refused
}

// plan asks for the account's project and tier. An account whose tier cannot be
// read is treated as free, which reads fewer limits and so blocks less.
func (f *Fetcher) plan(ctx context.Context, access string) (project string, paid, refused bool) {
	raw, ok, refused := f.post(ctx, f.URL.Load, access, "")
	if !ok {
		return "", false, refused
	}
	project = CodeAssistProject(raw)
	tier := gjson.GetBytes(raw, "paidTier.id").String()
	return project, tier != "" && tier != freeTier, false
}

// post makes one call. refused reports a 401 or 403: the token, not the call,
// is what failed.
func (f *Fetcher) post(ctx context.Context, target, access, project string) (raw []byte, ok, refused bool) {
	if target == "" || f.Client == nil {
		return nil, false, false
	}
	body := ProjectBody(project)
	ctx, cancel := context.WithTimeout(ctx, fetchTimeout)
	defer cancel()
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, target, bytes.NewReader(body))
	if err != nil {
		return nil, false, false
	}
	req.Header.Set("Authorization", "Bearer "+access)
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set("Accept", "application/json")
	req.Header.Set("User-Agent", f.URL.UserAgent)
	req.Header.Set("X-Client-Name", "antigravity")
	req.Header.Set("X-Client-Version", f.URL.Version)
	resp, err := f.Client.Do(req)
	if err != nil {
		return nil, false, false
	}
	defer resp.Body.Close()
	if resp.StatusCode == http.StatusUnauthorized || resp.StatusCode == http.StatusForbidden {
		return nil, false, true
	}
	raw, err = file.ReadCapped(resp.Body, MaxAnswer)
	if err != nil {
		return nil, false, false
	}
	if resp.StatusCode < 200 || resp.StatusCode > 299 || !gjson.ValidBytes(raw) {
		return nil, false, false
	}
	return raw, true, false
}
