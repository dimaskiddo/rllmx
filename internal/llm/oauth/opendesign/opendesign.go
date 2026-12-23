// Package opendesign is the OpenDesign Go device sign-in. One approval returns
// the runtime key the gateway takes and the control key quota reads need; the
// vendor issues no refresh token.
package opendesign

import (
	"context"
	"net/http"
	"net/url"
	"regexp"
	"strings"
	"time"

	"github.com/tidwall/gjson"

	"github.com/dimaskiddo/rllmx/internal/llm/oauth"
	"github.com/dimaskiddo/rllmx/internal/llm/upstream"
	"github.com/dimaskiddo/rllmx/internal/platform/codec"
	"github.com/dimaskiddo/rllmx/internal/platform/text"
	"github.com/dimaskiddo/rllmx/internal/store/document"
)

const (
	clientVersion = "rllmx"
	defaultLife   = 600
	// maxSecret bounds the device secret and the keys the vendor hands back.
	maxSecret = 1024
)

// workspaceID is what a workspace id may look like; it later joins a quota address.
var workspaceID = regexp.MustCompile(`^[A-Za-z0-9_-]{1,128}$`)

// Start opens a device authorization. No host name is sent, and the device
// secret that signs the poll stays in the server-side session.
func Start(ctx context.Context, c *oauth.TokenClient, f oauth.Flow, h map[string]string) (oauth.DeviceGrant, error) {
	body, err := codec.Marshal(map[string]string{"cliVersion": clientVersion, "profile": "prod"})
	if err != nil {
		return oauth.DeviceGrant{}, &oauth.Error{Class: oauth.ClassMalformed}
	}
	status, raw, err := c.PostJSON(ctx, f.DeviceURL, string(body), h)
	if err != nil {
		return oauth.DeviceGrant{}, err
	}
	if status < 200 || status > 299 {
		return oauth.DeviceGrant{}, &oauth.Error{Class: oauth.StatusClass(status)}
	}
	obj, ok := oauth.ObjectOf(raw)
	if !ok {
		return oauth.DeviceGrant{}, &oauth.Error{Class: oauth.ClassMalformed}
	}
	g := oauth.DeviceGrant{
		DeviceCode:      obj.Get("deviceId").String(),
		UserCode:        obj.Get("userCode").String(),
		VerificationURI: obj.Get("activationUrl").String(),
		Extra:           obj.Get("deviceSecret").String(),
		Interval:        oauth.ClampInterval(obj.Get("pollIntervalSeconds").Int()),
		ExpiresIn:       oauth.ClampLife(secondsUntil(obj.Get("expiresAt").String())),
	}
	if g.DeviceCode == "" || g.Extra == "" || len(g.Extra) > maxSecret || len(g.DeviceCode) > oauth.MaxDeviceCode ||
		len(g.UserCode) > oauth.MaxUserCode || text.HasASCIIControl(g.DeviceCode+g.UserCode+g.Extra) || !oauth.PlainHTTPS(g.VerificationURI) {
		return oauth.DeviceGrant{}, &oauth.Error{Class: oauth.ClassMalformed}
	}
	return g, nil
}

// secondsUntil reads an RFC 3339 deadline as seconds from now; an unreadable one
// gives the default life.
func secondsUntil(s string) int64 {
	t, err := time.Parse(time.RFC3339, s)
	if err != nil {
		return defaultLife
	}
	return int64(time.Until(t) / time.Second)
}

// Poll asks for the keys. Only a refusal ends the login; a failed call or an
// unknown answer keeps it waiting, since approval may already have happened.
func Poll(ctx context.Context, c *oauth.TokenClient, f oauth.Flow, s oauth.DeviceState, h map[string]string) (oauth.Tokens, oauth.PollState, error) {
	body, err := codec.Marshal(map[string]string{"deviceSecret": s.Extra})
	if err != nil {
		return oauth.Tokens{}, oauth.PollDone, &oauth.Error{Class: oauth.ClassMalformed}
	}
	target := strings.TrimSuffix(f.TokenURL, "/") + "/" + url.PathEscape(s.Code) + "/token"
	status, raw, err := c.PostJSON(ctx, target, string(body), h)
	if err != nil {
		return oauth.Tokens{}, oauth.PollPending, nil
	}
	obj, _ := oauth.ObjectOf(raw)
	state := strings.ToLower(obj.Get("status").String())
	runtime := document.FirstString(obj.Get("runtimeKey"), obj.Get("apiKey"), obj.Get("api_key"), obj.Get("access_token"), obj.Get("accessToken"))
	control := document.FirstString(obj.Get("controlKey"))
	ok := status >= 200 && status <= 299
	switch {
	case ok && runtime != "":
		if !oauth.BearerText(runtime) || (control != "" && !oauth.BearerText(control)) {
			return oauth.Tokens{}, oauth.PollDone, &oauth.Error{Class: oauth.ClassMalformed}
		}
		return account(ctx, c, f, h, obj, runtime, control), oauth.PollDone, nil
	case ok && control != "":
		return oauth.Tokens{}, oauth.PollDone, &oauth.Error{Class: oauth.ClassMalformed}
	case state == "denied" || state == "rejected":
		return oauth.Tokens{}, oauth.PollDone, &oauth.Error{Class: oauth.ClassDenied}
	case status == http.StatusUnauthorized || status == http.StatusNotFound || status == http.StatusGone ||
		state == "expired" || state == "canceled" || state == "cancelled":
		return oauth.Tokens{}, oauth.PollDone, &oauth.Error{Class: oauth.ClassExpired}
	}
	return oauth.Tokens{}, oauth.PollPending, nil
}

// account names the signed-in user and the workspace the control key belongs to.
// Both reads are best effort: a login that cannot name them still connects.
func account(ctx context.Context, c *oauth.TokenClient, f oauth.Flow, h map[string]string, obj gjson.Result, runtime, control string) oauth.Tokens {
	psd := map[string]string{"authMethod": "oauth"}
	oauth.SetText(psd, "opendesignControlKey", control)
	if control != "" {
		oauth.SetText(psd, "opendesignWorkspaceId", workspace(ctx, c, f, oauth.WithEntry(h, "Authorization", "Bearer "+control)))
	}
	return oauth.Tokens{Access: runtime, Email: oauth.CleanEmail(obj.Get("user.email").String()), PSD: oauth.JSONObject(psd)}
}

// workspace is the one workspace the control key sees, or "" when it sees none
// or several, since guessing would show another workspace's quota.
func workspace(ctx context.Context, c *oauth.TokenClient, f oauth.Flow, h map[string]string) string {
	if raw, ok := get(ctx, c, f.Endpoints[upstream.EndpointCurrentWorkspace], h); ok {
		o := gjson.ParseBytes(raw)
		if id := document.FirstString(o.Get("activeWorkspaceId"), o.Get("workspaceId")); workspaceID.MatchString(id) {
			return id
		}
	}
	raw, ok := get(ctx, c, f.Endpoints[upstream.EndpointWorkspaces], h)
	if !ok {
		return ""
	}
	items := gjson.GetBytes(raw, "items").Array()
	if len(items) != 1 {
		return ""
	}
	if id := items[0].Get("workspaceId").String(); workspaceID.MatchString(id) {
		return id
	}
	return ""
}

func get(ctx context.Context, c *oauth.TokenClient, target string, h map[string]string) ([]byte, bool) {
	if target == "" {
		return nil, false
	}
	status, raw, err := c.Get(ctx, target, h)
	return raw, err == nil && status >= 200 && status <= 299 && gjson.ValidBytes(raw)
}

// NoRefresh reports that an OpenDesign login is never renewed: its keys do not
// expire and the vendor issues no refresh token.
func NoRefresh(context.Context, *oauth.TokenClient, oauth.Flow, string, map[string]string) (oauth.Tokens, error) {
	return oauth.Tokens{}, &oauth.Error{Class: oauth.ClassInvalidGrant}
}
