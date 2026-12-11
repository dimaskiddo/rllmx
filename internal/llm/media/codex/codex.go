// Package codex serves Codex's own image endpoint: a plain prompt on a tool
// model, with the account's OAuth token and ChatGPT account id.
package codex

import (
	"cmp"
	"context"
	"net/http"
	"strings"

	"github.com/google/uuid"
	"github.com/tidwall/gjson"

	"github.com/dimaskiddo/rllmx/internal/llm/media"
	"github.com/dimaskiddo/rllmx/internal/llm/oauth"
	"github.com/dimaskiddo/rllmx/internal/llm/upstream"
	"github.com/dimaskiddo/rllmx/internal/platform/codec"
)

// toolModels are the models the native endpoint serves.
var toolModels = map[string]bool{
	"gpt-image-1.5": true, "gpt-image-2": true, "gpt-image-2.5": true,
	"gpt-image-2.5-flare": true, "gpt-image-2.5-sunburst": true,
	"gpt-image-2.6-flare": true, "gpt-image-2.6-sunburst": true,
}

// Images speaks the native generation endpoint.
type Images struct{}

// Kind is the service it serves.
func (Images) Kind() string { return upstream.KindImage }

// Build makes the call, refusing anything the native endpoint cannot honour.
func (Images) Build(_ context.Context, r media.Request, _ media.Client) (media.Call, error) {
	if !toolModels[r.WireModel] {
		return media.Call{}, media.BadRequestf("that model is not served here")
	}
	body := gjson.ParseBytes(r.Body)
	if err := honour(body); err != nil {
		return media.Call{}, err
	}
	if planType(r.Credential, r.Account) == "free" {
		return media.Call{}, &media.NotEntitled{Reason: "no account entitled to image generation"}
	}
	target, raw, err := payload(r, body)
	if err != nil {
		return media.Call{}, err
	}
	return media.Call{Method: http.MethodPost, URL: target, Header: callHeaders(r), Body: raw}, nil
}

// honour refuses what the native endpoint cannot do: it makes one png at its own
// size, takes no transparency and no compression.
func honour(body gjson.Result) error {
	if n := body.Get("n"); n.Type == gjson.Number && n.Int() != 1 {
		return media.BadRequestf("this model makes one image")
	}
	if size := body.Get("size").String(); size != "" && size != "auto" {
		return media.BadRequestf("this model chooses its own size")
	}
	if format := strings.ToLower(body.Get("output_format").String()); format != "" && format != "png" {
		return media.BadRequestf("this model answers a png")
	}
	switch body.Get("background").String() {
	case "", "auto", "opaque":
	default:
		return media.BadRequestf("this model takes no transparency")
	}
	switch body.Get("quality").String() {
	case "", "auto", "low", "medium", "high":
	default:
		return media.BadRequestf("that quality is not served here")
	}
	if body.Get("output_compression").Exists() {
		return media.BadRequestf("compression is not served here")
	}
	return nil
}

// payload is the endpoint and the body: a plain generation, or, when the request
// carries reference images, Codex CLI's own ImageEditRequest with the images as
// data URLs.
func payload(r media.Request, body gjson.Result) (string, []byte, error) {
	target := "https://chatgpt.com/backend-api/codex/images/generations"
	if r.Config != nil && r.Config.BaseURL != "" {
		target = r.Config.BaseURL
	}
	req := map[string]any{
		"model": r.WireModel, "prompt": body.Get("prompt").String(), "n": 1, "size": "auto",
		"quality":    cmp.Or(body.Get("quality").String(), "auto"),
		"background": cmp.Or(body.Get("background").String(), "auto"),
	}
	if refs := imageRefs(body); len(refs) > 0 {
		target = strings.TrimSuffix(target, "/generations") + "/edits"
		images := make([]map[string]string, len(refs))
		for i, u := range refs {
			images[i] = map[string]string{"image_url": u}
		}
		req["images"] = images
	} else {
		req["output_format"] = "png"
	}
	raw, err := codec.Marshal(req)
	if err != nil {
		return "", nil, media.BadRequestf("the request cannot be built")
	}
	return target, raw, nil
}

// callHeaders are the identity of the Codex client the account's token belongs
// to.
func callHeaders(r media.Request) map[string]string {
	account := strings.TrimSpace(r.Account["chatgptAccountId"])
	if account == "" {
		account = claimText(r.Credential, "chatgpt_account_id")
	}
	ua := "codex_cli_rs/" + r.Agents.Version("codex")
	if v := r.Entry.Transport.Headers["User-Agent"]; v != "" {
		ua = v
	}
	h := map[string]string{
		"Content-Type": "application/json", "Accept": "application/json",
		"Authorization":       "Bearer " + r.Credential,
		"originator":          "codex_cli_rs",
		"user-agent":          ua,
		"session_id":          uuid.NewString(),
		"x-client-request-id": uuid.NewString(),
	}
	if account != "" {
		h["chatgpt-account-id"] = account
	}
	return h
}

// Parse reads the generated image and its usage.
func (Images) Parse(_ context.Context, _ media.Request, _ media.Client, status int, header http.Header, body []byte) (media.Response, error) {
	if status < 200 || status > 299 {
		return media.Response{}, &media.ProviderError{Status: status, Text: "the provider refused the image"}
	}
	if !gjson.ValidBytes(body) {
		return media.Response{}, &media.ProviderError{Status: http.StatusBadGateway, Text: "the provider answered no image"}
	}
	data := gjson.GetBytes(body, "data")
	if !data.IsArray() || len(data.Array()) == 0 {
		return media.Response{}, &media.ProviderError{Status: http.StatusBadGateway, Text: "the provider answered no image"}
	}
	out := []map[string]string{}
	for _, item := range data.Array() {
		if b := item.Get("b64_json").String(); b != "" {
			out = append(out, map[string]string{"b64_json": b})
		} else if u := item.Get("url").String(); u != "" {
			out = append(out, map[string]string{"url": u})
		}
	}
	if len(out) == 0 {
		return media.Response{}, &media.ProviderError{Status: http.StatusBadGateway, Text: "the provider answered no image"}
	}
	payload := map[string]any{"created": gjson.GetBytes(body, "created").Int(), "data": out}
	u, reported := imageUsage(gjson.GetBytes(body, "usage"))
	if u.Known {
		payload["usage"] = reported
	}
	raw, _ := codec.Marshal(payload)
	return media.Response{Status: http.StatusOK, Header: map[string]string{"Content-Type": "application/json"}, Body: raw, Usage: u}, nil
}

// imageUsage reads the counts the provider reported: the input and output tokens
// (under either spelling) as non-negative integers, or nothing at all, so the row
// never records a count the provider did not give. The second value is what the
// client receives: the counters only, under the names the provider used, so no
// other field of the provider's object rides along.
func imageUsage(u gjson.Result) (media.Usage, map[string]any) {
	in, out, inKey, outKey, ok := media.TokenCounts(u)
	if !ok {
		return media.Usage{}, nil
	}
	reported := map[string]any{inKey: in, outKey: out}
	if total, _, ok := media.WholeCount(u, "total_tokens"); ok {
		reported["total_tokens"] = total
	}
	for _, detail := range []struct{ object, field string }{
		{"input_tokens_details", "cached_tokens"}, {"prompt_tokens_details", "cached_tokens"},
		{"output_tokens_details", "reasoning_tokens"}, {"completion_tokens_details", "reasoning_tokens"},
	} {
		if n, _, ok := media.WholeCount(u.Get(detail.object), detail.field); ok {
			reported[detail.object] = map[string]any{detail.field: n}
		}
	}
	return media.Usage{Prompt: in, Completion: out, Known: true}, reported
}

// planType reads the ChatGPT plan from the token's own claims, then the stored
// value: a plan changes while a stored one goes stale.
func planType(access string, account map[string]string) string {
	if p := claimText(access, "chatgpt_plan_type"); p != "" {
		return p
	}
	return strings.ToLower(strings.TrimSpace(account["chatgptPlanType"]))
}

// claimText reads one claim of a token's OpenAI auth block. gjson treats a dot
// as a path separator, so the claim's own dots are escaped.
func claimText(token, name string) string {
	c, ok := oauth.Claims(token)
	if !ok {
		return ""
	}
	return c.Get(`https://api\.openai\.com/auth.` + name).String()
}

// imageRefs collects the reference images in the client's order: each entry of
// `images`, then `image`.
func imageRefs(body gjson.Result) []string {
	var refs []string
	for _, item := range body.Get("images").Array() {
		if u := toDataURL(item.String()); u != "" {
			refs = append(refs, u)
		}
	}
	if u := toDataURL(body.Get("image").String()); u != "" {
		refs = append(refs, u)
	}
	return refs
}

// toDataURL leaves a data URL or an http address as it is and wraps a bare
// base64 as a png.
func toDataURL(v string) string {
	if v == "" {
		return ""
	}
	low := strings.ToLower(v)
	if strings.HasPrefix(low, "data:image/") || strings.HasPrefix(low, "http://") || strings.HasPrefix(low, "https://") {
		return v
	}
	return "data:image/png;base64," + v
}
