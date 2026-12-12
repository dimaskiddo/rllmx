// Package opencode is the OpenCode Console device login: RFC 8628 with JSON
// bodies, relative verification pages and an organisation scope.
package opencode

import (
	"context"
	"net/url"
	"slices"
	"strings"

	"github.com/tidwall/gjson"

	"github.com/dimaskiddo/rllmx/internal/llm/oauth"
	"github.com/dimaskiddo/rllmx/internal/llm/upstream"
	"github.com/dimaskiddo/rllmx/internal/platform/codec"
	"github.com/dimaskiddo/rllmx/internal/platform/text"
)

const (
	deviceGrant = "urn:ietf:params:oauth:grant-type:device_code"
	// defaultLife is the code's life when the answer names none.
	defaultLife = 600
	// startSuffix is what follows the console address in the start URL.
	startSuffix = "/auth/device/code"
)

// Start asks for a code. The flag that asks for organisation scope is a JSON
// boolean, so the body is built whole rather than as form text.
func Start(ctx context.Context, c *oauth.TokenClient, f oauth.Flow, h map[string]string) (oauth.DeviceGrant, error) {
	payload, err := codec.Marshal(map[string]any{"client_id": f.ClientID, "supports_org_scope": true})
	if err != nil {
		return oauth.DeviceGrant{}, &oauth.Error{Class: oauth.ClassMalformed}
	}
	status, raw, err := c.PostJSON(ctx, f.DeviceURL, string(payload), oauth.WithEntry(h, "Accept", "application/json"))
	if err != nil {
		return oauth.DeviceGrant{}, err
	}
	if status < 200 || status > 299 {
		return oauth.DeviceGrant{}, &oauth.Error{Class: oauth.StatusClass(status)}
	}
	body, ok := oauth.ObjectOf(raw)
	if !ok {
		return oauth.DeviceGrant{}, &oauth.Error{Class: oauth.ClassMalformed}
	}
	g := oauth.DeviceGrant{DeviceCode: body.Get("device_code").String(), UserCode: body.Get("user_code").String()}
	for _, key := range []string{"verification_uri_complete", "verification_uri"} {
		if g.VerificationURI = resolve(f.DeviceURL, body.Get(key).String()); g.VerificationURI != "" {
			break
		}
	}
	life := body.Get("expires_in").Int()
	if life <= 0 {
		life = defaultLife
	}
	g.ExpiresIn, g.Interval = oauth.ClampLife(life), oauth.ClampInterval(body.Get("interval").Int())
	if g.DeviceCode == "" || len(g.DeviceCode) > oauth.MaxDeviceCode || len(g.UserCode) > oauth.MaxUserCode ||
		text.HasASCIIControl(g.DeviceCode+g.UserCode) || !oauth.PlainHTTPS(g.VerificationURI) {
		return oauth.DeviceGrant{}, &oauth.Error{Class: oauth.ClassMalformed}
	}
	return g, nil
}

// resolve makes the page the console names absolute: it answers a path such as
// "/console/device?user_code=A" against the address the start went to. An empty
// or unreadable reference is empty.
func resolve(base, ref string) string {
	if ref == "" {
		return ""
	}
	b, err := url.Parse(base)
	if err != nil {
		return ""
	}
	r, err := url.Parse(ref)
	if err != nil {
		return ""
	}
	return b.ResolveReference(r).String()
}

// Poll asks for the tokens, and on success reads who signed in and which
// workspace they work in. The reads are best effort: a login that cannot name
// its account is still a login.
func Poll(ctx context.Context, c *oauth.TokenClient, f oauth.Flow, s oauth.DeviceState, h map[string]string) (oauth.Tokens, oauth.PollState, error) {
	payload, err := codec.Marshal(map[string]string{"grant_type": deviceGrant, "device_code": s.Code, "client_id": f.ClientID})
	if err != nil {
		return oauth.Tokens{}, oauth.PollDone, &oauth.Error{Class: oauth.ClassMalformed}
	}
	status, raw, err := c.PostJSON(ctx, f.TokenURL, string(payload), oauth.WithEntry(h, "Accept", "application/json"))
	if err != nil {
		return oauth.Tokens{}, oauth.PollDone, err
	}
	t, state, err := oauth.ReadPoll(status, raw)
	if err != nil || state != oauth.PollDone {
		return t, state, err
	}
	psd := map[string]string{"authMethod": "oauth", "server": strings.TrimSuffix(f.DeviceURL, startSuffix)}
	auth := oauth.WithEntries(h, map[string]string{"Authorization": "Bearer " + t.Access, "Accept": "application/json"})
	if user, ok := readObject(ctx, c, f.Endpoints[upstream.EndpointUser], auth); ok {
		t.Email = oauth.CleanEmail(user.Get("email").String())
		oauth.SetText(psd, "accountId", short(user.Get("id").String()))
	}
	if org := workspace(readList(ctx, c, f.Endpoints[upstream.EndpointOrgs], auth), gjson.GetBytes(raw, "org_id").String()); org.Exists() {
		oauth.SetText(psd, "orgId", short(org.Get("id").String()))
		oauth.SetText(psd, "orgName", short(org.Get("name").String()))
	}
	t.PSD = oauth.JSONObject(psd)
	return t, oauth.PollDone, nil
}

// workspace is the organisation the token names, or else the first by name and
// then id, so the choice does not depend on the order the console lists them in.
func workspace(orgs []gjson.Result, id string) gjson.Result {
	if id != "" {
		for _, o := range orgs {
			if o.Get("id").String() == id {
				return o
			}
		}
		return gjson.Result{}
	}
	if len(orgs) == 0 {
		return gjson.Result{}
	}
	slices.SortFunc(orgs, func(a, b gjson.Result) int {
		if n := strings.Compare(a.Get("name").String(), b.Get("name").String()); n != 0 {
			return n
		}
		return strings.Compare(a.Get("id").String(), b.Get("id").String())
	})
	return orgs[0]
}

func readObject(ctx context.Context, c *oauth.TokenClient, target string, h map[string]string) (gjson.Result, bool) {
	raw, ok := fetch(ctx, c, target, h)
	if !ok {
		return gjson.Result{}, false
	}
	return oauth.ObjectOf(raw)
}

func readList(ctx context.Context, c *oauth.TokenClient, target string, h map[string]string) []gjson.Result {
	raw, ok := fetch(ctx, c, target, h)
	if !ok || !gjson.ValidBytes(raw) {
		return nil
	}
	if list := gjson.ParseBytes(raw); list.IsArray() {
		return list.Array()
	}
	return nil
}

// fetch is the body of a 2xx answer to a best-effort read.
func fetch(ctx context.Context, c *oauth.TokenClient, target string, h map[string]string) ([]byte, bool) {
	if target == "" {
		return nil, false
	}
	status, raw, err := c.Get(ctx, target, h)
	return raw, err == nil && status >= 200 && status <= 299
}

// short keeps a field fit to be stored and shown: bounded and free of control
// characters, else empty. An id is taken in whatever scalar type the console
// writes it, which oauth.ProfileText would refuse.
func short(s string) string {
	if len(s) > oauth.MaxProfileField || text.HasASCIIControl(s) {
		return ""
	}
	return s
}
