package media_test

import (
	"bufio"
	"context"
	"crypto/sha1"
	"encoding/base64"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/tidwall/gjson"

	"github.com/dimaskiddo/rllmx/internal/gateway/account"
	"github.com/dimaskiddo/rllmx/internal/gateway/media"
	"github.com/dimaskiddo/rllmx/internal/llm/media/mux"
	"github.com/dimaskiddo/rllmx/internal/llm/upstream"
	"github.com/dimaskiddo/rllmx/internal/platform/network"
	"github.com/dimaskiddo/rllmx/internal/store/repository"
	"github.com/dimaskiddo/rllmx/tests"
	"github.com/dimaskiddo/rllmx/tests/store"
	"github.com/dimaskiddo/rllmx/tests/usage"
)

// A live-transport model takes the WebSocket adapter, not the multipart one, all
// the way from the shipped data.
func TestAGeminiLiveModelIsServedOverTheWebSocketAdapter(t *testing.T) {
	var path, setup string
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		path = r.URL.Path
		sum := sha1.Sum([]byte(r.Header.Get("Sec-WebSocket-Key") + "258EAFA5-E914-47DA-95CA-C5AB0DC85B11"))
		conn, brw, err := w.(http.Hijacker).Hijack()
		if err != nil {
			return
		}
		defer conn.Close()
		_, _ = brw.WriteString("HTTP/1.1 101 Switching Protocols\r\nUpgrade: websocket\r\nConnection: Upgrade\r\nSec-WebSocket-Accept: " +
			base64.StdEncoding.EncodeToString(sum[:]) + "\r\n\r\n")
		_ = brw.Flush()
		br := bufio.NewReader(conn)
		read := func() string {
			h, _ := br.ReadByte()
			_ = h
			m, _ := br.ReadByte()
			n := int(m & 0x7F)
			if n == 126 {
				b := make([]byte, 2)
				_, _ = io.ReadFull(br, b)
				n = int(b[0])<<8 | int(b[1])
			}
			key := make([]byte, 4)
			_, _ = io.ReadFull(br, key)
			p := make([]byte, n)
			_, _ = io.ReadFull(br, p)
			for i := range p {
				p[i] ^= key[i%4]
			}
			return string(p)
		}
		send := func(msg string) {
			head := []byte{0x81}
			if len(msg) < 126 {
				head = append(head, byte(len(msg)))
			} else {
				head = append(head, 126, byte(len(msg)>>8), byte(len(msg)))
			}
			_, _ = conn.Write(append(head, msg...))
		}
		setup = read()
		send(`{"setupComplete":{}}`)
		for {
			if gjson.Get(read(), "realtimeInput.audioStreamEnd").Bool() {
				send(`{"serverContent":{"inputTranscription":{"text":"from live"}}}`)
				send(`{"serverContent":{"turnComplete":true}}`)
				return
			}
		}
	}))
	t.Cleanup(srv.Close)
	reg, err := upstream.Default()
	if err != nil {
		t.Fatal(err)
	}
	e, _ := reg.ByID("gemini")
	e.Media.STT.BaseURL = srv.URL + "/v1beta/models"
	st := store.Migrated(t)
	if _, err := st.Connections().Create(context.Background(), repository.ConnInput{
		Provider: "gemini", AuthType: "apikey", Name: "k", Fields: map[string]string{"apiKey": `"GKEY"`},
	}, nil); err != nil {
		t.Fatal(err)
	}
	allow, _ := network.ParseAllow("127.0.0.1")
	p := media.New(media.Deps{
		Registry: reg, Adapters: mux.New(mux.Options{}), Client: media.HTTP{Client: srv.Client()},
		Selector: account.NewSelector(account.SelectorOptions{Conns: st.Connections(), Settings: st.Settings()}),
		Reporter: account.NewReporter(st.Connections(), &tests.Log{}, nil), Usage: &usage.Sink{}, Now: time.Now,
		Network: network.Options{Allow: allow, ConnectTimeout: 2 * time.Second},
	})
	form := &media.Form{Audio: make([]byte, 4000), Filename: "a.pcm", ContentType: "audio/pcm;rate=16000",
		Fields: map[string]string{"model": "gemini/gemini-3.5-transcribe-live"}}
	out := p.Transcriptions(context.Background(), media.Input{Path: "/v1/audio/transcriptions", Form: form})
	if out.Status != 200 || gjson.GetBytes(out.Body, "text").String() != "from live" {
		t.Fatalf("%d %s", out.Status, out.Body)
	}
	if !strings.HasSuffix(path, "BidiGenerateContent") {
		t.Fatalf("the request went to %s", path)
	}
	// The provider knows the model by its own id, not by the router's prefix, and
	// the transcribe-only model answers in text with no instruction.
	if got := gjson.Get(setup, "setup.model").String(); got != "models/gemini-3.5-transcribe-live" {
		t.Fatalf("the setup named the model %q", got)
	}
	if got := gjson.Get(setup, "setup.generationConfig.responseModalities.0").String(); got != "TEXT" || gjson.Get(setup, "setup.systemInstruction").Exists() {
		t.Fatalf("the setup was not the transcribe-only one: %s", setup)
	}
	// An upload in a container the adapter cannot read is the client's mistake.
	bad := &media.Form{Audio: []byte("ID3"), Filename: "a.mp3", ContentType: "audio/mpeg", Fields: map[string]string{"model": "gemini/gemini-3.5-transcribe-live"}}
	if out := p.Transcriptions(context.Background(), media.Input{Path: "/v1/audio/transcriptions", Form: bad}); out.Status != http.StatusBadRequest {
		t.Fatalf("%d %s", out.Status, out.Body)
	}
}
