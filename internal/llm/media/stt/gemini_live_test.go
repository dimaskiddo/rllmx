package stt

import (
	"bufio"
	"context"
	"crypto/sha1"
	"encoding/base64"
	"errors"
	"io"
	"net"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/tidwall/gjson"

	"github.com/dimaskiddo/rllmx/internal/llm/media"
	"github.com/dimaskiddo/rllmx/internal/llm/upstream"
	"github.com/dimaskiddo/rllmx/internal/platform/network"
)

// liveServer is a Gemini Live endpoint that records what the client sends and
// answers from a script. A script step reads one client frame and replies.
type liveServer struct {
	srv    *httptest.Server
	mu     sync.Mutex
	path   string
	query  string
	frames []string
	script func(c *liveConn)
}

type liveConn struct {
	conn net.Conn
	br   *bufio.Reader
	s    *liveServer
}

func (c *liveConn) next(t *testing.T) (string, bool) {
	t.Helper()
	op, p, err := readClient(c.br)
	if err != nil || op == 0x8 {
		return "", false
	}
	c.s.mu.Lock()
	c.s.frames = append(c.s.frames, string(p))
	c.s.mu.Unlock()
	return string(p), true
}

func (c *liveConn) send(msg string) { writeServer(c.conn, 0x1, []byte(msg)) }
func (c *liveConn) close(code uint16) {
	writeServer(c.conn, 0x8, []byte{byte(code >> 8), byte(code)})
}

func newLiveServer(t *testing.T, script func(c *liveConn)) *liveServer {
	t.Helper()
	s := &liveServer{script: script}
	s.srv = httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		s.mu.Lock()
		s.path, s.query = r.URL.Path, r.URL.RawQuery
		s.mu.Unlock()
		sum := sha1.Sum([]byte(r.Header.Get("Sec-WebSocket-Key") + "258EAFA5-E914-47DA-95CA-C5AB0DC85B11"))
		conn, brw, err := w.(http.Hijacker).Hijack()
		if err != nil {
			return
		}
		defer conn.Close()
		_, _ = brw.WriteString("HTTP/1.1 101 Switching Protocols\r\nUpgrade: websocket\r\nConnection: Upgrade\r\nSec-WebSocket-Accept: " +
			base64.StdEncoding.EncodeToString(sum[:]) + "\r\n\r\n")
		_ = brw.Flush()
		s.script(&liveConn{conn: conn, br: bufio.NewReader(conn), s: s})
	}))
	t.Cleanup(s.srv.Close)
	return s
}

func readClient(br *bufio.Reader) (byte, []byte, error) {
	h, err := br.ReadByte()
	if err != nil {
		return 0, nil, err
	}
	m, err := br.ReadByte()
	if err != nil {
		return 0, nil, err
	}
	n := int(m & 0x7F)
	switch n {
	case 126:
		b := make([]byte, 2)
		if _, err := io.ReadFull(br, b); err != nil {
			return 0, nil, err
		}
		n = int(b[0])<<8 | int(b[1])
	case 127:
		b := make([]byte, 8)
		if _, err := io.ReadFull(br, b); err != nil {
			return 0, nil, err
		}
		n = int(b[4])<<24 | int(b[5])<<16 | int(b[6])<<8 | int(b[7])
	}
	key := make([]byte, 4)
	if _, err := io.ReadFull(br, key); err != nil {
		return 0, nil, err
	}
	p := make([]byte, n)
	if _, err := io.ReadFull(br, p); err != nil {
		return 0, nil, err
	}
	for i := range p {
		p[i] ^= key[i%4]
	}
	return h & 0x0F, p, nil
}

func writeServer(w net.Conn, opcode byte, payload []byte) {
	head := []byte{0x80 | opcode}
	switch {
	case len(payload) < 126:
		head = append(head, byte(len(payload)))
	default:
		head = append(head, 126, byte(len(payload)>>8), byte(len(payload)))
	}
	_, _ = w.Write(append(head, payload...))
}

func (s *liveServer) seen() []string {
	s.mu.Lock()
	defer s.mu.Unlock()
	return append([]string(nil), s.frames...)
}

// liveReq is a request for the Live adapter against the fake server.
func liveReq(t *testing.T, s *liveServer, model string, audio []byte, fields map[string]string) media.Request {
	t.Helper()
	allow, err := network.ParseAllow("127.0.0.1")
	if err != nil {
		t.Fatal(err)
	}
	if fields == nil {
		fields = map[string]string{}
	}
	// A broken exchange must fail the test quickly, not wait out the real timers.
	if fields["setup_timeout_ms"] == "" {
		fields["setup_timeout_ms"] = "3000"
	}
	if fields["turn_timeout_ms"] == "" {
		fields["turn_timeout_ms"] = "3000"
	}
	fields["model"] = model
	return media.Request{
		Kind: upstream.KindSTT, Provider: "gemini", Model: model, ModelID: model, Credential: "KEY",
		Config:  &upstream.MediaConfig{BaseURL: "http://" + strings.TrimPrefix(s.srv.URL, "http://") + "/v1beta/models"},
		Upload:  &media.Upload{Audio: audio, Filename: "a.wav", ContentType: "audio/wav", Fields: fields},
		Network: network.Options{Allow: allow, ConnectTimeout: 2 * time.Second},
	}
}

// pcm16 is raw 16 kHz mono samples.
func pcm16(n int) []byte { return make([]byte, n) }

// happy plays a Live session: setup, then audio frames until the end marker, then a transcript.
func happy(t *testing.T) func(c *liveConn) {
	return func(c *liveConn) {
		if _, ok := c.next(t); !ok {
			return
		}
		c.send(`{"setupComplete":{}}`)
		for {
			f, ok := c.next(t)
			if !ok {
				return
			}
			if gjson.Get(f, "realtimeInput.audioStreamEnd").Bool() {
				c.send(`{"serverContent":{"inputTranscription":{"text":"hello "}}}`)
				c.send(`{"serverContent":{"inputTranscription":{"text":"world"}}}`)
				c.send(`{"serverContent":{"turnComplete":true}}`)
				return
			}
		}
	}
}

func TestLiveSpeaksTheCurrentWireInOrder(t *testing.T) {
	s := newLiveServer(t, happy(t))
	r := liveReq(t, s, "gemini-3.5-transcribe-live", pcm16(40000), nil)
	r.Upload.ContentType = "audio/pcm;rate=16000"
	out, err := (GeminiLive{}).Direct(context.Background(), r, nil)
	if err != nil {
		t.Fatal(err)
	}
	if gjson.GetBytes(out.Body, "text").String() != "hello world" {
		t.Fatalf("%s", out.Body)
	}
	if s.path != "/ws/google.ai.generativelanguage.v1beta.GenerativeService.BidiGenerateContent" || s.query != "key=KEY" {
		t.Fatalf("address %s ? %s", s.path, s.query)
	}
	frames := s.seen()
	if len(frames) < 4 {
		t.Fatalf("%d frames: %v", len(frames), frames)
	}
	setup := frames[0]
	if gjson.Get(setup, "setup.model").String() != "models/gemini-3.5-transcribe-live" ||
		!gjson.Get(setup, "setup.inputAudioTranscription").Exists() ||
		gjson.Get(setup, "setup.generationConfig.responseModalities.0").String() != "TEXT" {
		t.Fatalf("%s", setup)
	}
	if gjson.Get(setup, "setup.systemInstruction").Exists() {
		t.Errorf("a transcription-only model takes no instruction: %s", setup)
	}
	last := frames[len(frames)-1]
	if !gjson.Get(last, "realtimeInput.audioStreamEnd").Bool() {
		t.Fatalf("the stream did not end with audioStreamEnd: %s", last)
	}
	total := 0
	for _, f := range frames[1 : len(frames)-1] {
		a := gjson.Get(f, "realtimeInput.audio")
		if !a.Exists() || a.Get("mimeType").String() != "audio/pcm;rate=16000" || gjson.Get(f, "realtimeInput.mediaChunks").Exists() || gjson.Get(f, "clientContent").Exists() {
			t.Fatalf("an audio frame is not on the current wire: %s", f)
		}
		raw, err := base64.StdEncoding.DecodeString(a.Get("data").String())
		if err != nil {
			t.Fatal(err)
		}
		total += len(raw)
	}
	if total != 40000 {
		t.Fatalf("the frames carried %d bytes, want 40000", total)
	}
}

func TestLiveOtherModelsGetAnAudioModalityAndTheInstruction(t *testing.T) {
	s := newLiveServer(t, happy(t))
	r := liveReq(t, s, "gemini-2.5-flash-native-audio-preview-09-17", pcm16(1000), map[string]string{"language": "fr"})
	r.Upload.ContentType = "audio/pcm;rate=16000"
	if _, err := (GeminiLive{}).Direct(context.Background(), r, nil); err != nil {
		t.Fatal(err)
	}
	setup := s.seen()[0]
	if gjson.Get(setup, "setup.generationConfig.responseModalities.0").String() != "AUDIO" {
		t.Errorf("%s", setup)
	}
	if !strings.Contains(gjson.Get(setup, "setup.systemInstruction.parts.0.text").String(), "Language: fr") {
		t.Errorf("%s", setup)
	}
}

func TestLiveTakesA16kMonoWavByItsSamples(t *testing.T) {
	s := newLiveServer(t, happy(t))
	r := liveReq(t, s, "gemini-3.5-transcribe-live", wavBytes(16000, 1), nil)
	if _, err := (GeminiLive{}).Direct(context.Background(), r, nil); err != nil {
		t.Fatal(err)
	}
	total := 0
	for _, f := range s.seen()[1:] {
		if a := gjson.Get(f, "realtimeInput.audio.data"); a.Exists() {
			raw, _ := base64.StdEncoding.DecodeString(a.String())
			total += len(raw)
		}
	}
	if total != 2400 {
		t.Fatalf("the header went upstream as audio: %d bytes, want the 2400 samples", total)
	}
}

func TestLiveRefusesAudioItCannotDecodeBeforeDialling(t *testing.T) {
	dialled := false
	s := newLiveServer(t, func(c *liveConn) { dialled = true })
	for name, tc := range map[string]struct {
		audio []byte
		ct    string
	}{
		"an mp3":                 {[]byte("ID3 not decodable"), "audio/mpeg"},
		"a wav at 24 kHz":        {wavBytes(24000, 1), "audio/wav"},
		"a stereo wav":           {wavBytes(16000, 2), "audio/wav"},
		"pcm at another rate":    {pcm16(1000), "audio/pcm;rate=24000"},
		"pcm with an odd length": {pcm16(1001), "audio/pcm;rate=16000"},
		"pcm past 120 seconds":   {pcm16(120*16000*2 + 2), "audio/pcm;rate=16000"},
	} {
		r := liveReq(t, s, "gemini-3.5-transcribe-live", tc.audio, nil)
		r.Upload.ContentType = tc.ct
		_, err := (GeminiLive{}).Direct(context.Background(), r, nil)
		var bad *media.BadRequest
		if err == nil || !errAs(err, &bad) {
			t.Errorf("%s: %v, want a bad request", name, err)
		}
	}
	if dialled {
		t.Fatal("a socket was opened for audio the adapter cannot send")
	}
}

func TestLiveAcceptsRawPCMWithSpaceAroundItsRate(t *testing.T) {
	s := newLiveServer(t, happy(t))
	r := liveReq(t, s, "gemini-3.5-transcribe-live", pcm16(2000), nil)
	r.Upload.ContentType = "Audio/PCM; Rate=16000"
	if _, err := (GeminiLive{}).Direct(context.Background(), r, nil); err != nil {
		t.Fatal(err)
	}
}

// The client must hold its audio until the server says the setup is done. The
// server reads once, then waits; any frame that arrives in that wait is audio that
// was sent too early.
func TestLiveWaitsForSetupBeforeSendingAudio(t *testing.T) {
	early := make(chan string, 4)
	s := newLiveServer(t, func(c *liveConn) {
		if _, ok := c.next(t); !ok {
			return
		}
		_ = c.conn.SetReadDeadline(time.Now().Add(300 * time.Millisecond))
		if _, p, err := readClient(c.br); err == nil && len(p) > 0 {
			early <- string(p)
		}
		_ = c.conn.SetReadDeadline(time.Time{})
		c.send(`{"setupComplete":{}}`)
		for {
			f, ok := c.next(t)
			if !ok {
				return
			}
			if gjson.Get(f, "realtimeInput.audioStreamEnd").Bool() {
				c.send(`{"serverContent":{"inputTranscription":{"text":"ok"}}}`)
				c.send(`{"serverContent":{"turnComplete":true}}`)
				return
			}
		}
	})
	r := liveReq(t, s, "gemini-3.5-transcribe-live", pcm16(1000), nil)
	r.Upload.ContentType = "audio/pcm;rate=16000"
	if _, err := (GeminiLive{}).Direct(context.Background(), r, nil); err != nil {
		t.Fatal(err)
	}
	select {
	case f := <-early:
		t.Fatalf("audio was sent before the setup was acknowledged: %.80s", f)
	default:
	}
}

// A server that never acknowledges the setup is not sent audio, and the wait for it
// is the setup bound, not the turn's.
func TestLiveASetupThatIsNeverAcknowledgedEndsAtTheSetupBound(t *testing.T) {
	var got []string
	var mu sync.Mutex
	s := newLiveServer(t, func(c *liveConn) {
		for {
			f, ok := c.next(t)
			if !ok {
				return
			}
			mu.Lock()
			got = append(got, f)
			mu.Unlock()
		}
	})
	r := liveReq(t, s, "gemini-3.5-transcribe-live", pcm16(1000), map[string]string{"setup_timeout_ms": "300", "turn_timeout_ms": "30000"})
	r.Upload.ContentType = "audio/pcm;rate=16000"
	start := time.Now()
	_, err := (GeminiLive{}).Direct(context.Background(), r, nil)
	if err == nil || time.Since(start) > 3*time.Second {
		t.Fatalf("%v after %v", err, time.Since(start))
	}
	mu.Lock()
	defer mu.Unlock()
	if len(got) != 1 {
		t.Fatalf("%d frames reached a server that never acknowledged: %v", len(got), got)
	}
}

// A turn that completes with nothing transcribed is a failure, not an empty answer.
// A provider that never completes its turn is not followed into unbounded memory.
func TestLiveATranscriptThatGrowsWithoutEndIsCutAtABound(t *testing.T) {
	chunk := strings.Repeat("w", 60<<10)
	s := newLiveServer(t, func(c *liveConn) {
		if _, ok := c.next(t); !ok {
			return
		}
		c.send(`{"setupComplete":{}}`)
		for {
			f, ok := c.next(t)
			if !ok {
				return
			}
			if gjson.Get(f, "realtimeInput.audioStreamEnd").Bool() {
				for i := 0; i < 100; i++ {
					c.send(`{"serverContent":{"inputTranscription":{"text":"` + chunk + `"}}}`)
				}
				c.send(`{"serverContent":{"turnComplete":true}}`)
				return
			}
		}
	})
	r := liveReq(t, s, "gemini-3.5-transcribe-live", pcm16(1000), nil)
	r.Upload.ContentType = "audio/pcm;rate=16000"
	var pe *media.ProviderError
	if out, err := (GeminiLive{}).Direct(context.Background(), r, nil); !errors.As(err, &pe) {
		t.Fatalf("a transcript past the bound was answered: %d bytes", len(out.Body))
	}
}

func TestLiveATurnThatCompletesWithNoWordsIsRefused(t *testing.T) {
	s := newLiveServer(t, func(c *liveConn) {
		if _, ok := c.next(t); !ok {
			return
		}
		c.send(`{"setupComplete":{}}`)
		for {
			f, ok := c.next(t)
			if !ok {
				return
			}
			if gjson.Get(f, "realtimeInput.audioStreamEnd").Bool() {
				c.send(`{"serverContent":{"inputTranscription":{"text":"   "}}}`)
				c.send(`{"serverContent":{"turnComplete":true}}`)
				return
			}
		}
	})
	r := liveReq(t, s, "gemini-3.5-transcribe-live", pcm16(1000), nil)
	r.Upload.ContentType = "audio/pcm;rate=16000"
	if out, err := (GeminiLive{}).Direct(context.Background(), r, nil); err == nil {
		t.Fatalf("an empty transcript was answered: %s", out.Body)
	}
}

// An error frame is a refusal at both stages: before the setup is acknowledged and
// while the transcript is arriving.
func TestLiveAnErrorFrameIsARefusalBeforeAndAfterTheSetup(t *testing.T) {
	for name, script := range map[string]func(c *liveConn){
		"before the setup": func(c *liveConn) {
			if _, ok := c.next(t); ok {
				c.send(`{"error":{"message":"no"}}`)
			}
		},
		"during the turn": func(c *liveConn) {
			if _, ok := c.next(t); !ok {
				return
			}
			c.send(`{"setupComplete":{}}`)
			for {
				f, ok := c.next(t)
				if !ok {
					return
				}
				if gjson.Get(f, "realtimeInput.audioStreamEnd").Bool() {
					c.send(`{"serverContent":{"inputTranscription":{"text":"words"}}}`)
					c.send(`{"error":{"message":"no"}}`)
					return
				}
			}
		},
	} {
		s := newLiveServer(t, script)
		r := liveReq(t, s, "gemini-3.5-transcribe-live", pcm16(1000), nil)
		r.Upload.ContentType = "audio/pcm;rate=16000"
		_, err := (GeminiLive{}).Direct(context.Background(), r, nil)
		var pe *media.ProviderError
		if !errAs(err, &pe) || pe.Status != http.StatusBadGateway {
			t.Errorf("%s: %v, want a 502 refusal", name, err)
		}
	}
}

func TestLiveAGracefulCloseWithTextIsAnAnswerAndOneWithoutIsNot(t *testing.T) {
	for name, tc := range map[string]struct {
		code    uint16
		text    string
		wantErr bool
	}{
		"1000 with text":    {1000, "partial words", false},
		"1000 with no text": {1000, "", true},
		"1011 with text":    {1011, "partial words", true},
		"1006 with no text": {1006, "", true},
	} {
		s := newLiveServer(t, func(c *liveConn) {
			if _, ok := c.next(t); !ok {
				return
			}
			c.send(`{"setupComplete":{}}`)
			for {
				f, ok := c.next(t)
				if !ok {
					return
				}
				if gjson.Get(f, "realtimeInput.audioStreamEnd").Bool() {
					if tc.text != "" {
						c.send(`{"serverContent":{"inputTranscription":{"text":"` + tc.text + `"}}}`)
					}
					c.close(tc.code)
					return
				}
			}
		})
		r := liveReq(t, s, "gemini-3.5-transcribe-live", pcm16(1000), nil)
		r.Upload.ContentType = "audio/pcm;rate=16000"
		out, err := (GeminiLive{}).Direct(context.Background(), r, nil)
		if tc.wantErr && err == nil {
			t.Errorf("%s: accepted %s", name, out.Body)
		}
		if !tc.wantErr && (err != nil || gjson.GetBytes(out.Body, "text").String() != tc.text) {
			t.Errorf("%s: %v %s", name, err, out.Body)
		}
	}
}

func TestLiveAnErrorFrameIsARefusalAndCarriesNoProviderText(t *testing.T) {
	s := newLiveServer(t, func(c *liveConn) {
		if _, ok := c.next(t); !ok {
			return
		}
		c.send(`{"error":{"message":"SECRET INTERNAL DETAIL","code":403}}`)
	})
	r := liveReq(t, s, "gemini-3.5-transcribe-live", pcm16(1000), nil)
	r.Upload.ContentType = "audio/pcm;rate=16000"
	_, err := (GeminiLive{}).Direct(context.Background(), r, nil)
	var pe *media.ProviderError
	if !errAs(err, &pe) || strings.Contains(pe.Text, "SECRET") {
		t.Fatalf("%v", err)
	}
}

func TestLiveACancelledRequestEndsTheExchange(t *testing.T) {
	s := newLiveServer(t, func(c *liveConn) {
		if _, ok := c.next(t); !ok {
			return
		}
		c.send(`{"setupComplete":{}}`)
		time.Sleep(5 * time.Second) // never answers
	})
	r := liveReq(t, s, "gemini-3.5-transcribe-live", pcm16(1000), nil)
	r.Upload.ContentType = "audio/pcm;rate=16000"
	ctx, cancel := context.WithCancel(context.Background())
	time.AfterFunc(200*time.Millisecond, cancel)
	start := time.Now()
	_, err := (GeminiLive{}).Direct(ctx, r, nil)
	if err == nil || time.Since(start) > 2*time.Second {
		t.Fatalf("%v after %v: a cancelled request kept the socket open", err, time.Since(start))
	}
}

func TestLiveATurnTimeoutIsBoundedByTheClientsOwnLimit(t *testing.T) {
	s := newLiveServer(t, func(c *liveConn) {
		if _, ok := c.next(t); !ok {
			return
		}
		c.send(`{"setupComplete":{}}`)
		time.Sleep(5 * time.Second)
	})
	r := liveReq(t, s, "gemini-3.5-transcribe-live", pcm16(1000), map[string]string{"turn_timeout_ms": "300"})
	r.Upload.ContentType = "audio/pcm;rate=16000"
	start := time.Now()
	_, err := (GeminiLive{}).Direct(context.Background(), r, nil)
	if err == nil || time.Since(start) > 2*time.Second {
		t.Fatalf("%v after %v", err, time.Since(start))
	}
}

func errAs[T error](err error, target *T) bool {
	for err != nil {
		if t, ok := err.(T); ok {
			*target = t
			return true
		}
		u, ok := err.(interface{ Unwrap() error })
		if !ok {
			return false
		}
		err = u.Unwrap()
	}
	return false
}

// A frame that is not the acknowledgement does not start the audio: the client
// reads on until the server says the setup is done, and sends nothing before.
func TestLiveAFrameThatIsNotTheAcknowledgementDoesNotStartTheAudio(t *testing.T) {
	early := make(chan string, 4)
	s := newLiveServer(t, func(c *liveConn) {
		if _, ok := c.next(t); !ok {
			return
		}
		c.send(`{"serverContent":{"inputTranscription":{"text":""}}}`) // not the acknowledgement
		_ = c.conn.SetReadDeadline(time.Now().Add(300 * time.Millisecond))
		if _, p, err := readClient(c.br); err == nil && len(p) > 0 {
			early <- string(p)
		}
		_ = c.conn.SetReadDeadline(time.Time{})
		c.send(`{"setupComplete":{}}`)
		for {
			f, ok := c.next(t)
			if !ok {
				return
			}
			if gjson.Get(f, "realtimeInput.audioStreamEnd").Bool() {
				c.send(`{"serverContent":{"inputTranscription":{"text":"ok"}}}`)
				c.send(`{"serverContent":{"turnComplete":true}}`)
				return
			}
		}
	})
	r := liveReq(t, s, "gemini-3.5-transcribe-live", pcm16(1000), nil)
	r.Upload.ContentType = "audio/pcm;rate=16000"
	if _, err := (GeminiLive{}).Direct(context.Background(), r, nil); err != nil {
		t.Fatal(err)
	}
	select {
	case f := <-early:
		t.Fatalf("audio was sent on a frame that was not the acknowledgement: %.80s", f)
	default:
	}
}
