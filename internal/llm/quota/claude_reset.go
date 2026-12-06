package quota

import (
	"context"
	"net/http"
	"net/url"
	"regexp"

	"github.com/tidwall/gjson"

	"github.com/dimaskiddo/rllmx/internal/platform/codec"
	"github.com/dimaskiddo/rllmx/internal/store/dialect"
	"github.com/dimaskiddo/rllmx/internal/store/repository"
)

const (
	claudeProfileURL = "https://api.anthropic.com/api/oauth/profile"
	claudeResetURL   = "https://api.anthropic.com/api/organizations/"
)

// grantID is the shape a reset grant id has.
var grantID = regexp.MustCompile(`^[a-z0-9_-]{1,40}$`)

// ClaudeReset spends one free refill. It refills the limits the grant names and
// cannot be undone.
func (r *Reader) ClaudeReset(ctx context.Context, conn repository.Connection, grant string) (ResetResult, error) {
	if !grantID.MatchString(grant) {
		return ResetResult{}, ErrInvalidGrant
	}
	entry, _ := r.Entry(conn.Provider)
	access, err := r.Credential(ctx, conn)
	if err != nil {
		return ResetResult{}, err
	}
	h := r.ClaudeHeaders(Bearer(Identity(entry), access.Token))
	h["Content-Type"] = "application/json"
	code, raw, err := r.Do(ctx, Request{URL: claudeProfileURL, Headers: h})
	if err != nil {
		return ResetResult{}, err
	}
	org := gjson.GetBytes(raw, "organization.uuid").String()
	if code != http.StatusOK || org == "" {
		return ResetResult{Status: code, Message: "Cannot resolve the organization"}, nil
	}
	body, err := codec.Marshal(map[string]string{
		"program": "cedar_ember", "grant_id": grant, "request_id": dialect.NewID(),
	})
	if err != nil {
		return ResetResult{}, err
	}
	target := claudeResetURL + url.PathEscape(org) + "/reset_rate_limits"
	code, raw, err = r.Do(ctx, Request{Method: http.MethodPost, URL: target, Headers: h, Body: body})
	if err != nil {
		return ResetResult{}, err
	}
	out := ResetResult{Status: code}
	data := gjson.ParseBytes(raw)
	out.Result = UpstreamText(data.Get("result").String())
	out.Reason = UpstreamText(data.Get("reason").String())
	out.ResetsLeft = int(data.Get("resets_left").Int())
	out.Message = UpstreamText(data.Get("error.message").String())
	out.OK = code/100 == 2 && out.Result == "reset"
	// The limits the grant refilled are not what the cache holds any more.
	r.forget(conn.ID)
	return out, nil
}
