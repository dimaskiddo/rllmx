// Package voyage serves Voyage AI's embeddings API with its own request fields
// and token accounting.
package voyage

import (
	"context"
	"net/http"
	"net/url"
	"slices"
	"strconv"
	"strings"

	"github.com/tidwall/gjson"
	"github.com/tidwall/sjson"

	"github.com/dimaskiddo/rllmx/internal/llm/media"
	"github.com/dimaskiddo/rllmx/internal/llm/upstream"
)

const (
	maxInputs      = 1000
	defaultDim     = 1024
	maxSafeInteger = 9007199254740991
)

// Embeddings speaks Voyage's embeddings body.
type Embeddings struct{}

// Kind is the service it serves.
func (Embeddings) Kind() string { return upstream.KindEmbedding }

// Build makes the embeddings call.
func (Embeddings) Build(_ context.Context, r media.Request, _ media.Client) (media.Call, error) {
	base := media.BaseURL(r)
	if base == "" {
		return media.Call{}, media.BadRequestf("the provider names no address")
	}
	if !strings.HasSuffix(base, "/embeddings") {
		base += "/embeddings"
	}
	if !gjson.ValidBytes(r.Body) || !gjson.ParseBytes(r.Body).IsObject() {
		return media.Call{}, media.BadRequestf("the request body is not JSON")
	}
	body := gjson.ParseBytes(r.Body)
	input := body.Get("input")
	switch {
	case input.Type == gjson.String:
	case input.IsArray():
		items := input.Array()
		if len(items) < 1 || len(items) > maxInputs {
			return media.Call{}, media.BadRequestf("Voyage input must contain 1 to 1000 strings")
		}
		for _, item := range items {
			if item.Type != gjson.String {
				return media.Call{}, media.BadRequestf("Voyage input must contain 1 to 1000 strings")
			}
		}
	default:
		return media.Call{}, media.BadRequestf("Voyage input must contain 1 to 1000 strings")
	}

	modelID := r.WireModel
	if modelID == "" {
		modelID = r.ModelID
	}
	if modelID == "" {
		modelID = r.Model
	}
	out, err := setField([]byte("{}"), "model", modelID)
	if err != nil {
		return media.Call{}, err
	}
	if out, err = sjson.SetRawBytes(out, "input", []byte(input.Raw)); err != nil {
		return media.Call{}, media.BadRequestf("the request cannot be built")
	}

	if it := body.Get("input_type"); it.Exists() && it.Type != gjson.Null {
		if it.Type != gjson.String {
			return media.Call{}, media.BadRequestf("Voyage input_type must be query or document")
		}
		kind := strings.ToLower(strings.TrimSpace(it.String()))
		if kind != "query" && kind != "document" {
			return media.Call{}, media.BadRequestf("Voyage input_type must be query or document")
		}
		if out, err = setField(out, "input_type", kind); err != nil {
			return media.Call{}, err
		}
	}

	if ef := body.Get("encoding_format"); ef.Exists() && ef.Type != gjson.Null {
		if ef.Type != gjson.String {
			return media.Call{}, media.BadRequestf("Voyage encoding_format must be float or base64")
		}
		switch strings.TrimSpace(ef.String()) {
		case "base64":
			if out, err = setField(out, "encoding_format", "base64"); err != nil {
				return media.Call{}, err
			}
		case "", "float":
		default:
			return media.Call{}, media.BadRequestf("Voyage encoding_format must be float or base64")
		}
	}

	if dv := body.Get("dimensions"); dv.Exists() && dv.Type != gjson.Null && !(dv.Type == gjson.String && strings.TrimSpace(dv.String()) == "") {
		size, ok := dimensionValue(dv)
		if !ok {
			return media.Call{}, media.BadRequestf("Unsupported dimensions for this Voyage model")
		}
		entry, found := voyageModel(r.Entry.Models, modelID)
		if !found {
			if size != defaultDim {
				return media.Call{}, media.BadRequestf("Unsupported dimensions for this Voyage model")
			}
		} else if slices.Contains(entry.OutputDimensions, size) {
			if out, err = setField(out, "output_dimension", size); err != nil {
				return media.Call{}, err
			}
		} else if size != defaultDim {
			return media.Call{}, media.BadRequestf("Unsupported dimensions for this Voyage model")
		}
	}

	q := url.Values{}
	h := media.Headers(r, q)
	h["Content-Type"] = "application/json"
	return media.Call{Method: http.MethodPost, URL: media.WithQuery(base, q), Header: h, Body: out}, nil
}

func setField(out []byte, path string, v any) ([]byte, error) {
	next, err := sjson.SetBytes(out, path, v)
	if err != nil {
		return nil, media.BadRequestf("the request cannot be built")
	}
	return next, nil
}

func dimensionValue(v gjson.Result) (int, bool) {
	switch v.Type {
	case gjson.Number:
		if v.Float() != float64(v.Int()) || v.Int() <= 0 || v.Int() > upstream.MaxDimension {
			return 0, false
		}
		return int(v.Int()), true
	case gjson.String:
		raw := strings.TrimSpace(v.String())
		if raw == "" {
			return 0, true
		}
		n, err := strconv.Atoi(raw)
		if err != nil || n <= 0 || n > upstream.MaxDimension {
			return 0, false
		}
		return n, true
	}
	return 0, false
}

func voyageModel(models []upstream.Model, id string) (upstream.Model, bool) {
	for _, m := range models {
		if m.ID == id {
			return m, true
		}
	}
	return upstream.Model{}, false
}

// Parse reads the list and normalizes Voyage's total-token accounting.
func (Embeddings) Parse(_ context.Context, _ media.Request, _ media.Client, status int, header http.Header, body []byte) (media.Response, error) {
	if status < 200 || status > 299 {
		return media.Response{}, &media.ProviderError{Status: status, Text: "the provider refused the embedding"}
	}
	if !gjson.ValidBytes(body) || !gjson.ParseBytes(body).IsObject() {
		return media.Response{}, &media.ProviderError{Status: http.StatusBadGateway, Text: "the provider answered no list"}
	}
	out := body
	if u := gjson.GetBytes(body, "usage"); u.IsObject() {
		total := u.Get("total_tokens")
		if total.Type == gjson.Number && total.Int() >= 0 && total.Int() <= maxSafeInteger &&
			total.Float() == float64(total.Int()) && !u.Get("estimated").Bool() &&
			!present(u, "completion_tokens") && !present(u, "output_tokens") &&
			!present(u, "prompt_tokens") && !present(u, "input_tokens") {
			if next, err := sjson.SetBytes(out, "usage.prompt_tokens", total.Int()); err == nil {
				out = next
			}
		}
	}
	res, err := media.PassJSON(status, header, out, "the provider answered no list")
	if err != nil {
		return media.Response{}, err
	}
	return res, nil
}

func present(usage gjson.Result, name string) bool {
	v := usage.Get(name)
	return v.Exists() && v.Type != gjson.Null
}
