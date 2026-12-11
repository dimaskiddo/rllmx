package imaging

import (
	"context"
	"encoding/base64"
	"encoding/json"
	"errors"
	"mime"
	"mime/multipart"
	"net/http"
	"strings"
	"testing"

	"github.com/tidwall/gjson"

	"github.com/dimaskiddo/rllmx/internal/llm/media"
	"github.com/dimaskiddo/rllmx/internal/llm/upstream"
)

// fake answers media calls from a script and records them.
type fake struct {
	calls []string
	do    func(method, target string) (int, http.Header, []byte, error)
}

func (f *fake) Do(_ context.Context, method, target string, _ map[string]string, body []byte) (int, http.Header, []byte, error) {
	f.calls = append(f.calls, method+" "+target+" "+string(body))
	return f.do(method, target)
}

func png() []byte {
	return []byte("\x89PNG\r\n\x1a\nDATA")
}

func req(kind, provider, model string, cfg *upstream.MediaConfig, body string) media.Request {
	return media.Request{Kind: kind, Provider: provider, Model: model, ModelID: model, WireModel: model, Config: cfg, Credential: "KEY",
		Body: []byte(body), Account: map[string]string{"accountId": "acct"}}
}

func TestStabilitySendsMultipartAndReadsTheImage(t *testing.T) {
	f := &fake{do: func(string, string) (int, http.Header, []byte, error) {
		return 200, nil, []byte(`{"image":"QUJD"}`), nil
	}}
	cfg := &upstream.MediaConfig{BaseURL: "https://api.stability.ai/v2beta/stable-image/generate"}
	call, err := (Stability{}).Build(context.Background(), req(upstream.KindImage, "stability-ai", "sd3.5-large", cfg, `{"prompt":"a cat","size":"1024x1792"}`), f)
	if err != nil {
		t.Fatal(err)
	}
	if !strings.HasSuffix(call.URL, "/sd3") {
		t.Fatalf("url %s", call.URL)
	}
	_, params, err := mime.ParseMediaType(call.Header["Content-Type"])
	if err != nil {
		t.Fatal(err)
	}
	form, err := multipart.NewReader(strings.NewReader(string(call.Body)), params["boundary"]).ReadForm(1 << 20)
	if err != nil {
		t.Fatal(err)
	}
	if form.Value["prompt"][0] != "a cat" || form.Value["aspect_ratio"][0] != "9:16" || form.Value["output_format"][0] != "png" {
		t.Fatalf("%v", form.Value)
	}
	out, err := (Stability{}).Parse(context.Background(), media.Request{}, f, 200, nil, []byte(`{"image":"QUJD"}`))
	if err != nil || gjson.GetBytes(out.Body, "data.0.b64_json").String() != "QUJD" {
		t.Fatalf("%s %v", out.Body, err)
	}
}

func TestBlackForestLabsPollsItsOwnAddress(t *testing.T) {
	f := &fake{do: func(method, target string) (int, http.Header, []byte, error) {
		if method == http.MethodPost {
			return 200, nil, []byte(`{"polling_url":"https://api.bfl.ai/poll/1"}`), nil
		}
		return 200, nil, []byte(`{"status":"Ready","result":{"sample":"https://img/1.png"}}`), nil
	}}
	cfg := &upstream.MediaConfig{BaseURL: "https://api.bfl.ai/v1"}
	out, err := (BlackForestLabs{}).Parse(context.Background(), req(upstream.KindImage, "black-forest-labs", "flux-dev", cfg, ""), f, 200, nil, []byte(`{"polling_url":"https://api.bfl.ai/poll/1"}`))
	if err != nil || gjson.GetBytes(out.Body, "data.0.url").String() != "https://img/1.png" {
		t.Fatalf("%s %v", out.Body, err)
	}
}

func TestFalReadsTheQueueResult(t *testing.T) {
	f := &fake{do: func(_, target string) (int, http.Header, []byte, error) {
		switch {
		case strings.Contains(target, "/status/"):
			return 200, nil, []byte(`{"status":"COMPLETED"}`), nil
		case strings.Contains(target, "/result/"):
			return 200, nil, []byte(`{"images":[{"url":"https://img/2.png"}]}`), nil
		}
		return 404, nil, nil, nil
	}}
	body := []byte(`{"status_url":"https://queue.fal.run/status/1","response_url":"https://queue.fal.run/result/1"}`)
	out, err := (Fal{}).Parse(context.Background(), req(upstream.KindImage, "fal-ai", "fal-ai/flux/dev", &upstream.MediaConfig{BaseURL: "https://queue.fal.run"}, ""), f, 200, nil, body)
	if err != nil || gjson.GetBytes(out.Body, "data.0.url").String() != "https://img/2.png" {
		t.Fatalf("%s %v", out.Body, err)
	}
}

func TestHuggingFaceReadsBinaryAndMapsThePath(t *testing.T) {
	cfg := &upstream.MediaConfig{
		BaseURL:  "https://router.huggingface.co",
		ModelMap: map[string]upstream.ModelTarget{"hub/one": {Path: "fal/one"}},
	}
	call, err := (HuggingFace{}).Build(context.Background(), req(upstream.KindImage, "huggingface", "hub/one", cfg, `{"prompt":"hi"}`), nil)
	if err != nil || call.URL != "https://router.huggingface.co/fal/one" {
		t.Fatalf("%s %v", call.URL, err)
	}
	out, err := (HuggingFace{}).Parse(context.Background(), media.Request{}, nil, 200, nil, png())
	if err != nil {
		t.Fatal(err)
	}
	if b := gjson.GetBytes(out.Body, "data.0.b64_json").String(); b != base64.StdEncoding.EncodeToString(png()) {
		t.Fatalf("b64 %q", b)
	}
}

func TestSDWebUIReadsItsImages(t *testing.T) {
	cfg := &upstream.MediaConfig{BaseURL: "http://localhost:7860"}
	call, err := (SDWebUI{}).Build(context.Background(), req(upstream.KindImage, "sdwebui", "sdxl", cfg, `{"prompt":"hi","size":"1024x1024","n":2}`), nil)
	if err != nil || !strings.HasSuffix(call.URL, "/sdapi/v1/txt2img") {
		t.Fatalf("%s %v", call.URL, err)
	}
	var sent map[string]any
	if err := json.Unmarshal(call.Body, &sent); err != nil || sent["batch_size"].(float64) != 2 {
		t.Fatalf("%s %v", call.Body, err)
	}
	out, err := (SDWebUI{}).Parse(context.Background(), media.Request{}, nil, 200, nil, []byte(`{"images":["QQ=="]}`))
	if err != nil || gjson.GetBytes(out.Body, "data.0.b64_json").String() != "QQ==" {
		t.Fatalf("%s %v", out.Body, err)
	}
}

func TestRunwayPollsTheTask(t *testing.T) {
	f := &fake{do: func(_, target string) (int, http.Header, []byte, error) {
		if strings.Contains(target, "/tasks/") {
			return 200, nil, []byte(`{"status":"SUCCEEDED","output":["https://img/3.png"]}`), nil
		}
		return 404, nil, nil, nil
	}}
	cfg := &upstream.MediaConfig{BaseURL: "https://api.dev.runwayml.com/v1"}
	call, err := (Runway{}).Build(context.Background(), req(upstream.KindImage, "runwayml", "gen4_image", cfg, `{"prompt":"hi","size":"1024x1792"}`), f)
	if err != nil || !strings.HasSuffix(call.URL, "/text_to_image") || !strings.Contains(string(call.Body), `"ratio":"1024:1792"`) {
		t.Fatalf("%s %s %v", call.URL, call.Body, err)
	}
	out, err := (Runway{}).Parse(context.Background(), req(upstream.KindImage, "runwayml", "gen4_image", cfg, ""), f, 200, nil, []byte(`{"id":"t1"}`))
	if err != nil || gjson.GetBytes(out.Body, "data.0.url").String() != "https://img/3.png" {
		t.Fatalf("%s %v", out.Body, err)
	}
}

func TestCloudflareRequiresTheAccountAndReadsBinary(t *testing.T) {
	cfg := &upstream.MediaConfig{BaseURL: "https://api.cloudflare.com/client/v4/accounts"}
	if _, err := (Cloudflare{}).Build(context.Background(), media.Request{WireModel: "@cf/x", Config: cfg}, nil); err == nil {
		t.Fatal("a connection without an account was accepted")
	}
	call, err := (Cloudflare{}).Build(context.Background(), req(upstream.KindImage, "cloudflare-ai", "@cf/x", cfg, `{"prompt":"hi"}`), nil)
	if err != nil || !strings.Contains(call.URL, "/acct/ai/run/@cf/x") {
		t.Fatalf("%s %v", call.URL, err)
	}
	h := http.Header{}
	h.Set("Content-Type", "image/png")
	out, err := (Cloudflare{}).Parse(context.Background(), media.Request{}, nil, 200, h, png())
	if err != nil || gjson.GetBytes(out.Body, "data.0.b64_json").String() == "" {
		t.Fatalf("%s %v", out.Body, err)
	}
}

func TestNanoBananaPollsTheRecord(t *testing.T) {
	f := &fake{do: func(_, target string) (int, http.Header, []byte, error) {
		if strings.Contains(target, "record-info") {
			return 200, nil, []byte(`{"data":{"successFlag":1,"response":{"resultImageUrl":"https://img/4.png"}}}`), nil
		}
		return 404, nil, nil, nil
	}}
	cfg := &upstream.MediaConfig{BaseURL: "https://api.nanobananaapi.ai/api/v1/nanobanana/generate", PollURL: "https://api.nanobananaapi.ai/api/v1/nanobanana/record-info"}
	out, err := (NanoBanana{}).Parse(context.Background(), req(upstream.KindImage, "nanobanana", "nanobanana-pro", cfg, ""), f, 200, nil, []byte(`{"code":200,"data":{"taskId":"t9"}}`))
	if err != nil || gjson.GetBytes(out.Body, "data.0.url").String() != "https://img/4.png" {
		t.Fatalf("%s %v", out.Body, err)
	}
}

func TestRunwaySendsAVideoModelToImageToVideo(t *testing.T) {
	cfg := &upstream.MediaConfig{BaseURL: "https://api.dev.runwayml.com/v1"}
	r := media.Request{
		Kind: upstream.KindImage, Provider: "runwayml", Model: "gen4_turbo", WireModel: "gen4_turbo",
		Config: cfg, Credential: "KEY",
		Entry: upstream.Entry{Models: []upstream.Model{{ID: "gen4_turbo", Kind: upstream.KindVideo}}},
		Body:  []byte(`{"prompt":"hi","size":"1280x720","image":"https://src/1.png"}`),
	}
	call, err := (Runway{}).Build(context.Background(), r, nil)
	if err != nil {
		t.Fatal(err)
	}
	body := gjson.ParseBytes(call.Body)
	if !strings.HasSuffix(call.URL, "/image_to_video") || body.Get("promptImage").String() != "https://src/1.png" ||
		body.Get("duration").Int() != 5 || body.Get("ratio").String() != "1280:720" {
		t.Fatalf("%s %s", call.URL, call.Body)
	}
}

func hfCfg() *upstream.MediaConfig {
	return &upstream.MediaConfig{
		BaseURL: "https://router.huggingface.co",
		ModelMap: map[string]upstream.ModelTarget{
			"hub/schnell": {Path: "fal-ai/fal-ai/flux/schnell"},
			"hub/kontext": {Path: "fal-ai/fal-ai/flux-kontext/dev", Task: "image-to-image", ImageField: "image_url"},
			"hub/edit":    {Path: "fal-ai/fal-ai/flux-2/edit", Task: "image-to-image"},
			"hub/legacy":  {Path: "hf-inference/models/some/model"},
			"hub/legacyi": {Path: "hf-inference/models/some/img", Task: "image-to-image"},
		},
	}
}

func hfBuild(t *testing.T, model, body string) (media.Call, error) {
	t.Helper()
	return (HuggingFace{}).Build(context.Background(), req(upstream.KindImage, "huggingface", model, hfCfg(), body), &fake{do: func(_, _ string) (int, http.Header, []byte, error) { return 404, nil, nil, nil }})
}

// A model the router serves through fal takes fal's own body: the prompt as
// "prompt", a synchronous answer, the count and the size in fal's names.
func TestAFalPathTakesFalsOwnBody(t *testing.T) {
	call, err := hfBuild(t, "hub/schnell", `{"prompt":"a cat","n":3,"size":"1024x768"}`)
	if err != nil {
		t.Fatal(err)
	}
	if call.URL != "https://router.huggingface.co/fal-ai/fal-ai/flux/schnell" || call.Header["Authorization"] != "Bearer KEY" {
		t.Fatalf("%s %v", call.URL, call.Header)
	}
	b := call.Body
	if gjson.GetBytes(b, "prompt").String() != "a cat" || !gjson.GetBytes(b, "sync_mode").Bool() ||
		gjson.GetBytes(b, "num_images").Int() != 3 || gjson.GetBytes(b, "image_size.width").Int() != 1024 || gjson.GetBytes(b, "image_size.height").Int() != 768 {
		t.Fatalf("%s", b)
	}
	if gjson.GetBytes(b, "inputs").Exists() {
		t.Errorf("the legacy body was sent to a fal path: %s", b)
	}
}

func TestFalCountAndSizeAreSentOnlyWhenTheyMeanSomething(t *testing.T) {
	for name, body := range map[string]string{
		"one image":       `{"prompt":"p","n":1}`,
		"no count":        `{"prompt":"p"}`,
		"a zero count":    `{"prompt":"p","n":0}`,
		"a fraction":      `{"prompt":"p","n":2.5}`,
		"a text count":    `{"prompt":"p","n":"3"}`,
		"auto size":       `{"prompt":"p","size":"auto"}`,
		"a bad size":      `{"prompt":"p","size":"big"}`,
		"a negative size": `{"prompt":"p","size":"-5x10"}`,
	} {
		call, err := hfBuild(t, "hub/schnell", body)
		if err != nil {
			t.Fatalf("%s: %v", name, err)
		}
		if gjson.GetBytes(call.Body, "num_images").Exists() || gjson.GetBytes(call.Body, "image_size").Exists() {
			t.Errorf("%s: %s", name, call.Body)
		}
	}
}

func TestAFalEditNamesItsSourceTheWayItsModelReadsIt(t *testing.T) {
	const data = "data:image/png;base64,QUJD"
	call, err := hfBuild(t, "hub/edit", `{"prompt":"p","image":"`+data+`"}`)
	if err != nil {
		t.Fatal(err)
	}
	if gjson.GetBytes(call.Body, "image_urls.0").String() != data || gjson.GetBytes(call.Body, "image_url").Exists() {
		t.Fatalf("an edit model reads image_urls: %s", call.Body)
	}
	call, err = hfBuild(t, "hub/kontext", `{"prompt":"p","image":"`+data+`"}`)
	if err != nil {
		t.Fatal(err)
	}
	if gjson.GetBytes(call.Body, "image_url").String() != data || gjson.GetBytes(call.Body, "image_urls").Exists() {
		t.Fatalf("Kontext reads one image_url: %s", call.Body)
	}
	// Every source image goes to a model that takes a list; a model that takes one takes the first.
	call, err = hfBuild(t, "hub/edit", `{"prompt":"p","image":"`+data+`","images":["data:image/png;base64,REVG","https://img.example/x.png"]}`)
	if err != nil || len(gjson.GetBytes(call.Body, "image_urls").Array()) != 3 {
		t.Fatalf("%s %v", call.Body, err)
	}
	if got := gjson.GetBytes(call.Body, "image_urls.2").String(); got != "https://img.example/x.png" {
		t.Errorf("a remote source is handed on as the address fal fetches itself: %q", got)
	}
}

func TestAFalSourceThatIsBareBase64BecomesADataURI(t *testing.T) {
	call, err := hfBuild(t, "hub/kontext", `{"prompt":"p","image":"QUJD"}`)
	if err != nil || gjson.GetBytes(call.Body, "image_url").String() != "data:image/png;base64,QUJD" {
		t.Fatalf("%s %v", call.Body, err)
	}
}

func TestAnEditWithNoSourceImageIsARefusalOnBothShapes(t *testing.T) {
	for _, model := range []string{"hub/edit", "hub/kontext", "hub/legacyi"} {
		_, err := hfBuild(t, model, `{"prompt":"p"}`)
		var bad *media.BadRequest
		if err == nil || !errors.As(err, &bad) {
			t.Errorf("%s: %v", model, err)
		}
	}
}

// A path that is not fal's, and a connection's own endpoint, keep the body the
// router and a self-hosted server have always read.
func TestAPathThatIsNotFalAndAnEndpointOfTheAccountsOwnKeepTheLegacyBody(t *testing.T) {
	call, err := hfBuild(t, "hub/legacy", `{"prompt":"hi"}`)
	if err != nil || gjson.GetBytes(call.Body, "inputs").String() != "hi" || gjson.GetBytes(call.Body, "sync_mode").Exists() {
		t.Fatalf("%s %v", call.Body, err)
	}
	r := req(upstream.KindImage, "huggingface", "anything", hfCfg(), `{"prompt":"hi"}`)
	r.ModelID = "my-model"
	r.Account = map[string]string{"baseUrl": "http://tgi.local:8080/"}
	call, err = (HuggingFace{}).Build(context.Background(), r, nil)
	if err != nil || call.URL != "http://tgi.local:8080/my-model" || gjson.GetBytes(call.Body, "inputs").String() != "hi" {
		t.Fatalf("%s %s %v", call.URL, call.Body, err)
	}
	// Even a model the map says is fal's: the endpoint is the account's, so its own shape.
	r.ModelID = "hub/schnell"
	call, err = (HuggingFace{}).Build(context.Background(), r, nil)
	if err != nil || gjson.GetBytes(call.Body, "inputs").String() != "hi" || gjson.GetBytes(call.Body, "sync_mode").Exists() {
		t.Fatalf("%s %v", call.Body, err)
	}
}

func TestAnEditOnTheLegacyShapeStillSendsTheImageAsBase64(t *testing.T) {
	call, err := hfBuild(t, "hub/legacyi", `{"prompt":"p","image":"data:image/png;base64,QUJD"}`)
	if err != nil || gjson.GetBytes(call.Body, "inputs").String() != "QUJD" || gjson.GetBytes(call.Body, "parameters.prompt").String() != "p" {
		t.Fatalf("%s %v", call.Body, err)
	}
}

func TestACustomEndpointWithAnAddressInTheModelIsRefused(t *testing.T) {
	for _, m := range []string{"a/../b", "a//b", "a?x=1", "a#f"} {
		r := req(upstream.KindImage, "huggingface", m, hfCfg(), `{"prompt":"p"}`)
		r.ModelID = m
		r.Account = map[string]string{"baseUrl": "http://tgi.local:8080"}
		if _, err := (HuggingFace{}).Build(context.Background(), r, nil); err == nil {
			t.Errorf("%q was accepted", m)
		}
	}
}

func TestFalAnswersItsImagesAsDataURIsOrAddresses(t *testing.T) {
	const pngB64, jpgB64 = "iVBORw0KGgpEQVRB", "/9j/4EpGSUY="
	jsonHdr := http.Header{"Content-Type": {"application/json; charset=utf-8"}}
	two := media.Request{Body: []byte(`{"prompt":"p","n":2}`)}
	out, err := (HuggingFace{}).Parse(context.Background(), two, nil, 200, jsonHdr,
		[]byte(`{"images":[{"url":"data:image/png;base64,`+pngB64+`"},{"url":"data:image/jpeg;base64,`+jpgB64+`"}]}`))
	if err != nil || len(gjson.GetBytes(out.Body, "data").Array()) != 2 ||
		gjson.GetBytes(out.Body, "data.0.b64_json").String() != pngB64 || gjson.GetBytes(out.Body, "data.1.b64_json").String() != jpgB64 {
		t.Fatalf("%s %v", out.Body, err)
	}
	// A single image object is the same answer.
	out, err = (HuggingFace{}).Parse(context.Background(), media.Request{}, nil, 200, jsonHdr, []byte(`{"image":{"url":"data:image/png;base64,`+pngB64+`"}}`))
	if err != nil || gjson.GetBytes(out.Body, "data.0.b64_json").String() != pngB64 {
		t.Fatalf("%s %v", out.Body, err)
	}
	// An image given as a bare string address is read the same way.
	out, err = (HuggingFace{}).Parse(context.Background(), media.Request{}, nil, 200, jsonHdr, []byte(`{"images":["data:image/png;base64,`+pngB64+`"]}`))
	if err != nil || gjson.GetBytes(out.Body, "data.0.b64_json").String() != pngB64 {
		t.Fatalf("%s %v", out.Body, err)
	}
	// An address is fetched through the client and its bytes come back as base64.
	f := &fake{do: func(_, target string) (int, http.Header, []byte, error) {
		if target == "https://93.184.216.34/out.png" {
			return 200, http.Header{"Content-Type": {"image/png"}}, png(), nil
		}
		return 404, nil, nil, nil
	}}
	out, err = (HuggingFace{}).Parse(context.Background(), media.Request{}, f, 200, jsonHdr, []byte(`{"images":[{"url":"https://93.184.216.34/out.png"}]}`))
	if err != nil || gjson.GetBytes(out.Body, "data.0.b64_json").String() != base64.StdEncoding.EncodeToString(png()) {
		t.Fatalf("%s %v", out.Body, err)
	}
}

// One image that cannot be read does not cost the others.
func TestAFalAnswerKeepsTheImagesItCouldReadWhenOneFails(t *testing.T) {
	const pngB64 = "iVBORw0KGgpEQVRB"
	jsonHdr := http.Header{"Content-Type": {"application/json"}}
	out, err := (HuggingFace{}).Parse(context.Background(), media.Request{}, nil, 200, jsonHdr,
		[]byte(`{"images":[{"url":"data:text/plain;base64,QUJD"},{"url":"data:image/png;base64,`+pngB64+`"}]}`))
	if err != nil || len(gjson.GetBytes(out.Body, "data").Array()) != 1 || gjson.GetBytes(out.Body, "data.0.b64_json").String() != pngB64 {
		t.Fatalf("%s %v", out.Body, err)
	}
}

// The request asked for n images; a provider that sends more is not followed to
// fetch each address it names.
func TestAnAnswerIsReadOnlyUpToTheImagesTheRequestAskedFor(t *testing.T) {
	const pngB64 = "iVBORw0KGgpEQVRB"
	one := `{"url":"data:image/png;base64,` + pngB64 + `"}`
	answer := []byte(`{"images":[` + one + `,` + one + `,` + one + `]}`)
	for body, want := range map[string]int{`{"prompt":"p"}`: 1, `{"prompt":"p","n":2}`: 2, `{"prompt":"p","n":3}`: 3} {
		out, err := (HuggingFace{}).Parse(context.Background(), media.Request{Body: []byte(body)}, nil, 200, nil, answer)
		if err != nil || len(gjson.GetBytes(out.Body, "data").Array()) != want {
			t.Errorf("%s: %s %v", body, out.Body, err)
		}
	}
}

// A cancel while an image is fetched is the request ending, not an answer with no
// image and not a malformed request.
func TestACancelWhileTheAnswerImageIsFetchedEndsTheRequest(t *testing.T) {
	ctx, cancel := context.WithCancel(context.Background())
	f := &fake{do: func(string, string) (int, http.Header, []byte, error) {
		cancel()
		return 0, nil, nil, ctx.Err()
	}}
	_, err := (HuggingFace{}).Parse(ctx, media.Request{}, f, 200, nil, []byte(`{"images":[{"url":"https://93.184.216.34/out.png"}]}`))
	if !errors.Is(err, context.Canceled) {
		t.Fatalf("%v", err)
	}
	ctx, cancel = context.WithCancel(context.Background())
	f = &fake{do: func(string, string) (int, http.Header, []byte, error) {
		cancel()
		return 0, nil, nil, ctx.Err()
	}}
	r := req(upstream.KindImage, "huggingface", "hub/legacyi", hfCfg(), `{"prompt":"p","image":"https://93.184.216.34/in.png"}`)
	_, err = (HuggingFace{}).Build(ctx, r, f)
	var bad *media.BadRequest
	if !errors.Is(err, context.Canceled) || errors.As(err, &bad) {
		t.Fatalf("a cancelled build was reported as the client's mistake: %v", err)
	}
}

func TestAFalAnswerWithNoUsableImageIsAnErrorNotAnEmptyList(t *testing.T) {
	jsonHdr := http.Header{"Content-Type": {"application/json"}}
	for name, body := range map[string]string{
		"no images":      `{"images":[]}`,
		"no field":       `{"detail":"x"}`,
		"an empty url":   `{"images":[{"url":""}]}`,
		"not an image":   `{"images":[{"url":"data:text/plain;base64,QUJD"}]}`,
		"a bad data uri": `{"images":[{"url":"data:image/png;base64,!!!"}]}`,
		"not JSON":       `not json`,
	} {
		if out, err := (HuggingFace{}).Parse(context.Background(), media.Request{}, nil, 200, jsonHdr, []byte(body)); err == nil {
			t.Errorf("%s: %s", name, out.Body)
		}
	}
	if _, err := (HuggingFace{}).Parse(context.Background(), media.Request{}, nil, 500, jsonHdr, []byte(`{"images":[{"url":"data:image/png;base64,QUJD"}]}`)); err == nil {
		t.Error("a refusal carrying an image field was served as an image")
	}
}

// An address in a provider's answer is fetched through the guarded client, so a
// provider cannot make the router read an internal address.
func TestAnAddressInAnAnswerIsNeverFetchedFromAPrivateHost(t *testing.T) {
	fetched := 0
	f := &fake{do: func(_, _ string) (int, http.Header, []byte, error) { fetched++; return 200, nil, png(), nil }}
	jsonHdr := http.Header{"Content-Type": {"application/json"}}
	for _, u := range []string{"http://127.0.0.1/x.png", "http://169.254.169.254/latest/meta-data", "http://10.0.0.5/x.png", "http://[::1]/x.png"} {
		if out, err := (HuggingFace{}).Parse(context.Background(), media.Request{}, f, 200, jsonHdr, []byte(`{"images":[{"url":"`+u+`"}]}`)); err == nil {
			t.Errorf("%s: served %s", u, out.Body)
		}
	}
	if fetched != 0 {
		t.Fatalf("%d fetches reached a private address", fetched)
	}
}

func TestABinaryAnswerIsStillReadWhateverTheHeaderSays(t *testing.T) {
	for _, hdr := range []http.Header{nil, {"Content-Type": {"image/png"}}, {"Content-Type": {"application/octet-stream"}}} {
		out, err := (HuggingFace{}).Parse(context.Background(), media.Request{}, nil, 200, hdr, png())
		if err != nil || gjson.GetBytes(out.Body, "data.0.b64_json").String() != base64.StdEncoding.EncodeToString(png()) {
			t.Errorf("%v: %s %v", hdr, out.Body, err)
		}
	}
	if _, err := (HuggingFace{}).Parse(context.Background(), media.Request{}, nil, 200, nil, []byte("neither json nor an image")); err == nil {
		t.Error("garbage was served as an image")
	}
}

// The map says a model is an edit; an account's own endpoint still reads it as
// one, with the image as base64 and the prompt under parameters.
func TestACustomEndpointKeepsTheEditTaskTheMapNamesForTheModel(t *testing.T) {
	r := req(upstream.KindImage, "huggingface", "hub/legacyi", hfCfg(), `{"prompt":"p","image":"data:image/png;base64,QUJD"}`)
	r.ModelID = "hub/legacyi"
	r.Account = map[string]string{"baseUrl": "http://tgi.local:8080"}
	call, err := (HuggingFace{}).Build(context.Background(), r, nil)
	if err != nil || gjson.GetBytes(call.Body, "inputs").String() != "QUJD" || gjson.GetBytes(call.Body, "parameters.prompt").String() != "p" {
		t.Fatalf("%s %v", call.Body, err)
	}
	r.Body = []byte(`{"prompt":"p"}`)
	if _, err := (HuggingFace{}).Build(context.Background(), r, nil); err == nil {
		t.Fatal("an edit on a custom endpoint with no source image was accepted")
	}
}

func TestAnAnswerThatIsAnErrorStatusIsRefusedWhateverItHolds(t *testing.T) {
	for _, status := range []int{400, 401, 429, 500, 502} {
		if _, err := (HuggingFace{}).Parse(context.Background(), media.Request{}, nil, status, nil, png()); err == nil {
			t.Errorf("%d: an image body was served for a refusal", status)
		}
	}
	var pe *media.ProviderError
	_, err := (HuggingFace{}).Parse(context.Background(), media.Request{}, nil, 429, nil, png())
	if !errors.As(err, &pe) || pe.Status != 429 {
		t.Errorf("the status is kept for the account's rules: %v", err)
	}
}

func TestAnAnswerThatIsValidJSONOnlyBecauseItIsNotAnImageIsStillRefused(t *testing.T) {
	for name, body := range map[string]string{"a string": `"x"`, "a number": `5`, "null": `null`, "an object": `{}`, "an empty array": `[]`} {
		if _, err := (HuggingFace{}).Parse(context.Background(), media.Request{}, nil, 200, nil, []byte(body)); err == nil {
			t.Errorf("%s was served as an image", name)
		}
	}
}

func TestAFalAnswerThatPutsASingleImageUnderImageIsRead(t *testing.T) {
	out, err := (HuggingFace{}).Parse(context.Background(), media.Request{}, nil, 200, nil, []byte(`{"image":"data:image/png;base64,iVBORw0KGgpEQVRB"}`))
	if err != nil || gjson.GetBytes(out.Body, "data.0.b64_json").String() != "iVBORw0KGgpEQVRB" {
		t.Fatalf("%s %v", out.Body, err)
	}
	out, err = (HuggingFace{}).Parse(context.Background(), media.Request{Body: []byte(`{"n":2}`)}, nil, 200, nil, []byte(`{"images":[{"url":"data:image/png;base64,iVBORw0KGgpEQVRB"}],"image":{"url":"data:image/jpeg;base64,/9j/4EpGSUY="}}`))
	if err != nil || len(gjson.GetBytes(out.Body, "data").Array()) != 2 {
		t.Fatalf("a list and a single image are both read: %s %v", out.Body, err)
	}
}
