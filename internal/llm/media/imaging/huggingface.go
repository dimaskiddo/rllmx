package imaging

import (
	"context"
	"encoding/base64"
	"errors"
	"net/http"
	"strings"

	"github.com/tidwall/gjson"

	"github.com/dimaskiddo/rllmx/internal/llm/media"
	"github.com/dimaskiddo/rllmx/internal/llm/upstream"
	"github.com/dimaskiddo/rllmx/internal/platform/codec"
)

// HuggingFace speaks the router's image path: <base>/<mapped path>. The router
// forwards the body to the provider as it is, so a path served by fal takes fal's
// own JSON and answers JSON, while a self-hosted endpoint keeps the body and the
// raw bytes the Inference API had.
type HuggingFace struct{}

// Kind is the service it serves.
func (HuggingFace) Kind() string { return upstream.KindImage }

// Build resolves the router path and the body for the model's path and task.
func (HuggingFace) Build(ctx context.Context, r media.Request, c media.Client) (media.Call, error) {
	target, mapped, err := hfTarget(r)
	if err != nil {
		return media.Call{}, err
	}
	// A custom endpoint carries no mapped path, so only the router's own fal paths
	// reach the fal body.
	fal := strings.HasPrefix(mapped.Path, "fal-ai/")
	body := gjson.ParseBytes(r.Body)
	edit := mapped.Task == "image-to-image"
	sources := hfSources(body)
	if edit && len(sources) == 0 {
		return media.Call{}, media.BadRequestf("the model needs a source image")
	}
	var payload []byte
	switch {
	case fal:
		payload, err = hfFalBody(body, mapped, sources)
	case edit:
		var source string
		if source, err = media.InlineImage(ctx, c, sources[0]); err == nil {
			payload, err = codec.Marshal(map[string]any{"inputs": source, "parameters": map[string]string{"prompt": body.Get("prompt").String()}})
		}
	default:
		payload, err = codec.Marshal(map[string]string{"inputs": body.Get("prompt").String()})
	}
	if err != nil {
		var bad *media.BadRequest
		if errors.As(err, &bad) || ctx.Err() != nil {
			return media.Call{}, err
		}
		return media.Call{}, media.BadRequestf("the request cannot be built")
	}
	h := map[string]string{"Content-Type": "application/json", "Accept": "application/json"}
	if r.Credential != "" {
		h["Authorization"] = "Bearer " + r.Credential
	}
	return media.Call{Method: http.MethodPost, URL: target, Header: h, Body: payload}, nil
}

// hfTarget is the address the call goes to and the model's map entry. The map is
// keyed by the model's own id: the pipeline's wire id is already the mapped path.
func hfTarget(r media.Request) (string, upstream.ModelTarget, error) {
	id := r.ModelID
	if custom := strings.TrimRight(r.Account["baseUrl"], "/"); custom != "" {
		if strings.Contains(id, "..") || strings.Contains(id, "//") || strings.ContainsAny(id, "?#") {
			return "", upstream.ModelTarget{}, media.BadRequestf("the model names an address")
		}
		// An account's own endpoint knows its own models: the map says nothing
		// about it, only whether the model is an edit.
		mapped := upstream.ModelTarget{}
		if r.Config != nil {
			mapped.Task = r.Config.ModelMap[id].Task
		}
		return custom + "/" + id, mapped, nil
	}
	base := media.BaseURL(r)
	if base == "" || r.Config == nil {
		return "", upstream.ModelTarget{}, media.BadRequestf("the provider names no address")
	}
	t, ok := r.Config.ModelMap[id]
	if !ok || t.Path == "" {
		return "", upstream.ModelTarget{}, media.BadRequestf("the provider does not know that model")
	}
	if t.Task == "" {
		t.Task = "text-to-image"
	}
	return base + "/" + t.Path, t, nil
}

// hfSources are the request's source images: "image", then "images", in order.
func hfSources(body gjson.Result) []string {
	var out []string
	add := func(v gjson.Result) {
		if v.Type == gjson.String && strings.TrimSpace(v.String()) != "" {
			out = append(out, strings.TrimSpace(v.String()))
		}
	}
	add(body.Get("image"))
	for _, v := range body.Get("images").Array() {
		add(v)
	}
	return out
}

// hfFalBody is fal's own request: the prompt, the answer inline, and the count, the
// size and the source images in the names fal reads.
func hfFalBody(body gjson.Result, t upstream.ModelTarget, sources []string) ([]byte, error) {
	req := map[string]any{"prompt": body.Get("prompt").String(), "sync_mode": true}
	if n := body.Get("n"); n.Type == gjson.Number && n.Float() == float64(int(n.Int())) && n.Int() > 1 {
		req["num_images"] = n.Int()
	}
	if w, h := media.SizeToDimensions(body.Get("size").String()); w > 0 && h > 0 {
		req["image_size"] = map[string]int{"width": w, "height": h}
	}
	if t.Task == "image-to-image" {
		refs := make([]string, len(sources))
		for i, s := range sources {
			refs[i] = falImageRef(s)
		}
		if t.ImageField == "image_url" {
			req["image_url"] = refs[0]
		} else {
			req["image_urls"] = refs
		}
	}
	return codec.Marshal(req)
}

// falImageRef is a source image as fal reads it: an address or a data URI as it
// came, and bare base64 as a PNG data URI.
func falImageRef(s string) string {
	if strings.HasPrefix(s, "http://") || strings.HasPrefix(s, "https://") || strings.HasPrefix(s, "data:") {
		return s
	}
	return "data:image/png;base64," + s
}

// Parse reads the answer: fal's JSON, whose images are data URIs or addresses, or
// the raw image bytes a self-hosted endpoint sends. The body decides, not the
// header, because a provider may label either wrongly.
func (HuggingFace) Parse(ctx context.Context, r media.Request, c media.Client, status int, _ http.Header, body []byte) (media.Response, error) {
	if status < 200 || status > 299 {
		return media.Response{}, &media.ProviderError{Status: status, Text: "the provider refused the image"}
	}
	if b64, _ := media.BinaryImage(body); b64 != "" {
		return imageList([]string{b64}), nil
	}
	var out []string
	refs := gjson.GetBytes(body, "images").Array()
	if one := gjson.GetBytes(body, "image"); one.Exists() {
		refs = append(refs, one)
	}
	// The request's count bounds the answer: a provider that names more addresses
	// is not followed to every one of them.
	want := max(int(gjson.GetBytes(r.Body, "n").Int()), 1)
	for _, ref := range refs {
		if len(out) >= want {
			break
		}
		u := ref.String()
		if ref.IsObject() {
			u = ref.Get("url").String()
		}
		b64, err := hfImage(ctx, c, u)
		if err != nil {
			return media.Response{}, err
		}
		if b64 != "" {
			out = append(out, b64)
		}
	}
	if len(out) == 0 {
		return media.Response{}, &media.ProviderError{Status: http.StatusBadGateway, Text: "the provider answered no image"}
	}
	return imageList(out), nil
}

// hfImage is one answer image as base64: a data URI is decoded and checked to be an
// image, an address is fetched through the guarded client, anything else is nothing.
// Only the request ending is an error; an image that cannot be read is skipped.
func hfImage(ctx context.Context, c media.Client, u string) (string, error) {
	switch {
	case strings.HasPrefix(u, "data:"):
		// No ";base64," marker leaves the whole URI to decode, which is not base64.
		_, data, _ := strings.Cut(u, ";base64,")
		raw, err := base64.StdEncoding.DecodeString(data)
		if err != nil {
			return "", nil
		}
		b64, _ := media.BinaryImage(raw)
		return b64, nil
	case strings.HasPrefix(u, "https://"), strings.HasPrefix(u, "http://"):
		b64, err := media.FetchImage(ctx, c, u)
		if ctx.Err() != nil {
			return "", ctx.Err()
		}
		if err != nil {
			return "", nil
		}
		return b64, nil
	}
	return "", nil
}
