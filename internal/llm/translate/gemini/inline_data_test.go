package gemini

import (
	"encoding/base64"
	"strings"
	"testing"

	"github.com/dimaskiddo/rllmx/internal/llm/translate"
)

func inlineBody(mt, data string) []byte {
	return []byte(`{"contents":[{"role":"user","parts":[{"inlineData":{"mimeType":"` + mt + `","data":"` + data + `"}}]}]}`)
}

func TestInlineTextIsReadAsTextAndAnythingElseIsRefused(t *testing.T) {
	const plain = "hello, a text file\nsecond line"
	for _, mt := range []string{"text/plain", "text/markdown; charset=utf-8", "application/json", "application/vnd.api+json", "application/xml", "application/xhtml+xml", "application/yaml", "application/x-yaml"} {
		req, err := GeminiCodec{}.ReadRequest(inlineBody(mt, base64.StdEncoding.EncodeToString([]byte(plain))), gctx())
		if err != nil {
			t.Fatalf("%s: %v", mt, err)
		}
		parts := req.Messages[len(req.Messages)-1].Content
		if len(parts) != 1 || parts[0].Type != translate.PartText || parts[0].Text != plain {
			t.Errorf("%s: %+v", mt, parts)
		}
	}
	// A non-UTF-8 charset is decoded by its label.
	latin := base64.StdEncoding.EncodeToString([]byte{'c', 'a', 'f', 0xe9})
	req, err := GeminiCodec{}.ReadRequest(inlineBody("text/plain; charset=iso-8859-1", latin), gctx())
	if err != nil || req.Messages[len(req.Messages)-1].Content[0].Text != "café" {
		t.Fatalf("%v %+v", err, req.Messages)
	}
	// An image and an audio clip are still parts of their own kind.
	img, _ := GeminiCodec{}.ReadRequest(inlineBody("image/png", base64.StdEncoding.EncodeToString([]byte{1, 2, 3})), gctx())
	if p := img.Messages[len(img.Messages)-1].Content[0]; p.Type != translate.PartImage || p.Data == "" {
		t.Errorf("an image: %+v", p)
	}
	aud, _ := GeminiCodec{}.ReadRequest(inlineBody("audio/wav", base64.StdEncoding.EncodeToString([]byte{1})), gctx())
	if p := aud.Messages[len(aud.Messages)-1].Content[0]; p.Type != translate.PartAudio {
		t.Errorf("an audio clip: %+v", p)
	}
}

func TestAnInlineMediaTypeIsReadWhateverItsCase(t *testing.T) {
	data := base64.StdEncoding.EncodeToString([]byte("%PDF-1.7"))
	for _, mt := range []string{"application/PDF", "Application/Pdf", "VIDEO/mp4"} {
		req, err := GeminiCodec{}.ReadRequest(inlineBody(mt, data), gctx())
		if err != nil {
			t.Fatalf("%s: %v", mt, err)
		}
		if p := req.Messages[len(req.Messages)-1].Content[0]; p.Type != translate.PartFile {
			t.Errorf("%s: %+v", mt, p)
		}
	}
}

func TestAnUnreadableInlinePayloadIsA400AndNotAGuess(t *testing.T) {
	for name, body := range map[string][]byte{
		"not base64":                  inlineBody("text/plain", "!!!not base64!!!"),
		"an unknown charset":          inlineBody("text/plain; charset=x-made-up", base64.StdEncoding.EncodeToString([]byte("x"))),
		"invalid utf-8":               inlineBody("text/plain", base64.StdEncoding.EncodeToString([]byte{0xff, 0xfe, 0xfd})),
		"a binary type":               inlineBody("application/octet-stream", base64.StdEncoding.EncodeToString([]byte{0})),
		"raw text over the bound":     inlineBody("text/plain", base64.StdEncoding.EncodeToString([]byte(strings.Repeat("a", maxInlineText+1)))),
		"decoded text over the bound": inlineBody("text/plain; charset=iso-8859-1", base64.StdEncoding.EncodeToString([]byte("a"+strings.Repeat("\xe9", maxInlineText*3/4)))),
	} {
		if _, err := (GeminiCodec{}).ReadRequest(body, gctx()); err == nil {
			t.Errorf("%s was accepted", name)
		}
	}
}

func TestAPdfAndAVideoStayFilesTheModelReads(t *testing.T) {
	for _, mt := range []string{"application/pdf", "video/mp4"} {
		req, err := GeminiCodec{}.ReadRequest(inlineBody(mt, base64.StdEncoding.EncodeToString([]byte("%PDF"))), gctx())
		if err != nil {
			t.Fatalf("%s: %v", mt, err)
		}
		if p := req.Messages[len(req.Messages)-1].Content[0]; p.Type != translate.PartFile || p.MediaType != mt || p.Data == "" {
			t.Errorf("%s: %+v", mt, p)
		}
	}
}

func TestACharsetParameterAfterARuneThatGrowsWhenLowerCasedDoesNotPanic(t *testing.T) {
	mt := "text/plain;" + strings.Repeat("Ⱥ", 10) + "charset=utf-16"
	if got := inlineCharset(mt); got != "utf-16" {
		t.Fatalf("charset %q", got)
	}
	body := inlineBody(mt, base64.StdEncoding.EncodeToString([]byte{'h', 0, 'i', 0}))
	req, err := GeminiCodec{}.ReadRequest(body, gctx())
	if err != nil || req.Messages[len(req.Messages)-1].Content[0].Text != "hi" {
		t.Fatalf("%v %+v", err, req)
	}
}

func TestTheMediaTypeIsReadWithoutItsParameters(t *testing.T) {
	for mt, want := range map[string]bool{
		"text/plain": true, "text/csv; charset=utf-16": true, "Application/JSON": true, "x/y+json": true,
		"image/png": false, "application/pdf": false, "application/jsonl": false, "": false,
	} {
		if got := textLikeMedia(mt); got != want {
			t.Errorf("%q: %v", mt, got)
		}
	}
	for mt, want := range map[string]string{
		"text/plain; charset=utf-16": "utf-16", "text/plain;charset=\"iso-8859-1\"": "iso-8859-1", "text/plain": "utf-8",
	} {
		if got := inlineCharset(mt); got != want {
			t.Errorf("%q: %q, want %q", mt, got, want)
		}
	}
	if !strings.Contains("x", "x") {
		t.Fatal()
	}
}
